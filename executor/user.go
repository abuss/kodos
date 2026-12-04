package main

// user.go — kodos user apply|status|rollback|shell (#14): user-level
// generations under ~/.kodos — packages into the per-user store, a $HOME
// file farm, a sourceable environment; activation is one-directional (only
// the user ever applies their own profile). Design:
// docs/superpowers/specs/2026-12-02-user-level-install-design.md

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var userSystemConfigPath = "/etc/kodos/config.lua"

// the system generations store is read-only input for the user level: warm
// store reuse wins over re-fetching into the user cache store.
const userSystemStore = "/kod/store"

type userRepo struct {
	name, repoType, mirror, src string
	branches                    []string
}

type userPackage struct {
	Repo    string `json:"repo"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

type userFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    string `json:"mode"`
}

type userConfig struct {
	Packages []userPackage       `json:"packages"`
	Files    map[string]userFile `json:"files"`
	Repos    []userRepo          `json:"-"`
}

type userRepoJSON struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Mirror   string   `json:"mirror"`
	Branches []string `json:"branches"`
	Src      string   `json:"src"`
}

func cmdUser(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kodos user <apply|status|rollback|shell>")
	}
	switch args[0] {
	case "apply":
		return userApply(args[1:])
	case "status":
		return userStatus()
	case "rollback":
		return userRollback(args[1:])
	case "shell":
		return userShell(args[1:])
	default:
		return fmt.Errorf("unknown user command: %s", args[0])
	}
}

func userApply(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user: HOME is not set")
	}
	fs := flag.NewFlagSet("user apply", flag.ContinueOnError)
	config := fs.String("config", filepath.Join(home, ".config", "kodos", "config.lua"), "user config file")
	systemFlag := fs.String("system", userSystemConfigPath, "system config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(fs.Args()) != 0 {
		return fmt.Errorf("user apply: unexpected argument: %s", fs.Args()[0])
	}

	systemEntry, systemDir, err := resolveConfig(*systemFlag)
	if err != nil {
		return err
	}
	genOut, err := runLuaScript("generate.lua", []string{systemEntry, "--inplace"}, systemDir)
	if err != nil {
		return fmt.Errorf("generate: %w", err)
	}
	var af actionsFile
	if err := json.Unmarshal([]byte(genOut), &af); err != nil {
		return fmt.Errorf("parse generate output: %w", err)
	}
	mirror, branches, repoType, localRepos, err := reposFromStream(af)
	if err != nil {
		return err
	}

	// "base" is generate.lua's hardcoded name for the machine's remote
	// repo, so it is reserved even when no system local repo uses it.
	repoNames := make([]string, 0, len(localRepos)+1)
	repoNames = append(repoNames, "base")
	for _, repo := range localRepos {
		repoNames = append(repoNames, repo.name)
	}
	repoNamesJSON, err := json.Marshal(repoNames)
	if err != nil {
		return err
	}
	// absolute: runLuaScript chdirs to the embedded lua dir, so the path
	// handed to userconf.lua's dofile must not be relative (same reason
	// resolveConfig absolves the system config path).
	userEntry, err := filepath.Abs(*config)
	if err != nil {
		return err
	}
	if _, err := os.Stat(userEntry); err != nil {
		if !os.IsNotExist(err) || *config != filepath.Join(home, ".config", "kodos", "config.lua") {
			return fmt.Errorf("config not found: %s", userEntry)
		}
		userEntry = ""
	}
	username := os.Getenv("USER")
	if username == "" {
		username = filepath.Base(home)
	}
	userOut, err := runLuaScript("userconf.lua", []string{systemEntry, userEntry, username, string(repoNamesJSON)}, systemDir)
	if err != nil {
		return fmt.Errorf("user config: %w", err)
	}
	var decoded struct {
		Packages []userPackage       `json:"packages"`
		Files    map[string]userFile `json:"files"`
		Repos    []userRepoJSON      `json:"repos"`
	}
	if err := json.Unmarshal([]byte(userOut), &decoded); err != nil {
		return fmt.Errorf("parse user config: %w", err)
	}
	uc := userConfig{Packages: decoded.Packages, Files: decoded.Files}
	for _, repo := range decoded.Repos {
		uc.Repos = append(uc.Repos, userRepo{name: repo.Name, repoType: repo.Type, mirror: repo.Mirror, branches: repo.Branches, src: repo.Src})
	}

	tmp, err := os.MkdirTemp("", "kodos-user-apply-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Same apk-binary resolution as cmdApply/cmdShell: runLuaScript chdirs,
	// so lockfile.lua's relative ../../vm/apk-tools-static default only
	// happens to work next to the dev tree; an installed kodos must lock
	// with the system apk pinned to an absolute path.
	if abs, err := filepath.Abs("apk"); err == nil && lexists(abs) {
		os.Setenv("KODOS_APK", abs)
		defer os.Unsetenv("KODOS_APK")
	} else if p, err := exec.LookPath("apk"); err == nil && filepath.IsAbs(p) {
		os.Setenv("KODOS_APK", p)
		defer os.Unsetenv("KODOS_APK")
	}
	indexes, err := streamIndexes(mirror, branches, repoType, localRepos, tmp)
	if err != nil {
		return err
	}
	extra, err := userIndexes(uc.Repos, tmp)
	if err != nil {
		return err
	}
	indexes = append(indexes, extra...)
	wants := make([]pkgWant, 0, len(uc.Packages))
	for _, pkg := range uc.Packages {
		wants = append(wants, pkgWant{name: pkg.Name, version: pkg.Version})
	}
	pins, err := lockWants(systemEntry, systemDir, indexes, wants)
	if err != nil {
		return err
	}

	// Task 5: fetch, stamp, activate. The generation lives under the user's
	// own ~/.kodos/generation; the system store under /kod/store is read
	// only (warm reuse), user downloads go to $HOME/.cache/kodos/store.
	userStore := shellStorePath(os.Geteuid(), "", os.Getenv("XDG_CACHE_HOME"), home)
	fetchVers := make(map[string]string, len(uc.Packages))
	for _, pkg := range uc.Packages {
		if isRealDir(filepath.Join(userSystemStore, pkg.Name, pins[pkg.Name].Version)) {
			continue
		}
		fetchVers[pkg.Name] = pins[pkg.Name].Version
	}
	if len(fetchVers) > 0 {
		x := &executor{
			s:    &system{chroot: home, storeDir: userStore},
			meta: &metadata{SchemaVersion: 1, Distro: af.Distro, Packages: pins},
			arch: "x86_64", mirror: mirror, branches: branches,
		}
		for _, lr := range localRepos {
			url := "file://" + lr.src
			x.localRepos = append(x.localRepos, struct{ name, url, hostSrc string }{lr.name, url, lr.src})
		}
		// user-declared local (src) repos must participate in the fetch
		// too: a package that locks from a user extra repo with src has
		// its .apk only under that src dir, never on the system mirror.
		for _, r := range uc.Repos {
			if r.src != "" {
				x.localRepos = append(x.localRepos, struct{ name, url, hostSrc string }{r.name, "file://" + r.src, r.src})
			}
		}
		if err := x.fetchMissing(fetchVers); err != nil {
			return err
		}
	}
	for _, pkg := range uc.Packages {
		fmt.Printf("pin %s %s\n", pkg.Name, pins[pkg.Name].Version)
	}

	genRoot := filepath.Join(home, ".kodos", "generation")
	if err := os.MkdirAll(genRoot, 0755); err != nil {
		return err
	}
	current := filepath.Join(genRoot, "current")
	oldGen, _ := os.Readlink(current) // "" means no alias (yet)

	n, err := nextGeneration(genRoot)
	if err != nil {
		return err
	}
	genDir := filepath.Join(genRoot, strconv.Itoa(n))
	if err := os.MkdirAll(filepath.Join(genDir, "home"), 0755); err != nil {
		return err
	}
	meta := metadata{SchemaVersion: 1, Generation: n, Distro: af.Distro, Packages: pins, KernelArgs: []string{}}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(genDir, "generation.json"), append(metaJSON, '\n'), 0644); err != nil {
		return err
	}
	// rels are the farm-relative paths from the config (the Lua table keys
	// are just names); sorted for deterministic stamp/REFUSED order.
	byPath := make(map[string]userFile, len(uc.Files))
	rels := make([]string, 0, len(uc.Files))
	for _, f := range uc.Files {
		byPath[f.Path] = f
		rels = append(rels, f.Path)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		f := byPath[rel]
		mode := os.FileMode(0644)
		if f.Mode != "" {
			m, err := strconv.ParseInt(f.Mode, 8, 32) // "0600" is a valid base-8 literal
			if err != nil {
				return fmt.Errorf("file %s: bad mode %q (octal string, e.g. \"0600\")", rel, f.Mode)
			}
			mode = os.FileMode(m)
		}
		path := filepath.Join(genDir, "home", rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(f.Content), os.FileMode(mode)); err != nil {
			return err
		}
	}

	if err := stampUserUsr(genDir, userSystemStore, userStore, pins); err != nil {
		return err
	}

	var oldFiles []string
	if oldGen != "" {
		// old generation dir gone (hand-deleted): nothing to age out, self-heal.
		oldFiles, err = genHomeRels(filepath.Join(genRoot, oldGen))
		if err != nil {
			return err
		}
	}
	// Atomic alias flip: symlink to a temp name, rename over current
	// (Remove-then-Symlink leaves a dangling window).
	if err := flipAlias(current, strconv.Itoa(n)); err != nil {
		return err
	}

	refused, err := activateFarm(home, filepath.Join(genDir, "home"), oldFiles, rels)
	if err != nil {
		return err
	}
	for _, rel := range refused {
		fmt.Printf("REFUSED %s\n", rel)
	}
	if err := activateUserUsr(home, genRoot); err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(home, ".kodos", "environment"),
		[]byte(environmentLine()), 0644); err != nil {
		return err
	}

	// ponytail: system generations.keep if someone needs it; user generations keep a flat 5.
	// oldGen is deliberately NOT protected: it is always the second-newest,
	// already inside the keep-5 newest, and protecting it on top would
	// permanently keep 7.
	if err := userPruneGenerations(genRoot, 5, []int{n}); err != nil {
		return err
	}
	return nil
}

// userStatusTo renders the user-level generation store (read-only), mirroring
// system statusTo: the BROKEN text goes out through the returned error (main
// prints it as "ERROR: ...") while the generation list still prints.
func userStatusTo(w io.Writer, home string) error {
	genRoot := filepath.Join(home, ".kodos", "generation")
	cur, why := currentGeneration(home, genRoot)
	switch {
	case why != "":
		// the returned error is the single source of the BROKEN line
	case cur >= 0:
		fmt.Fprintf(w, "current → %s\n", filepath.Join(genRoot, strconv.Itoa(cur)))
	default:
		fmt.Fprintf(w, "current: no current alias (nothing applied yet)\n")
	}
	fmt.Fprintf(w, "generations: %s\n", genList(userGenerations(genRoot)))
	if cur >= 0 {
		genDir := filepath.Join(genRoot, strconv.Itoa(cur))
		meta, err := loadMetadata(filepath.Join(genDir, "generation.json"))
		if err != nil {
			fmt.Fprintf(w, "packages: generation.json missing or corrupt\n")
		} else {
			names := make([]string, 0, len(meta.Packages))
			for name := range meta.Packages {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				fmt.Fprintf(w, "pin %s %s\n", name, meta.Packages[name].Version)
			}
		}
		rels, err := genHomeRels(genDir)
		if err != nil {
			return err
		}
		for _, rel := range rels {
			fmt.Fprintf(w, "file %s\n", rel)
		}
	}
	if why != "" {
		return fmt.Errorf("current: %s", why)
	}
	return nil
}

func userStatus() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user: HOME is not set")
	}
	return userStatusTo(os.Stdout, home)
}

// userRollback re-activates a generation without re-resolving anything: no
// fetches, no new stamp. The target is an explicit N or, when omitted, the
// highest readable generation strictly below current; currentGeneration < 0
// (absent or broken alias) refuses the implicit pick rather than guessing.
// The alias flips through the same atomic .new+rename as apply, then the Task
// 5 activation pieces run against the target's manifest: activateFarm relinks
// the farm, activateUserUsr heals the ~/.local/usr link, and environment is
// rewritten (static since the bin farm landed: the alias flip retargets it).
func userRollback(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user: HOME is not set")
	}
	var n *int
	switch len(args) {
	case 0:
	case 1:
		v, perr := strconv.Atoi(args[0])
		if perr != nil || args[0] != strconv.Itoa(v) {
			return fmt.Errorf("user rollback: bad generation %q", args[0])
		}
		n = &v
	default:
		return fmt.Errorf("user rollback: unexpected argument: %s", args[1])
	}
	genRoot := filepath.Join(home, ".kodos", "generation")
	cur, _ := currentGeneration(home, genRoot)
	// rollbackTarget only ever sees readable generations: an explicit N on a
	// generation whose generation.json does not load is refused, and a broken
	// alias never gets an implicit "previous" pick (Review Focus).
	gens := readableUserGenerations(genRoot)
	if len(gens) == 0 {
		return fmt.Errorf("no readable generations under %s", genRoot)
	}
	target, err := rollbackTarget(cur, n, gens, nil)
	if err != nil {
		return err
	}
	genDir := filepath.Join(genRoot, strconv.Itoa(target))
	meta, err := loadMetadata(filepath.Join(genDir, "generation.json"))
	if err != nil {
		return fmt.Errorf("cannot roll back to generation %d: %s is missing or corrupt (%v)",
			target, filepath.Join(genDir, "generation.json"), err)
	}
	if meta.Generation != target {
		return fmt.Errorf("cannot roll back to generation %d: its manifest declares generation %d", target, meta.Generation)
	}

	current := filepath.Join(genRoot, "current")
	oldGen, _ := os.Readlink(current) // "" means no alias (broken-alias targets still Readlink)
	var oldFiles []string
	if oldGen != "" {
		oldFiles, err = genHomeRels(filepath.Join(genRoot, oldGen))
		if err != nil {
			return err
		}
	}
	newFiles, err := genHomeRels(genDir)
	if err != nil {
		return err
	}

	if err := flipAlias(current, strconv.Itoa(target)); err != nil {
		return err
	}
	refused, err := activateFarm(home, filepath.Join(genDir, "home"), oldFiles, newFiles)
	if err != nil {
		return err
	}
	for _, rel := range refused {
		fmt.Printf("REFUSED %s\n", rel)
	}
	if err := activateUserUsr(home, genRoot); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, ".kodos", "environment"),
		[]byte(environmentLine()), 0644); err != nil {
		return err
	}
	if cur >= 0 {
		fmt.Printf("rollback: generation %d -> %d\n", cur, target)
	} else {
		fmt.Printf("rollback: (no current) -> generation %d\n", target)
	}
	return nil
}

// userShell runs the whole user profile: the current generation's store
// packages first on PATH, then exec (default $SHELL). Reads only ~/.kodos —
// no system config, no resolution.
func userShell(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user: HOME is not set")
	}
	// Go's flag stops at the first positional, so a bare command or
	// everything after -- becomes argv, like kodos shell.
	fs := flag.NewFlagSet("user shell", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	userStore := shellStorePath(os.Geteuid(), "", os.Getenv("XDG_CACHE_HOME"), home)
	bins, err := userShellPlan(home, userStore)
	if err != nil {
		return err
	}
	return execWithBinDirs(bins, fs.Args())
}

// userShellPlan lists the store bin dirs for the current user generation's
// manifest pins (two-store lookup, system store first per package). BROKEN
// or absent alias and an unreadable generation.json all return a named
// error pointing at kodos user apply — nothing is guessed.
func userShellPlan(home, userStore string) ([]string, error) {
	genRoot := filepath.Join(home, ".kodos", "generation")
	cur, why := currentGeneration(home, genRoot)
	if cur < 0 {
		if why == "" {
			return nil, fmt.Errorf("user shell: no current user generation (run kodos user apply)")
		}
		return nil, fmt.Errorf("user shell: %s (run kodos user apply)", why)
	}
	meta, err := loadMetadata(filepath.Join(genRoot, strconv.Itoa(cur), "generation.json"))
	if err != nil {
		return nil, fmt.Errorf("user shell: generation %d manifest is missing or corrupt (run kodos user apply): %v", cur, err)
	}
	return userBinDirs(userSystemStore, userStore, meta.Packages), nil
}

// activateFarm manages the ~/.kodos home farm. old and new hold farm-relative
// names; links point through the current alias (<home>/.kodos/generation/current/home/<rel>),
// so flipping the alias retargets every managed link in one step. Managed
// links are ones pointing under <home>/.kodos/generation; anything else found
// on a farm path is foreign and never replaced: the new content is offered at
// <path>.kodosnew and the relative name is returned in refused.
func activateFarm(home string, genDir string, old, new []string) (refused []string, err error) {
	current := filepath.Join(home, ".kodos", "generation", "current")
	genPrefix := filepath.Join(home, ".kodos", "generation") + "/"
	state := make(map[string]linkState, len(old)+len(new))
	for _, rel := range append(append([]string{}, old...), new...) {
		if _, seen := state[rel]; seen {
			continue
		}
		path := filepath.Join(home, rel)
		if _, statErr := os.Lstat(path); statErr != nil {
			if os.IsNotExist(statErr) {
				state[rel] = linkAbsent
				continue
			}
			return nil, statErr
		}
		if target, rerr := os.Readlink(path); rerr == nil && strings.HasPrefix(target, genPrefix) {
			state[rel] = linkManaged
		} else {
			state[rel] = linkForeign
		}
	}
	for _, a := range planFarm(old, new, state) {
		path := filepath.Join(home, a.rel)
		switch a.op {
		case farmLink:
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return nil, err
			}
			if err := os.Symlink(filepath.Join(current, "home", a.rel), path); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		case farmRefuse:
			refused = append(refused, a.rel)
			if err := cowCopy(filepath.Join(genDir, a.rel), path+".kodosnew"); err != nil {
				return refused, err
			}
		case farmUnlink:
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
	}
	return refused, nil
}

// stampUserUsr fills the generation's own usr/bin and usr/lib trees: one
// symlink per entry found in each locked package's store bin/lib dirs — same
// two-store warm-reuse rule as userBinDirs. Directories (firmware/,
// pkgconfig/) get one subtree link each. A name carried by two packages goes
// to the first by sorted package name per tree; the losers get a NOTE. The
// trees always exist, so the ~/.local/usr link never dangles. Consumers find
// libraries through the static LD_LIBRARY_PATH line: a full usr mirror would
// not help, because absolute /usr paths cannot be redirected without root
// (the system gets away with full trees only via activation bind-mounts).
func stampUserUsr(genDir, systemStore, userStore string, pins map[string]pkgPin) error {
	names := make([]string, 0, len(pins))
	for name := range pins {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, tree := range []struct {
		dst  string
		srcs []string
	}{
		{"bin", []string{"usr/bin", "usr/local/bin"}},
		{"lib", []string{"usr/lib", "usr/lib64"}},
	} {
		dst := filepath.Join(genDir, "usr", tree.dst)
		if err := os.MkdirAll(dst, 0755); err != nil {
			return err
		}
		owner := make(map[string]string)
		for _, name := range names {
			v := pins[name].Version
			store := shellStore(systemStore, userStore, name, v)
			for _, sub := range tree.srcs {
				src := filepath.Join(store, name, v, sub)
				entries, err := os.ReadDir(src)
				if err != nil {
					continue // this store entry carries no such dir
				}
				for _, e := range entries {
					if prev, dup := owner[e.Name()]; dup {
						fmt.Printf("NOTE: %s %s: %s %s already provided by %s\n", name, v, tree.dst, e.Name(), prev)
						continue
					}
					owner[e.Name()] = name
					if err := os.Symlink(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil && !errors.Is(err, os.ErrExist) {
						return err
					}
				}
			}
		}
	}
	return nil
}

// activateUserUsr manages the single link <home>/.local/usr at the current
// generation's usr tree: the user's own /usr on PATH, mirroring the system
// layout while ~/.local/bin stays entirely the user's. A link whose target
// lives under the generation root is managed (the alias flip retargets it);
// anything else at that path is foreign and REFUSED, never touched. No
// .kodosnew offer: the path is a tree, not a file we can offer a copy of.
func activateUserUsr(home, genRoot string) error {
	path := filepath.Join(home, ".local", "usr")
	if target, err := os.Readlink(path); err == nil {
		if strings.HasPrefix(target, genRoot+"/") {
			return nil
		}
		fmt.Printf("REFUSED .local/usr\n")
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		fmt.Printf("REFUSED .local/usr\n") // real dir or other junk: never touch
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Join(home, ".local"), 0755); err != nil {
		return err
	}
	return os.Symlink(filepath.Join(genRoot, "current", "usr"), path)
}

// userBinDirs lists store bin directories for the locked packages,
// system-store first per package (warm reuse wins), package names sorted.
func userBinDirs(systemStore, userStore string, pins map[string]pkgPin) []string {
	names := make([]string, 0, len(pins))
	for name := range pins {
		names = append(names, name)
	}
	sort.Strings(names)
	vers := make(map[string]string, len(pins))
	for _, name := range names {
		vers[name] = pins[name].Version
	}
	// Keep the line sh-simple: only dirs that actually exist can go in PATH.
	var dirs []string
	for _, n := range names {
		for _, sub := range []string{"usr/bin", "usr/local/bin"} {
			dir := filepath.Join(shellStore(systemStore, userStore, n, vers[n]), n, vers[n], sub)
			if lexists(dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

// environmentLine renders ~/.kodos/environment: static PATH and
// LD_LIBRARY_PATH lines aimed at the generation's bin/lib trees
// (~/.local/usr/**, retargeted by the alias flip), so the file never changes
// across apply/rollback. The ${VAR:+...} guards matter: an empty path
// element means the current directory to POSIX shells and to the dynamic
// linker alike. A missing PATH dir is harmless, so REFUSED .local/usr needs
// no special case.
func environmentLine() string {
	return "export PATH=\"$HOME/.local/usr/bin${PATH:+:$PATH}\"\n" +
		"export LD_LIBRARY_PATH=\"$HOME/.local/usr/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\"\n"
}

func shellStore(systemStore, userStore, name, version string) string {
	if isRealDir(filepath.Join(systemStore, name, version)) {
		return systemStore
	}
	return userStore
}

// userGenerations lists the canonical numeric generation dirs under genRoot,
// ascending — the same candidates userPruneGenerations considers (aliases and
// hand-made junk never count).
func userGenerations(genRoot string) []int {
	entries, err := os.ReadDir(genRoot)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		g, err := strconv.Atoi(e.Name())
		if err != nil || g < 0 || !e.IsDir() || e.Name() != strconv.Itoa(g) {
			continue
		}
		out = append(out, g)
	}
	sort.Ints(out)
	return out
}

// readableUserGenerations keeps the generations whose generation.json still
// loads: the list rollback can act on (user twin of readableGenerations).
func readableUserGenerations(genRoot string) []int {
	var out []int
	for _, g := range userGenerations(genRoot) {
		if _, err := loadMetadata(filepath.Join(genRoot, strconv.Itoa(g), "generation.json")); err == nil {
			out = append(out, g)
		}
	}
	return out
}

// genHomeRels lists the farm-relative files stamped under a generation's
// home/ tree, sorted; a gone home/ tree (hand-deleted generation) yields no
// entries, so callers self-heal.
func genHomeRels(genDir string) ([]string, error) {
	home := filepath.Join(genDir, "home")
	paths, err := walkTree(home)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	rels := make([]string, 0, len(paths))
	for _, p := range paths {
		rels = append(rels, strings.TrimPrefix(p, home+"/"))
	}
	return rels, nil
}

// flipAlias repoints genRoot/current at target (a relative generation name)
// atomically: symlink to a temp name, rename over current.
func flipAlias(current, target string) error {
	tmp := current + ".new"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, current)
}

func userPruneGenerations(genRoot string, keep int, protect []int) error {
	gens := userGenerations(genRoot)
	// prunePlan returns the survivors; everything else gets deleted.
	keepSet := make(map[int]bool)
	for _, g := range prunePlan(gens, keep, protect) {
		keepSet[g] = true
	}
	for _, g := range gens {
		if keepSet[g] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(genRoot, strconv.Itoa(g))); err != nil {
			return err
		}
	}
	return nil
}

// ponytail: remote (mirror+branches) user repos are lock-only for fetch;
// per-pin repo URLs land when user-level AUR follow-up needs them
func userIndexes(extra []userRepo, tmp string) ([]string, error) {
	var out []string
	for _, repo := range extra {
		var indexes []string
		var err error
		switch repo.repoType {
		case "arch":
			base, branches := repo.mirror, repo.branches
			if repo.src != "" {
				// local arch repo: ALPM dir under the entry name, like streamIndexes
				base, branches = "file://"+repo.src, []string{repo.name}
			}
			indexes, err = fetchArchIndexes(base, branches, "x86_64", tmp)
		case "apk":
			switch {
			case repo.src != "":
				indexes, err = fetchIndexes("", nil, []localRepoRef{{name: repo.name, src: repo.src}}, tmp)
			case len(repo.branches) == 0:
				return nil, fmt.Errorf("user repo %s: apk repo needs src or branches", repo.name)
			default:
				indexes, err = fetchIndexes(repo.mirror, repo.branches, nil, tmp)
			}
		default:
			return nil, fmt.Errorf("apply: unsupported repo type %q", repo.repoType)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, indexes...)
	}
	return out, nil
}

// linkState describes the state of a symlink in the farm.
type linkState uint8

const (
	linkAbsent linkState = iota
	linkManaged
	linkForeign
)

// farmOp describes the operation to perform on a symlink.
type farmOp uint8

const (
	farmLink farmOp = iota
	farmUnlink
	farmRefuse
)

// farmAction describes a single symlink operation.
type farmAction struct {
	op  farmOp
	rel string
}

// planFarm computes the symlink operations needed to transition from oldFiles
// to newFiles, given the current state of the farm. The result is sorted by rel.
//
// Rules:
// - newFiles rels with linkForeign state yield farmRefuse.
// - newFiles rels with linkAbsent state yield farmLink.
// - oldFiles rels not in newFiles with linkManaged state yield farmUnlink.
// - oldFiles rels not in newFiles with linkForeign state are ignored (never touch user files).
// - oldFiles rels in newFiles (old∩new) are ignored; alias move handles them.
func planFarm(oldFiles, newFiles []string, state map[string]linkState) []farmAction {
	oldSet := make(map[string]bool)
	for _, rel := range oldFiles {
		oldSet[rel] = true
	}

	newSet := make(map[string]bool)
	for _, rel := range newFiles {
		newSet[rel] = true
	}

	var actions []farmAction

	// Process newFiles: link absent, refuse foreign.
	for _, rel := range newFiles {
		s := state[rel]
		switch s {
		case linkAbsent:
			actions = append(actions, farmAction{op: farmLink, rel: rel})
		case linkForeign:
			actions = append(actions, farmAction{op: farmRefuse, rel: rel})
		case linkManaged:
			// Ignore if in both old and new; alias move handles it.
			// If only in new, it's already managed, no action.
		}
	}

	// Process oldFiles: unlink managed rels not in newFiles.
	for _, rel := range oldFiles {
		if newSet[rel] {
			// In both old and new; skip (alias move handles it).
			continue
		}
		s := state[rel]
		if s == linkManaged {
			actions = append(actions, farmAction{op: farmUnlink, rel: rel})
		}
		// linkForeign or linkAbsent: ignore.
	}

	// Sort by rel.
	sort.Slice(actions, func(i, j int) bool {
		return actions[i].rel < actions[j].rel
	})

	return actions
}
