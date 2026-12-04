package main

// shell.go — kodos shell (#37): ephemeral per-package shells (nix-shell
// equivalent). Resolve each -p package (@ver explicit > current-generation
// manifest pin > lockfile-resolved latest), ensure the store entry exists
// (fetch only: no generation is staged or activated, live /usr untouched),
// then exec the command with the store bin dirs first on PATH.
// Store (#14 first slice): root uses /kod/store; a plain user fetches into
// a private cache store (~/.cache/kodos/store) and reads the world-readable
// system store in place, so installed entries never refetch. The rest of
// #14 (user generations under ~/.kodos, user.go) is designed in
// docs/superpowers/specs/2026-12-02-user-level-install-design.md.
// NOT hermetic by design (v1): shared libs resolve against the live /usr;
// a missing dependency surfaces as the command's own not-found/exec error
// and the user names it with another -p. No sandbox, no isolation beyond
// PATH. v2 hermetic mode (scratch hardlink tree via cowCopy + genChroot
// mounts + chroot sh) would reuse existing ops.go machinery — build it
// only if v1 proves wanted.

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type pkgWant struct{ name, version string }

// lockWants resolves package names into their FULL locked closure —
// declared plus transitive depends: consumers (kodos shell, user apply's
// merged-tree stamp) must have every dependency's store entry, not just
// the requests'. Each requested name must resolve.
//
// The lock's ENTRY config is a minimal schema-valid stub, never the real
// system config: config layers MERGE package lists, so entering with the
// system config would flood the wants closure with the entire system
// world (proved on odin: a 15-name user profile locked 697 packages,
// podman/binutils/kernel-world included). repoType only picks the
// backend; indexes arrive explicitly as args. -noboot additionally keeps
// the backend base/kernel/bootloader set out of the closure: a wants
// profile boots nothing, and on arch that set alone is linux + firmware
// + base-meta (300+ MB).
func lockWants(confDir string, indexes []string, wants []pkgWant, repoType string) (map[string]pkgPin, error) {
	tmp, err := os.MkdirTemp("", "kodos-lock-wants-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	layerPath := filepath.Join(tmp, "lock-wants.lua")
	var b strings.Builder
	b.WriteString("return { packages = {")
	for _, w := range wants {
		fmt.Fprintf(&b, "{ repo = %q, name = %q", "base", w.name)
		if w.version != "" {
			fmt.Fprintf(&b, ", version = %q", w.version)
		}
		b.WriteString(" },")
	}
	b.WriteString("} }")
	if err := os.WriteFile(layerPath, []byte(b.String()), 0o600); err != nil {
		return nil, err
	}

	branches := `branches = { "main" }, `
	if repoType == "arch" {
		branches = `branches = { "core", "extra" }, `
	}
	entryPath := filepath.Join(tmp, "lock-entry.lua")
	entrySrc := fmt.Sprintf(`return {
  repos = { base = { type = %q, mirror = "file://lock-stub", %s} },
  system = { host_name = "lock-stub", locale = { default = "C.UTF-8" } },
  boot = { bootloader = { type = "grub", efi = true, timeout = 10 } },
  storage = { devices = { stub = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } },
  generations = { storage = "store", root = "/kod" },
  packages = {},
}`, repoType, branches)
	if err := os.WriteFile(entryPath, []byte(entrySrc), 0o600); err != nil {
		return nil, err
	}

	lockArgs := append([]string{"0", "-noboot"}, indexes...)
	lockArgs = append(lockArgs, "--", entryPath, layerPath)
	lockOut, err := runLuaScript("lockfile.lua", lockArgs, confDir)
	if err != nil {
		return nil, fmt.Errorf("lock: %w", err)
	}
	var lm metadata
	if err := json.Unmarshal([]byte(lockOut), &lm); err != nil {
		return nil, fmt.Errorf("parse lock output: %w", err)
	}
	pins := lm.Packages
	for _, w := range wants {
		if pins[w.name].Version == "" {
			return nil, fmt.Errorf("shell: %s resolved to nothing in the repo indexes", w.name)
		}
	}
	return pins, nil
}

// parsePkgSpec splits one -p argument: name or name@version ('@' appears
// in neither package names nor apk/arch versions, so the split is safe).
func parsePkgSpec(s string) (name, version string, err error) {
	if i := strings.LastIndex(s, "@"); i >= 0 {
		name, version = s[:i], s[i+1:]
		if version == "" {
			return "", "", fmt.Errorf("empty version in -p %q", s)
		}
	} else {
		name = s
	}
	if name == "" {
		return "", "", fmt.Errorf("empty package name in -p %q", s)
	}
	return name, version, nil
}

// shellStorePath: where fetched store entries land. Root uses the
// generations store; a plain user gets the XDG cache store (re-fetchable
// by definition — deleting it costs bandwidth, nothing else). The -store
// flag overrides both.
func shellStorePath(euid int, flagVal, xdgCacheHome, home string) string {
	if flagVal != "" {
		return flagVal
	}
	if euid == 0 {
		return "/kod/store"
	}
	if xdgCacheHome == "" {
		xdgCacheHome = filepath.Join(home, ".cache")
	}
	return filepath.Join(xdgCacheHome, "kodos", "store")
}

// shellBinDirs: store bin dirs for the requested packages, in -p order.
// Entries the world-readable system store already carries are reused in
// place (no re-download); the rest target userStore and get fetched.
// ponytail: v1 prepends usr/bin only (alpine and arch packages carry
// binaries there); usr/sbin joins when someone actually needs it.
func shellBinDirs(systemStore, userStore string, names []string, vers map[string]string) []string {
	var out []string
	for _, n := range names {
		base := userStore
		if isRealDir(filepath.Join(systemStore, n, vers[n])) {
			base = systemStore
		}
		out = append(out, filepath.Join(base, n, vers[n], "usr", "bin"))
	}
	return out
}

// currentManifest loads the active generation's version manifest (the
// same generation.json exec/status read), or nil on a machine that has
// never activated a generation — there everything floats.
func currentManifest(chroot string) (*metadata, error) {
	n, why := currentGeneration(chroot, filepath.Join(chroot, "kod", "generation"))
	if n < 0 {
		if why != "" {
			return nil, fmt.Errorf("shell: %s", why)
		}
		return nil, nil
	}
	return loadMetadata(filepath.Join(chroot, "kod", "generation", fmt.Sprint(n), "generation.json"))
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, " ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func cmdShell(args []string) error {
	fs := flag.NewFlagSet("shell", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(),
			"usage: kodos shell -p PKG[@VER] [-p ...] [-config DIR|FILE.lua] [-root DIR] [-store DIR] [-- cmd args...]")
	}
	var specs stringList
	fs.Var(&specs, "p", "package[@version] to put on PATH (repeatable)")
	config := fs.String("config", "", "config DIR|FILE.lua (default /etc/kodos/config.lua)")
	root := fs.String("root", "/", "target root filesystem")
	store := fs.String("store", "", "package store (default: /kod/store as root, ~/.cache/kodos/store as user)")
	apkBin := fs.String("apk", "apk", "apk binary for closure resolution")
	// Go's flag stops at the first non-flag, so everything from the first
	// positional (or after --) is the command.
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if len(specs) == 0 {
		fs.Usage()
		return fmt.Errorf("shell: at least one -p PKG is required")
	}

	var names []string
	explicit := map[string]string{}
	for _, sp := range specs {
		name, ver, err := parsePkgSpec(sp)
		if err != nil {
			return err
		}
		seen := false
		for _, n := range names {
			if n == name {
				seen = true
				break
			}
		}
		if !seen {
			names = append(names, name)
		}
		if ver != "" {
			explicit[name] = ver
		}
	}

	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	entry, confDir, err := resolveConfig(*config)
	if err != nil {
		return err
	}

	// Repo access comes from the generated stream, same source apply uses.
	genOut, err := runLuaScript("generate.lua", []string{entry, "--inplace"}, confDir)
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

	// version per package: explicit @ver > current-gen manifest pin >
	// floating latest. Everything not answered by the manifest joins a
	// scratch config layer (#20 semantics throughout): explicit @ver
	// becomes a version pin, so the lock output always carries the full
	// checksum/repo/arch records the fetch needs, and a version the repo
	// does not carry fails loudly at lock time.
	var layer []pkgWant
	pins := map[string]pkgPin{}
	man, err := currentManifest(rootAbs)
	if err != nil {
		return err
	}
	for _, n := range names {
		if man != nil && explicit[n] == "" {
			if p := man.Packages[n]; p.Version != "" {
				pins[n] = p
				continue
			}
		}
		layer = append(layer, pkgWant{n, explicit[n]})
	}

	if len(layer) > 0 {
		tmp, err := os.MkdirTemp("", "kodos-shell-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		indexes, err := streamIndexes(mirror, branches, repoType, localRepos, tmp)
		if err != nil {
			return err
		}
		apkAbs := ""
		if abs, err := filepath.Abs(*apkBin); err == nil && lexists(abs) {
			apkAbs = abs
		} else if p, err := exec.LookPath(*apkBin); err == nil && filepath.IsAbs(p) {
			apkAbs = p
		}
		if apkAbs != "" {
			os.Setenv("KODOS_APK", apkAbs)
			defer os.Unsetenv("KODOS_APK")
		}
		locked, err := lockWants(confDir, indexes, layer, repoType)
		if err != nil {
			return err
		}
		for name, pin := range locked {
			pins[name] = pin
		}
	}

	vers := map[string]string{}
	for n, p := range pins {
		vers[n] = p.Version
	}

	// Store selection (#14 first slice): root writes the generations
	// store; a plain user gets a private cache store and can still READ
	// the world-readable system store, so installed packages are reused
	// without refetch. -store overrides both (plumbing/tests).
	systemStore := filepath.Join(rootAbs, "kod", "store")
	storePath := shellStorePath(os.Geteuid(), *store, os.Getenv("XDG_CACHE_HOME"), os.Getenv("HOME"))
	if storePath == "/kod/store" {
		storePath = systemStore // the root default follows -root
	}

	// Fetch the missing store entries through the normal fetch path —
	// fetch-only: the entries land in the store but no generation
	// references them, so the live system is unchanged (a warm store just
	// makes the next shell instant, mirroring nix store reuse).
	fetchVers := vers
	if storePath != systemStore {
		fetchVers = map[string]string{}
		for n, v := range vers {
			if !isRealDir(filepath.Join(systemStore, n, v)) {
				fetchVers[n] = v
			}
		}
	}
	e := &executor{
		s:        &system{chroot: rootAbs, storeDir: storePath},
		meta:     &metadata{SchemaVersion: 1, Distro: af.Distro, Packages: pins},
		arch:     "x86_64",
		mirror:   mirror,
		branches: branches,
	}
	for _, lr := range localRepos {
		e.localRepos = append(e.localRepos,
			struct{ name, url, hostSrc string }{lr.name, lr.url, lr.src})
	}
	if err := e.fetchMissing(fetchVers); err != nil {
		return err
	}

	// PATH-first exec: cwd/HOME unchanged, no wrapper beyond resolving
	// $SHELL. The command itself resolves through the mutated PATH, so
	// store packages can run each other.
	bins := shellBinDirs(systemStore, storePath, names, vers)
	return execWithBinDirs(bins, fs.Args())
}

// execWithBinDirs prepends bins to PATH and execs argv — $SHELL (fallback
// /bin/sh) when argv is empty. The exec tail kodos shell and kodos user
// shell share: PATH-first LookPath, then syscall.Exec in place.
func execWithBinDirs(bins []string, argv []string) error {
	os.Setenv("PATH", strings.Join(append(bins, os.Getenv("PATH")), string(os.PathListSeparator)))
	if len(argv) == 0 {
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		argv = []string{sh}
	}
	prog, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("shell: %s not found on the store+system PATH (missing dependency? add -p <pkg>)", argv[0])
	}
	if err := syscall.Exec(prog, argv, os.Environ()); err != nil {
		return fmt.Errorf("shell: exec %s: %w", prog, err)
	}
	return nil // unreachable: exec replaces the process
}
