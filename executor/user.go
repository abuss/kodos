package main

// user.go — kodos user apply|status|rollback|shell (#14): user-level
// generations under ~/.kodos — packages into the per-user store, a $HOME
// file farm, a sourceable environment; activation is one-directional (only
// the user ever applies their own profile). Design:
// docs/superpowers/specs/2026-12-02-user-level-install-design.md

import (
	"encoding/base64"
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
	"syscall"
)

var userSystemConfigPath = "/etc/kodos/config.lua"

// user-level installs keep their own store under $HOME/.cache/kodos/store:
// the merged generation trees hardlink from it, and hardlinks cannot cross
// filesystems, so the system /kod/store is never part of a user profile.

type userRepo struct {
	name, repoType, mirror, src string
	branches                    []string
}

type userPackage struct {
	Repo    string `json:"repo"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// userArtifact — #105: a profile-vouched sha256-pinned binary; the stanza
// IS the lock (no index, no resolution).
type userArtifact struct {
	Name    string `json:"name"`
	Src     string `json:"src"`
	Sha256  string `json:"sha256"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Git     *struct {
		Repo  string `json:"repo"`
		Tag   string `json:"tag"`
		Asset string `json:"asset"`
	} `json:"git"`
}

type userFile struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Src      string `json:"src"` // "fetch:<name>/<path>"; plain srcs were inlined by userconf.lua
	Link     string `json:"link"`
	Mode     string `json:"mode"`
	Encoding string `json:"encoding"` // "base64" for src entries; "" = literal
}

// userFetch is one fetch entry from the merged config: a repo the Go side
// downloads under ~/.kodos/fetch before file staging (config carries data
// only; git is invoked here).
type userFetch struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	Ref  string `json:"ref"`
}

// userSetting is one settings action emitted by userconf.lua's settings
// registry: either a ready argv vector or a whole-file write. The Go side
// never interprets the tool, only the argv or the file (see
// runUserSettings).
type userSetting struct {
	Writer   string   `json:"writer"`
	Argv     []string `json:"argv"`
	Tolerant bool     `json:"tolerant"`
	Dbus     bool     `json:"dbus"`
	Path     string   `json:"path,omitempty"` // file writer: HOME-relative
	Content  string   `json:"content,omitempty"`
	Mode     string   `json:"mode,omitempty"` // octal text, default 0644
}

// writeUserSettingFile runs a file-writing action (#47): whole-content
// write at a HOME-relative path, so applies converge idempotently (rc
// files and ssh config are the config's to own — never appended to).
// Parent dirs are created 0700; mode is enforced even over a
// pre-existing file (ssh refuses loose-permission configs).
func writeUserSettingFile(s userSetting) error {
	home := os.Getenv("HOME")
	if home == "" {
		return fmt.Errorf("settings %s: HOME is not set", s.Writer)
	}
	if filepath.IsAbs(s.Path) || strings.Contains(s.Path, "..") {
		return fmt.Errorf("settings %s: path must be HOME-relative without '..': %s",
			s.Writer, s.Path)
	}
	mode := os.FileMode(0o644)
	if s.Mode != "" {
		m, err := strconv.ParseUint(s.Mode, 8, 32)
		if err != nil {
			return fmt.Errorf("settings %s: bad mode %q", s.Writer, s.Mode)
		}
		mode = os.FileMode(m)
	}
	dest := filepath.Join(home, s.Path)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("settings %s: %w", s.Writer, err)
	}
	if err := os.WriteFile(dest, []byte(s.Content), mode); err != nil {
		return fmt.Errorf("settings %s: %w", s.Writer, err)
	}
	if err := os.Chmod(dest, mode); err != nil { // WriteFile skips perms on existing files
		return fmt.Errorf("settings %s: %w", s.Writer, err)
	}
	return nil
}

// runUserSettings executes settings actions after the farm is active, so the
// tools they call (git, gsettings) are already on PATH. Actions never go
// through a shell: argv only, which is why GVariant values carrying quotes
// and parens need no escaping anywhere. Dbus-backed actions need a session
// bus; without one (plain ssh apply) each gets a private bus from
// dbus-run-session, whose dconf-service flushes the user db on exit. Tolerant
// actions (missing schema on a headless box, tool not installed) print SKIP
// instead of failing the apply.
func runUserSettings(settings []userSetting) error {
	for _, s := range settings {
		if s.Path != "" { // file writer: no argv involved
			if err := writeUserSettingFile(s); err != nil {
				return err
			}
			continue
		}
		if len(s.Argv) == 0 {
			return fmt.Errorf("settings %s: empty argv", s.Writer)
		}
		argv := s.Argv
		if s.Dbus && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
			argv = append([]string{"dbus-run-session", "--"}, argv...)
		}
		// Output goes through a file, never a pipe: a dbus-wrapped tool's
		// private bus auto-activates helpers (gvfsd-fuse) that outlive the
		// tool holding the inherited pipe, so CombinedOutput() would wait
		// for an EOF that never comes — apply hung there on odin
		// 2026-12-07, generation lock held. Run() only needs the direct
		// child; a lingering grandchild on a file is harmless.
		cmd := exec.Command(argv[0], argv[1:]...)
		outFile, err := os.CreateTemp("", "kodos-setting-*")
		if err != nil {
			return fmt.Errorf("settings %s: %w", s.Writer, err)
		}
		outPath := outFile.Name()
		cmd.Stdout, cmd.Stderr = outFile, outFile
		err = cmd.Run()
		outFile.Close()
		out, _ := os.ReadFile(outPath)
		os.Remove(outPath)
		if err == nil {
			continue
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		if s.Tolerant {
			fmt.Printf("SKIP %s: %s: %s\n", s.Writer, s.Argv[0], msg)
			continue
		}
		return fmt.Errorf("settings %s: %s: %s", s.Writer, strings.Join(s.Argv, " "), msg)
	}
	return nil
}

// userFileContent decodes a config file entry's payload. userconf.lua
// base64-encodes `src` files (binary payloads cannot travel the JSON
// handoff as raw bytes); everything else is literal text.
func userFileContent(f userFile) ([]byte, error) {
	if f.Encoding == "" {
		return []byte(f.Content), nil
	}
	if f.Encoding != "base64" {
		return nil, fmt.Errorf("file %s: unknown encoding %q", f.Path, f.Encoding)
	}
	b, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		return nil, fmt.Errorf("file %s: bad base64 content: %w", f.Path, err)
	}
	return b, nil
}

// resolveUserFetches materializes declared fetch entries under
// ~/.kodos/fetch BEFORE file staging: link and fetch: src entries read from
// these trees. An existing clone refreshes tolerantly (an offline apply keeps
// the last fetched content); a first-clone failure is fatal — the entries
// referencing it honestly cannot stage. The fetch dir sits outside the
// generation root, so user-store GC never touches it.
// ponytail: ref is a branch name; changing it on an existing clone needs
// rm ~/.kodos/fetch/<name> (the tolerant pull then just keeps the old branch).
func resolveUserFetches(home string, fetches map[string]userFetch) error {
	names := make([]string, 0, len(fetches))
	for name := range fetches {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic clone/refresh order
	for _, name := range names {
		f := fetches[name]
		if f.Type != "git" {
			return fmt.Errorf("fetch %s: unsupported type %q", name, f.Type)
		}
		dir := filepath.Join(home, ".kodos", "fetch", name)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			args := []string{"-C", dir, "pull", "--ff-only"}
			if f.Ref != "" {
				args = append(args, "origin", f.Ref)
			}
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				fmt.Printf("SKIP fetch %s: git pull: %s\n", name, strings.TrimSpace(string(out)))
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
			return err
		}
		args := []string{"clone", "--depth", "1"}
		if f.Ref != "" {
			args = append(args, "--branch", f.Ref)
		}
		args = append(args, f.URL, dir)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("fetch %s: git clone: %s", name, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// fetchTarget resolves a "fetch:<name>/<path>" reference to an absolute path
// under <home>/.kodos/fetch. validate.lua checked the shape; this is the
// trust-boundary re-check — a reference can never escape the fetch tree.
func fetchTarget(home, ref string) (string, error) {
	rest := strings.TrimPrefix(ref, "fetch:")
	if rest == ref {
		return "", fmt.Errorf("must be a fetch: reference (got %q)", ref)
	}
	name, sub, ok := strings.Cut(rest, "/")
	if !ok || name == "" || sub == "" || name == "." || name == ".." {
		return "", fmt.Errorf("must be fetch:<name>/<path> (got %q)", ref)
	}
	for _, seg := range strings.Split(sub, "/") {
		if seg == "" || seg == ".." {
			return "", fmt.Errorf("path must stay inside the fetch tree (got %q)", ref)
		}
	}
	return filepath.Join(home, ".kodos", "fetch", name, filepath.FromSlash(sub)), nil
}

// stageUserFiles materializes the profile's home/ tree inside the staged
// generation. content entries are written as files; fetch: src entries are
// read from the resolved fetch tree (userconf.lua deliberately leaves them
// unresolved); link entries become actual symlinks INTO the fetch tree, so
// the farm link chains through (<home>/<rel> -> current/home/<rel> -> fetch
// target) and conflict refusal, aged-out unlinks and the atomic alias flip
// all apply to trees for free. mode is ignored on links (symlinks carry no
// mode on Linux). Returns the sorted farm rels.
func stageUserFiles(files map[string]userFile, stageDir, home string) ([]string, error) {
	byPath := make(map[string]userFile, len(files))
	rels := make([]string, 0, len(files))
	for _, f := range files {
		byPath[f.Path] = f
		rels = append(rels, f.Path)
	}
	sort.Strings(rels)
	for i := 1; i < len(rels); i++ {
		if rels[i] == rels[i-1] {
			return nil, fmt.Errorf("files: two entries claim the same path %q (winner would be arbitrary)", rels[i])
		}
	}
	for _, rel := range rels {
		f := byPath[rel]
		if rel == "" {
			return nil, fmt.Errorf("files: empty path")
		}
		mode := os.FileMode(0644)
		if f.Mode != "" {
			m, err := strconv.ParseInt(f.Mode, 8, 32) // "0600" is a valid base-8 literal
			if err != nil {
				return nil, fmt.Errorf("file %s: bad mode %q (octal string, e.g. \"0600\")", rel, f.Mode)
			}
			if m < 0 || m > 0o7777 {
				return nil, fmt.Errorf("file %s: mode %q out of range (octal 0..7777)", rel, f.Mode)
			}
			mode = os.FileMode(m)
		}
		path := filepath.Join(stageDir, "home", rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, err
		}
		if f.Link != "" {
			target, err := fetchTarget(home, f.Link)
			if err != nil {
				return nil, fmt.Errorf("file %s.link: %w", rel, err)
			}
			if _, err := os.Lstat(target); err != nil {
				return nil, fmt.Errorf("file %s.link: link target missing: %s", rel, target)
			}
			if err := os.Symlink(target, path); err != nil {
				return nil, err
			}
			continue
		}
		var data []byte
		if f.Src != "" { // fetch: src: userconf.lua left it for us to read
			srcPath, err := fetchTarget(home, f.Src)
			if err != nil {
				return nil, fmt.Errorf("file %s.src: %w", rel, err)
			}
			if data, err = os.ReadFile(srcPath); err != nil {
				return nil, fmt.Errorf("file %s.src: %w", rel, err)
			}
		} else {
			var err error
			if data, err = userFileContent(f); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(path, data, os.FileMode(mode)); err != nil {
			return nil, err
		}
	}
	return rels, nil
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
	if os.Geteuid() == 0 {
		// root would route the user store at /kod/store (shellStorePath's
		// root rule): user apply would then FETCH into the system store and
		// its generation-counted prune would DELETE live system entries.
		// User installs live entirely in the invoking user's HOME.
		return fmt.Errorf("user: refusing to run as root (user installs never use /kod/store; for the system profile use: kodos apply)")
	}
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
	rs, err := reposFromStream(af)
	if err != nil {
		return err
	}

	// "base" is generate.lua's hardcoded name for the machine's remote
	// repo, so it is reserved even when no system local repo uses it.
	repoNames := make([]string, 0, len(rs.localRepos)+1)
	repoNames = append(repoNames, "base")
	for _, repo := range rs.localRepos {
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
		Packages  []userPackage        `json:"packages"`
		Files     map[string]userFile  `json:"files"`
		Fetch     map[string]userFetch `json:"fetch"`
		Repos     []userRepoJSON       `json:"repos"`
		Settings  []userSetting        `json:"settings"`
		Artifacts []userArtifact       `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(userOut), &decoded); err != nil {
		return fmt.Errorf("parse user config: %w", err)
	}
	uc := userConfig{Packages: decoded.Packages, Files: decoded.Files}
	for _, repo := range decoded.Repos {
		uc.Repos = append(uc.Repos, userRepo{name: repo.Name, repoType: repo.Type, mirror: repo.Mirror, branches: repo.Branches, src: repo.Src})
	}
	// fetches resolve BEFORE staging: link and fetch: src entries read the
	// fetched trees (userconf.lua validated that every reference names a
	// declared entry).
	if err := resolveUserFetches(home, decoded.Fetch); err != nil {
		return err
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
	indexes, err := streamIndexes(rs, tmp)
	if err != nil {
		return err
	}
	extra, err := userIndexes(uc.Repos, tmp)
	if err != nil {
		return err
	}
	indexes = append(indexes, extra...)
	wants := make([]pkgWant, 0, len(uc.Packages))
	var aurNames, flatpakIDs []string
	for _, pkg := range uc.Packages {
		switch pkg.Repo {
		case "aur":
			aurNames = append(aurNames, pkg.Name) // built, never index-locked
		case "flatpak":
			flatpakIDs = append(flatpakIDs, pkg.Name) // state, not packages
		default:
			wants = append(wants, pkgWant{name: pkg.Name, version: pkg.Version})
		}
	}
	pins, err := lockWants(systemDir, indexes, wants, rs.repoType)
	if err != nil {
		return err
	}

	// Task 5: fetch, stamp, activate. The generation lives under the user's
	// own ~/.kodos/generation and its usr tree hardlinks into the user store
	// at $HOME/.cache/kodos/store, so that store must hold EVERY locked
	// package: hardlinks cannot cross filesystems, and /kod/store usually
	// lives on another device (proved EXDEV on odin). The system store is no
	// longer reused for user profiles; it stays read-only and unrelated.
	userStore := shellStorePath(os.Geteuid(), "", os.Getenv("XDG_CACHE_HOME"), home)
	// Every pin — declared AND transitive — must exist in the user store,
	// since the merged tree hardlinks only from there. fetchMissing skips
	// entries already present, so repeat applies stay warm per package.
	fetchVers := make(map[string]string, len(pins))
	for name, p := range pins {
		fetchVers[name] = p.Version
	}
	if len(fetchVers) > 0 {
		x := &executor{
			s:    &system{chroot: home, storeDir: userStore},
			meta: &metadata{SchemaVersion: 1, Distro: af.Distro, Packages: pins},
			arch: "x86_64", mirror: rs.mirror, branches: rs.branches,
		}
		for _, lr := range rs.localRepos {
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
	// AUR wants (#48): build before stamping so the farm walks the fresh
	// store entries like any other package. PATH gains the farm's bin dir:
	// toolchains (git, fakeroot, gcc) come from the host system OR an
	// already-active user profile — #13's rule, no bootstrap chains.
	if len(aurNames) > 0 {
		farmBin := filepath.Join(home, ".local", "usr", "bin")
		os.Setenv("PATH", farmBin+string(os.PathListSeparator)+os.Getenv("PATH"))
		aurPins, err := userBuildAur(filepath.Join(home, ".cache", "kodos", "build"), userStore, af.Distro, aurNames)
		if err != nil {
			return err
		}
		for name, p := range aurPins {
			pins[name] = p
		}
	}
	// #105: artifacts are their own lock — never index-locked, sha-pinned
	// straight into the user store; stampUserUsr then hardlinks them into
	// the farm like any package. A name that already has a pin (package,
	// closure dep, aur) or repeats another artifact is a hard error: no
	// last-write-wins between pins.
	artSeen := map[string]bool{}
	for _, art := range decoded.Artifacts {
		if art.Name == "" || (art.Src == "") == (art.Git == nil) {
			return fmt.Errorf("user artifacts: exactly one of src or git required for %s", art.Name)
		}
		if art.Git != nil && ((art.Git.Tag == "") != (art.Sha256 == "") || art.Git.Asset == "") {
			return fmt.Errorf("user artifacts: %s: git tag+sha256 must pair (or both be absent) and asset is required", art.Name)
		}
		if _, dup := pins[art.Name]; dup || artSeen[art.Name] {
			return fmt.Errorf("user artifacts: %s collides with an existing package or artifact pin", art.Name)
		}
		artSeen[art.Name] = true
		spec := artifactSpec{Name: art.Name, Version: art.Version,
			Src: art.Src, Sha256: art.Sha256, Path: art.Path}
		if art.Git != nil {
			owner, repo, gerr := parseGitRepo(art.Git.Repo)
			if gerr != nil {
				return fmt.Errorf("user artifacts: %s: %v", art.Name, gerr)
			}
			spec.Release = &artifactRelease{Owner: owner, Repo: repo,
				Tag: art.Git.Tag, Asset: art.Git.Asset}
		}
		pin, err := stageArtifact(userStore, spec)
		if err != nil {
			return err
		}
		pins[art.Name] = pin
	}
	for _, pkg := range uc.Packages {
		// flatpak ids never pin (state, not store entries), and AUR names
		// whose build failed already warned: print what actually has a pin.
		if p, ok := pins[pkg.Name]; ok {
			badge := ""
			if p.Repo != "" {
				badge = " [" + p.Repo + "]"
			}
			fmt.Printf("pin %s %s%s\n", pkg.Name, p.Version, badge)
		}
	}
	for _, art := range decoded.Artifacts {
		if p, ok := pins[art.Name]; ok {
			badge := ""
			if p.Repo != "" {
				badge = " [" + p.Repo + "]"
			}
			fmt.Printf("pin %s %s%s\n", art.Name, p.Version, badge)
		}
	}

	genRoot := filepath.Join(home, ".kodos", "generation")
	if err := os.MkdirAll(genRoot, 0755); err != nil {
		return err
	}
	// One apply/rollback at a time: concurrent runs would race
	// nextGeneration, stamping, the alias flip, and the prune.
	unlock, err := generationLock(genRoot)
	if err != nil {
		return err
	}
	defer unlock()
	current := filepath.Join(genRoot, "current")
	oldGen, _ := os.Readlink(current) // "" means no alias (yet)

	n, err := nextGeneration(genRoot)
	if err != nil {
		return err
	}
	genDir := filepath.Join(genRoot, strconv.Itoa(n))
	// Build under a scratch name and rename only when COMPLETE: a failed
	// or interrupted apply can never leave a half-merged generation that
	// status lists and rollback happily activates (".staging" never parses
	// as a generation number, so pruning and numbering ignore leftovers).
	stageDir := genDir + ".staging"
	if err := os.RemoveAll(stageDir); err != nil {
		return err
	}
	defer os.RemoveAll(stageDir) // no-op once the rename below consumes it
	if err := os.MkdirAll(filepath.Join(stageDir, "home"), 0755); err != nil {
		return err
	}
	meta := metadata{SchemaVersion: 1, Generation: n, Distro: af.Distro, Packages: pins, KernelArgs: []string{}}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stageDir, "generation.json"), append(metaJSON, '\n'), 0644); err != nil {
		return err
	}
	// rels are the farm-relative paths from the config (the Lua table keys
	// are just names); sorted for deterministic stamp/REFUSED order.
	rels, err := stageUserFiles(uc.Files, stageDir, home)
	if err != nil {
		return err
	}

	if err := stampUserUsr(stageDir, userStore, pins); err != nil {
		return err
	}
	if err := os.Rename(stageDir, genDir); err != nil {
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

	// Make the freshly activated tree (and the caches the replay below is
	// about to build inside it) visible to GLib BEFORE any settings action
	// runs: odin's apply ended in `SKIP dconf: No schemas installed` ×35
	// because runUserSettings ran before gschemas.compiled existed and GLib
	// could not see ~/.local/usr/share at all. GLib's own defaults stay
	// appended — dropping /usr/local/share:/usr/share stops system schemas
	// resolving.
	userShare := filepath.Join(home, ".local", "usr", "share")
	xdg := userShare + ":/usr/local/share:/usr/share"
	if old := os.Getenv("XDG_DATA_DIRS"); old != "" {
		xdg += ":" + old
	}
	os.Setenv("XDG_DATA_DIRS", xdg)
	runUserHookReplay(filepath.Join(home, ".local", "usr"))

	if err := os.WriteFile(filepath.Join(home, ".kodos", "environment"),
		[]byte(environmentLine()), 0644); err != nil {
		return err
	}

	// flatpak wants (#48): AFTER activation on purpose — the flatpak binary
	// may itself come from the freshly activated farm (PATH already carries
	// it). The remote is the SYSTEM config's repos.flatpak, surfaced via
	// generate's configure_flatpak_remote action: one remote authority,
	// matching the system-side "flatpak without repos.flatpak is an error"
	// rule (a user cannot declare remotes: repos.flatpak is not a valid
	// user repo type).
	if len(flatpakIDs) > 0 {
		remoteName, remoteURL := "", ""
		for _, a := range af.Actions {
			if a["op"] == "configure_flatpak_remote" {
				remoteName, _ = a["name"].(string)
				remoteURL, _ = a["url"].(string)
				break
			}
		}
		if remoteName == "" {
			return fmt.Errorf("user flatpak: system config declares no repos.flatpak remote (needed for %s)", strings.Join(flatpakIDs, ", "))
		}
		if err := userInstallFlatpak(remoteName, remoteURL, flatpakIDs); err != nil {
			return err
		}
	}

	// settings actions (config.dconf, config.git, ...): AFTER activation for
	// the same reason as flatpak — the tools they run may have just arrived
	// from the farm.
	if err := runUserSettings(decoded.Settings); err != nil {
		return err
	}
	fmt.Printf("generation %d active (%d packages)\n", n, len(pins))

	// Flat 5 total generations: prunePlan's keep window counts UNPROTECTED
	// generations, and the new gen n is protected, so the window is 4.
	// (oldGen is deliberately not protected: always second-newest, inside
	// the window anyway.)
	if err := userPruneGenerations(genRoot, 4, []int{n}); err != nil {
		return err
	}
	// #49: after the gen prune on purpose — pruned gens' hardlinks are gone,
	// so the store unlink actually frees space.
	if err := gcUserStore(genRoot, userStore); err != nil {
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
				pin := meta.Packages[name]
				badge := ""
				if pin.Repo != "" {
					badge = " [" + pin.Repo + "]"
				}
				fmt.Fprintf(w, "pin %s %s%s\n", name, pin.Version, badge)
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
	// serialize against a concurrent apply (alias flip vs stamp/prune)
	unlock, err := generationLock(genRoot)
	if err != nil {
		return err
	}
	defer unlock()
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
	bins, err := userShellPlan(home)
	if err != nil {
		return err
	}
	return execWithBinDirs(bins, fs.Args())
}

// userShellPlan lists the farm bin dirs for the current user generation: the
// same merged usr tree the login shell sees via ~/.kodos/environment, so
// prefix-resolving apps behave identically here. BROKEN or absent alias
// returns a named error pointing at kodos user apply — nothing is guessed.
func userShellPlan(home string) ([]string, error) {
	genRoot := filepath.Join(home, ".kodos", "generation")
	cur, why := currentGeneration(home, genRoot)
	if cur < 0 {
		if why == "" {
			return nil, fmt.Errorf("user shell: no current user generation (run kodos user apply)")
		}
		return nil, fmt.Errorf("user shell: %s (run kodos user apply)", why)
	}
	var bins []string
	for _, rel := range []string{".local/usr/bin", ".local/usr/local/bin"} {
		if d := filepath.Join(home, filepath.FromSlash(rel)); lexists(d) {
			bins = append(bins, d)
		}
	}
	if len(bins) == 0 && lexists(filepath.Join(genRoot, "current", "usr")) {
		// the profile exists but the entry link is missing or foreign
		// (REFUSED at apply): do not exec a silently profile-less shell
		fmt.Fprintln(os.Stderr, "NOTE: ~/.local/usr is missing or foreign: the user profile is not on PATH (see REFUSED output of kodos user apply)")
	}
	return bins, nil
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

// stampUserUsr fills the generation's usr tree as a PHYSICAL merge of every
// locked package's whole store usr/ tree — hardlinks, no data copied. This
// mirrors the system generation on purpose: apps that locate themselves via
// realpath(exe) (python's sys.prefix, $ORIGIN siblings across packages) only
// work in a merged tree; a symlink farm always resolves them into one
// isolated store entry, which is what broke meld on odin (#14 review).
// Directories merge; a FILE carried by two packages goes to the first by
// sorted name, losers get a NOTE. Hardlinks need store and generation on one
// filesystem (both under $HOME by default); absolute /usr lookups (gsettings
// schemas, node's global modules) stay system-level-only, unfixable without
// root. The generation's tree is always fresh, so stamping never sees
// previous generations' patches.
func stampUserUsr(genDir, userStore string, pins map[string]pkgPin) error {
	names := make([]string, 0, len(pins))
	for name := range pins {
		names = append(names, name)
	}
	sort.Strings(names)
	owner := make(map[string]string)
	dirOwner := make(map[string]string)
	linkFails := 0
	type absLink struct{ dst, tgt string }
	var absLinks []absLink
	for _, name := range names {
		v := pins[name].Version
		for _, top := range []string{"usr", "opt"} {
			root := filepath.Join(userStore, name, v, top)
			if err := os.MkdirAll(filepath.Join(genDir, top), 0755); err != nil {
				return err
			}
			if err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
				if err != nil {
					if os.IsNotExist(err) {
						return filepath.SkipDir // no store entry at all
					}
					if fi != nil && fi.IsDir() {
						return filepath.SkipDir
					}
					return err
				}
				rel, err := filepath.Rel(root, p)
				if err != nil || rel == "." {
					return err
				}
				dst := filepath.Join(genDir, top, rel)
				ownerPath := filepath.Join(top, rel)
				if fi.IsDir() {
					if prev, dup := owner[ownerPath]; dup {
						fmt.Printf("NOTE: %s %s: %s already provided by %s\n", name, v, filepath.ToSlash(ownerPath), prev)
						return filepath.SkipDir
					}
					if _, seen := dirOwner[ownerPath]; !seen {
						dirOwner[ownerPath] = name
					}
					if st, err := os.Lstat(dst); err == nil {
						if st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
							return nil
						}
						fmt.Printf("NOTE: %s %s: %s is blocked by an existing non-directory entry\n", name, v, filepath.ToSlash(ownerPath))
						return filepath.SkipDir
					} else if !os.IsNotExist(err) {
						return err
					}
					return os.MkdirAll(dst, 0755) // real dirs merge; symlinked dirs do not
				}
				if fi.Mode()&os.ModeType != 0 && fi.Mode()&os.ModeSymlink == 0 {
					return nil // irregular file (fifo, device): package noise, skip
				}
				if prev, dup := owner[ownerPath]; dup {
					fmt.Printf("NOTE: %s %s: %s already provided by %s\n", name, v, filepath.ToSlash(ownerPath), prev)
					return nil
				}
				if prev, dup := dirOwner[ownerPath]; dup {
					fmt.Printf("NOTE: %s %s: %s already provided by %s\n", name, v, filepath.ToSlash(ownerPath), prev)
					return nil
				}
				owner[ownerPath] = name
				if fi.Mode()&os.ModeSymlink != 0 {
					tgt, err := os.Readlink(p)
					if err != nil {
						return err
					}
					if filepath.IsAbs(tgt) {
						absLinks = append(absLinks, absLink{dst, tgt})
						return nil
					}
					return os.Symlink(tgt, dst)
				}
				if err := os.Link(p, dst); err != nil {
					if errors.Is(err, os.ErrExist) {
						return nil
					}
					if err := os.Symlink(p, dst); err != nil && !errors.Is(err, os.ErrExist) {
						return err
					}
					linkFails++
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	// Pass 2 (#86): absolute in-package symlinks (Arch ships e.g.
	// usr/bin/helix -> /usr/lib/helix/hx). Copied verbatim they point at
	// the SYSTEM path — dangling when the profile, not the system,
	// installs the package — while the binary sits in this very farm.
	// Only after every package is linked can we see whether the pinned
	// set itself provides the target; if it does, relink farm-relative,
	// otherwise keep the absolute target (a genuine system dependency).
	resolvedGen, err := filepath.EvalSymlinks(genDir)
	if err != nil {
		return err
	}
	for _, l := range absLinks {
		tgt := l.tgt
		for _, root := range []string{"usr", "opt"} {
			if rest, ok := strings.CutPrefix(tgt, "/"+root+"/"); ok {
				farm := filepath.Join(genDir, root, rest)
				relFarm, relErr := filepath.Rel(genDir, farm)
				lexicallyInside := relErr == nil && relFarm != ".." && !strings.HasPrefix(relFarm, ".."+string(filepath.Separator))
				resolvedFarm, resolveErr := filepath.EvalSymlinks(farm)
				resolvedRel, resolvedRelErr := filepath.Rel(resolvedGen, resolvedFarm)
				resolvedInside := resolveErr == nil && resolvedRelErr == nil && resolvedRel != ".." &&
					!strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator))
				if lexicallyInside && resolvedInside {
					if rel, err := filepath.Rel(filepath.Dir(l.dst), farm); err == nil {
						tgt = rel
					}
				}
				break
			}
		}
		if err := os.Symlink(tgt, l.dst); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if linkFails > 0 {
		fmt.Printf("NOTE: %d files symlinked instead of hardlinked: store and home are on different filesystems, apps that resolve their own location may fail\n", linkFails)
	}
	return patchShebangs(filepath.Join(genDir, "usr"))
}

// patchShebangs rewrites absolute interpreter shebangs in the generation's
// bin trees to that interpreter inside the generation, addressed through the
// current alias (~/.kodos/generation/current/usr/bin/<interp>). Distros pin
// interpreters by absolute path (meld ships #!/usr/bin/python3), which at
// user level would always run the SYSTEM interpreter and miss the profile's
// modules even in a merged tree. Only when the profile provides the
// interpreter; "#!/usr/bin/env X" scripts are left alone (PATH already
// leads with the farm). The rewrite is a private copy: store entries stay
// untouched and shareable.
func patchShebangs(genUsr string) error {
	binBase := filepath.Join(genUsr, "bin")
	aliasBin := filepath.Join(filepath.Dir(genUsr), "..", "current", "usr", "bin")
	for _, dir := range []string{binBase, filepath.Join(genUsr, "local", "bin")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			p := filepath.Join(dir, e.Name())
			// cheap probe first: only the first 512 bytes decide whether a
			// patch is needed, so multi-MB ELF binaries are never slurped
			head := make([]byte, 512)
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			n, _ := io.ReadFull(f, head)
			f.Close()
			probe := string(head[:n])
			if !strings.HasPrefix(probe, "#!") {
				continue
			}
			nl := strings.IndexByte(probe, '\n')
			if nl < 0 {
				continue // one-line file with no newline: leave it
			}
			toks := strings.Fields(probe[2:nl])
			if len(toks) == 0 || !strings.HasPrefix(toks[0], "/") {
				continue
			}
			if d := filepath.Dir(toks[0]); d != "/usr/bin" && d != "/bin" {
				continue
			}
			base := filepath.Base(toks[0])
			if base == "env" || !lexists(filepath.Join(binBase, base)) {
				continue // the profile does not provide this interpreter
			}
			// rewrite is a private copy (the shared store entry stays pristine)
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			toks[0] = filepath.Join(aliasBin, base)
			out := append([]byte("#!"+strings.Join(toks, " ")), data[nl:]...)
			tmp := p + ".kodosstamp"
			mode, err := os.Stat(p)
			if err != nil {
				return err
			}
			if err := os.WriteFile(tmp, out, 0600); err != nil {
				return err
			}
			if err := os.Chmod(tmp, mode.Mode().Perm()); err != nil {
				return err
			}
			if err := os.Rename(tmp, p); err != nil {
				return err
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
		if target == filepath.Join(genRoot, "current", "usr") {
			return nil
		}
		// a symlink anywhere else — even into some generation's home/ tree
		// (a files.path trick) — is not OUR wiring: refuse, never follow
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

// runUserHookReplay rebuilds the cache databases the desktop stack reads from
// the USER tree, using that tree's own tools (<usrTree>/bin, i.e. the
// profile's /usr/bin): gsettings/dconf schemas, icon caches, the desktop
// database, and the MIME database. User twin of the system alpm hook sweep,
// but deliberately NOT a sweep: .hook Exec lines carry absolute /usr/...
// argument paths, which would have to be rewritten to the user tree before
// they could run there — and gdk-pixbuf-query-loaders is excluded even
// though its hook passes every filter, because its cache path and loader
// paths are compiled-in /usr values: at user level it would rebuild the
// SYSTEM pixbuf cache, not the profile's. A tool that is not in the tree is
// skipped silently (no profile ships every rebuilder); one that fails is
// warned about and the rest continue — a cache rebuild must never fail an
// apply.
//
// ponytail: hardcoded four; parse <usrTree>/share/libalpm/hooks/*.hook and
// rewrite the absolute args if this set outgrows itself.
func runUserHookReplay(usrTree string) {
	run := func(tool string, args ...string) {
		bin := filepath.Join(usrTree, "bin", tool)
		if !lexists(bin) {
			return
		}
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "PKGSYSTEM_ENABLE_FSYNC=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Printf("WARNING: user hook %s: %v: %s (continuing)\n", tool, err, strings.TrimSpace(string(out)))
		}
	}
	if dir := filepath.Join(usrTree, "share", "glib-2.0", "schemas"); lexists(dir) {
		run("glib-compile-schemas", dir)
	}
	dirs, _ := filepath.Glob(filepath.Join(usrTree, "share", "icons", "*"))
	for _, dir := range dirs {
		if lexists(filepath.Join(dir, "index.theme")) {
			run("gtk-update-icon-cache", "-q", dir)
		}
	}
	if dir := filepath.Join(usrTree, "share", "applications"); lexists(dir) {
		run("update-desktop-database", "--quiet", dir)
	}
	if dir := filepath.Join(usrTree, "share", "mime"); lexists(dir) {
		run("update-mime-database", dir)
	}
}

// environmentLine renders ~/.kodos/environment: static PATH, LD_LIBRARY_PATH,
// GI_TYPELIB_PATH and XDG_DATA_DIRS lines aimed at the generation's merged
// usr trees (~/.local/usr/**, retargeted by the alias flip), so the file
// never changes across apply/rollback. GI_TYPELIB_PATH is not vanity:
// girepository does not search prefix-relative for a libgirepository living
// outside /usr (odin: gi.require_version("GtkSource","4") fails without it).
// XDG_DATA_DIRS puts the user share dir FIRST but keeps GLib's own defaults
// (/usr/local/share:/usr/share) appended — dropping them stops system
// schemas resolving. The ${VAR:+...}
// guards matter: an empty path element means the current directory to POSIX
// shells and to the dynamic linker alike. A missing PATH dir is harmless, so
// REFUSED .local/usr needs no special case.
func environmentLine() string {
	return "export PATH=\"$HOME/.local/usr/bin:$HOME/.local/usr/local/bin${PATH:+:$PATH}\"\n" +
		"export LD_LIBRARY_PATH=\"$HOME/.local/usr/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\"\n" +
		"export GI_TYPELIB_PATH=\"$HOME/.local/usr/lib/girepository-1.0${GI_TYPELIB_PATH:+:$GI_TYPELIB_PATH}\"\n" +
		"export XDG_DATA_DIRS=\"$HOME/.local/usr/share:/usr/local/share:/usr/share${XDG_DATA_DIRS:+:$XDG_DATA_DIRS}\"\n"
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

// generationLock takes an exclusive advisory lock on <genRoot>/.lock for
// the lifetime of the returned func: apply and rollback must not interleave
// (nextGeneration, stamping, the alias flip and the prune all race otherwise).
func generationLock(genRoot string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(genRoot, ".lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	// LOCK_NB: a hung or orphaned apply must produce a clear error for the
	// next one, not a silent indefinite queue (odin 2026-12-07: three
	// abandoned applies stacked on this flock).
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another kodos user apply is running (%s locked): %w",
			filepath.Join(genRoot, ".lock"), err)
	}
	return func() { f.Close() }, nil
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
