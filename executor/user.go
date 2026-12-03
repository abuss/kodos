package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var userSystemConfigPath = "/etc/kodos/config.lua"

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
	case "status", "rollback", "shell":
		return fmt.Errorf("user %s: not implemented", args[0])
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

	repoNames := make([]string, 0, len(localRepos))
	for _, repo := range localRepos {
		repoNames = append(repoNames, repo.name)
	}
	repoNamesJSON, err := json.Marshal(repoNames)
	if err != nil {
		return err
	}
	userEntry := *config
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
	const systemStore = "/kod/store"
	fetchVers := make(map[string]string, len(uc.Packages))
	for _, pkg := range uc.Packages {
		if isRealDir(filepath.Join(systemStore, pkg.Name, pins[pkg.Name].Version)) {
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

	var oldFiles []string
	if oldGen != "" {
		oldHome := filepath.Join(genRoot, oldGen, "home")
		paths, err := walkTree(oldHome)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		// old generation dir gone (hand-deleted): nothing to age out, self-heal.
		for _, p := range paths {
			oldFiles = append(oldFiles, strings.TrimPrefix(p, oldHome+"/"))
		}
	}
	// Atomic alias flip: symlink to a temp name, rename over current
	// (Remove-then-Symlink leaves a dangling window).
	tmpLink := current + ".new"
	if err := os.Remove(tmpLink); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Symlink(strconv.Itoa(n), tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, current); err != nil {
		return err
	}

	refused, err := activateFarm(home, filepath.Join(genDir, "home"), oldFiles, rels)
	if err != nil {
		return err
	}
	for _, rel := range refused {
		fmt.Printf("REFUSED %s\n", rel)
	}

	if err := os.WriteFile(filepath.Join(home, ".kodos", "environment"),
		[]byte(environmentLine(userBinDirs(systemStore, userStore, pins))), 0644); err != nil {
		return err
	}

	// ponytail: system generations.keep if someone needs it; user generations keep a flat 5.
	protect := []int{n}
	if oldGen != "" {
		if g, err := strconv.Atoi(oldGen); err == nil {
			protect = append(protect, g)
		}
	}
	if err := userPruneGenerations(genRoot, 5, protect); err != nil {
		return err
	}
	return nil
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

// environmentLine renders ~/.kodos/environment. With no store bin dirs the
// line must not emit a leading colon: an empty PATH element means "." in
// POSIX shells.
func environmentLine(dirs []string) string {
	prefix := ""
	if len(dirs) > 0 {
		prefix = strings.Join(dirs, ":") + ":"
	}
	return fmt.Sprintf("export PATH=\"%s$PATH\"\n", prefix)
}

func shellStore(systemStore, userStore, name, version string) string {
	if isRealDir(filepath.Join(systemStore, name, version)) {
		return systemStore
	}
	return userStore
}

func userPruneGenerations(genRoot string, keep int, protect []int) error {
	var gens []int
	entries, err := os.ReadDir(genRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		g, err := strconv.Atoi(e.Name())
		if err != nil || g < 0 || !e.IsDir() || e.Name() != strconv.Itoa(g) {
			continue // aliases, junk and non-canonical names are never pruned
		}
		gens = append(gens, g)
	}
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

// userKodosDir returns the user-level Kodos configuration directory,
// $HOME/.kodos, or an error if HOME is not set.
func userKodosDir() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return "", fmt.Errorf("user: HOME is not set")
	}
	return filepath.Join(home, ".kodos"), nil
}
