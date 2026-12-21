// kodos — executor spike consuming the IR contract (example/eszkoz/IR.md):
//
//	kodos exec -actions actions.json -metadata generation-N.json -root ROOTFS
//	           [-secrets FILE] [-arch x86_64] [-dry-run]
//	kodos selftest
//
// Spike scope (alpine/apk family): implements the whole offline store/
// generation core — configure_repos, write_file, install_packages (download
// + unpack pinned .apks into the store; .apk is tar.gz), configure_network
// (NM keyfile, secrets resolved from a 0600 file), create_generation,
// activate_generation. Ops needing root/real devices or distro-specific
// settings rendering (partitioning, users, services, bootloader) report
// honestly as not implemented yet; --dry-run plans the full stream.
// Rollback = re-run with an older generation-N.json (activate_generation).
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type executor struct {
	s          *system
	meta       *metadata
	secrets    map[string]string
	arch       string
	mirror     string // captured from configure_repos (#6 always precedes #8)
	branches   []string
	suite      string                                // deb: configure_repos suite (generate.lua emits)
	components []string                              // deb: configure_repos components
	localRepos []struct{ name, url, hostSrc string } // file:// repos from configure_repos
	replayDate string                                // #103 PR 2: lock's archive date (YYYY-MM-DD); empty = dated ALA rungs inert

	rootPart      string            // captured from mount / (bootloader needs UUID)
	chrootMounted bool              // pseudo-fs mounted once
	kernelArgs    []string          // stashed by set_kernel_arguments for grub.cfg
	lastGen       map[string]string // pkg->version of the last create_generation
	apk           string            // apk binary for dependency closure resolution
	resolved      map[string]string // pkg->version full closure from apk simulate

	declaredRunlevels map[string]bool // "runlevel/unit" this stream's enable_service set
	hookRunlevels     map[string]bool // "runlevel/unit" package hooks enabled this run

	needLocaleGen bool // arch/deb: configure_locale armed locale-gen for activation

	metadataFileBytes []byte // raw -metadata file for config_hash if provided
	actionsFileBytes  []byte // raw actions file for config_hash fallback
}

// helpText (#9): the whole command surface, one honest screen. Plumbing is
// marked plumbing; dev harnesses are named as such.
const helpText = `kodos — generation-based declarative machine management

usage: kodos <command> [flags]

  apply [DIR|FILE.lua] [layer.lua ...] [--root DIR] [--dry-run]
        converge this machine onto its config (default /etc/kodos/config.lua;
        secrets.json is read from next to the config): generate -> lock
        against live repo indexes -> new generation -> activate -> prune
  install [--config DIR|FILE.lua] [layer.lua ...] [--device /dev/sdX]
          [--root DIR] [--binary PATH] [--yes] [--force-wipe] [--dry-run]
        install onto a fresh disk: erase confirmation, refuse a disk that is
        mounted here, then apply against --root (default /mnt/kodos-target;
        the stream mounts its own partitions) and sync+unmount when done;
        --binary seeds a kodos into the new generation, --force-wipe
        destroys the existing partition table first (type the disk path to
        confirm)
  status [--root DIR]
        list generations and the boot default
  rollback [N] [-root DIR]
        activate a previous generation (N omitted: previous bootable one)
  lock      record/update/unlock the reproducibility lockfile (#103)
        record: capture the current generation's closure + requested names;
        update: deliberate full re-resolve (prints a diff, installs nothing);
        unlock: remove the lockfile (back to live resolve)
  user apply [-config FILE.lua] [-system FILE.lua]
        resolve the user environment from system seed plus user config, lock it
        against system repo indexes followed by user repos, fetch what is
        missing, and stamp + activate a generation in ~/.kodos
  user status
        list the ~/.kodos generations with the current one, its package
        pins and managed home files; a broken current alias says BROKEN
  user rollback [N]
        activate a previous user generation (N omitted: previous readable
        one; a broken or absent current alias requires N): relinks the home
        farm and rewrites ~/.kodos/environment, without refetching
  user shell [-- cmd args...]
        run cmd with the current user generation's store packages first on
        PATH (default $SHELL); reads only ~/.kodos, and a broken or absent
        current generation is an error naming kodos user apply
  shell -p PKG[@VER] [-p ...] [-config DIR|FILE.lua] [-- cmd args...]
        ephemeral per-package shell (nix-shell equivalent): put those store
        packages first on PATH and exec cmd (default $SHELL); missing ones
        are fetched into the store — /kod/store as root, a per-user cache
        store (~/.cache/kodos/store) otherwise, entries the system store
        already carries are reused without refetch — but no generation is
        staged or activated and live /usr is untouched (not hermetic:
        libs resolve against the running system — add -p for deps)
  selfupdate [--repo DIR] [--out DIR] [--dry-run]
        rebuild kodos from its git repo and apply with the new binary
        (run it with privilege: sudo kodos selfupdate)
  exec -actions A -metadata M -root R [-secrets F] [-arch A] [-dry-run]
        execute a staged actions stream (plumbing: what apply/install run)
  lua SCRIPT [ARGS...]
        run an embedded lua module (plumbing)
  version
        version + build revision
  help
        this text

  dev/test harnesses: selftest, selftest-hook-ns, suitetest
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, helpText)
		os.Exit(2)
	}

	cmd := os.Args[1]
	switch cmd {
	case "version":
		fmt.Println(versionString())
	case "help", "--help", "-h":
		fmt.Print(helpText)
	case "exec":
		if err := cmdExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			if os.Getenv("KODOS_TRACEBACK") != "" {
				debug.PrintStack()
			}
			os.Exit(1)
		}
	case "apply":
		if err := cmdApply(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "install":
		if err := cmdInstall(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "selfupdate":
		if err := cmdSelfUpdate(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "selftest":
		cmdSelftest()
	case "selftest-hook-ns":
		// Inner body of the intra-sweep fixture — called via unshare -r
		// by selftestHookSweep(); requires CAP_SYS_CHROOT (user namespace root).
		selftestHookSweepNS()
	case "status":
		if err := cmdStatus(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "rollback":
		if err := cmdRollback(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "lock":
		if err := cmdLock(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "shell":
		if err := cmdShell(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "user":
		if err := cmdUser(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "suitetest":
		if err := cmdSuitetest(); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	case "lua":
		if err := cmdLua(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n%s", cmd, helpText)
		os.Exit(2)
	}
}

// versionString: every go build is auto-stamped with VCS info (Go 1.18+), so
// a binary on a USB stick or a target machine can name itself: revision +
// commit time as the build date, "(dirty tree)" when built uncommitted.
func versionString() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "kodos: no build info"
	}
	rev, when, dirty := "unknown", "unknown", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
			if len(rev) > 8 {
				rev = rev[:8]
			}
		case "vcs.time":
			when = localZoneStamp(s.Value)
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if dirty {
		when += " (dirty tree)"
	}
	return "kodos " + rev + " built from " + when + ", " + bi.GoVersion
}

// Go embeds vcs.time in UTC; show it in the machine's own zone with an
// explicit offset (the stored instant never changes, only its rendering).
func localZoneStamp(vcsTime string) string {
	t, err := time.Parse(time.RFC3339, vcsTime)
	if err != nil {
		return vcsTime
	}
	return t.In(time.Local).Format(time.RFC3339)
}

func cmdExec(args []string) error {
	actions := flag.NewFlagSet("exec", flag.ContinueOnError)
	metadata := actions.String("metadata", "", "generation-N.json (version lock)")
	root := actions.String("root", "", "target root filesystem directory")
	secrets := actions.String("secrets", "", "secrets store JSON (dotted key -> value, mode 0600)")
	arch := actions.String("arch", "x86_64", "package arch for download URLs")
	apkBin := actions.String("apk", "apk", "apk-tools binary used to resolve the dependency closure")
	dryRun := actions.Bool("dry-run", false, "validate + print the plan, change nothing")
	actionsFile := actions.String("actions", "", "actions.json (IR stream)")

	if err := actions.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if *actionsFile == "" || *metadata == "" || *root == "" {
		return fmt.Errorf("usage: kodos exec -actions A -metadata M -root R [-secrets F] [-arch A] [-dry-run]")
	}

	af, err := loadActions(*actionsFile)
	if err != nil {
		return err
	}
	// Read actions file bytes for config_hash fallback
	afBytes, err := os.ReadFile(*actionsFile)
	if err != nil {
		return err
	}
	meta, err := loadMetadata(*metadata)
	if err != nil {
		return err
	}
	// Read metadata file bytes for config_hash (primary source per brief)
	metaBytes, err := os.ReadFile(*metadata)
	if err != nil {
		return err
	}
	if err := checkDistro(af, meta); err != nil {
		return err
	}
	// system.chroot is used ABSOLUTE everywhere: chrootResolve turns host
	// paths chroot-relative, so a relative -root would double the prefix and
	// every host-side read through it would miss.
	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}

	e := &executor{s: &system{chroot: rootAbs, Distro: af.Distro}, meta: meta, arch: *arch, apk: *apkBin, metadataFileBytes: metaBytes, actionsFileBytes: afBytes}
	// #103 PR 2: a lock under the target root enables dated ALA replay for
	// fetches (malformed lock fails closed, same policy as apply/status).
	rd, err := replayDateForRoot(rootAbs)
	if err != nil {
		return err
	}
	e.replayDate = rd
	if *secrets != "" {
		if err := loadJSON(*secrets, &e.secrets); err != nil {
			return err
		}
	}
	if e.secrets == nil {
		e.secrets = map[string]string{}
	}

	for _, act := range af.Actions {
		op, _ := act["op"].(string)
		if *dryRun {
			fmt.Printf("DRY-RUN %s %s\n", op, summarize(act))
			continue
		}
		fmt.Printf("== %s\n", op)
		if err := e.run(act); err != nil {
			e.umountChroot() // leave no half-mounted pseudo-fs behind
			return err
		}
	}
	if err := e.reconcileRunlevels(); err != nil {
		e.umountChroot()
		return err
	}
	e.umountChroot()
	return nil
}

func cmdSelftest() {
	selftest()
	selftestHookSweep()
}

func cmdSuitetest() error {
	os.Setenv("KODOS_INPROCESS", "1")
	defer os.Unsetenv("KODOS_INPROCESS")
	suites := []string{
		"test-merge.lua",
		"test-validate.lua",
		"test-settings.lua",
		"test-userconf.lua",
		"test-equivalence.lua",
		"test-generate.lua",
		"test-lock.lua",
		"test-deb.lua",
		"test-arch-lock.lua",
		"test-prelude.lua",
	}
	for _, s := range suites {
		out, err := runLuaScript(s, nil, "")
		if err != nil {
			return fmt.Errorf("suite %s FAIL: %w", s, err)
		}
		os.Stdout.WriteString(out)
	}
	return nil
}

func (e *executor) run(act map[string]any) error {
	op, _ := act["op"].(string)
	switch op {
	case "copy_tree":
		return e.copyTree(act)
	case "configure_repos":
		return e.configureRepos(act)
	case "partition_disk":
		return e.partitionDisk(act)
	case "format":
		return e.formatPartition(act)
	case "create_swap":
		return e.createSwap(act)
	case "mount":
		return e.mount(act)
	case "write_file":
		return e.writeFile(act)
	case "install_packages":
		return e.installPackages(act)
	case "configure_locale":
		return e.configureLocale(act)
	case "configure_keyboard":
		return e.configureKeyboard(act)
	case "configure_timezone":
		return e.configureTimezone(act)
	case "load_kernel_modules":
		return e.loadKernelModules(act)
	case "set_kernel_arguments":
		e.kernelArgs = strList(act, "arguments")
		return nil
	case "configure_service":
		return e.configureService(act)
	case "configure_network":
		return e.configureNetwork(act)
	case "create_generation":
		if err := e.createGeneration(act); err != nil {
			return err
		}
		// Package hooks run at CREATE time, chrooted into the RAW generation
		// tree: activation must never expose an unhooked tree. busybox's
		// applet links (/bin/sh, cat, chroot...) are created BY its own hook,
		// so a hook executed after the flip needs tools the incomplete tree
		// no longer ships (live-machine apply round 3: chroot(8) itself went
		// missing mid-apply, current left pointing at a broken generation).
		// e.lastGen = the closure of the generation JUST created (rerun-
		// everything, idempotent-enough for base pkgs, same as bootstrap).
		genDir := e.s.genDir(e.meta.Generation)
		if err := e.runPostInstalls(genDir, e.lastGen); err != nil {
			return err
		}
		return checkGenRunnable(genDir, e.meta.Generation, e.meta.Distro)
	case "activate_generation":
		// just the flip: hooks already ran on this tree at create time;
		// rollback streams carry no create_generation op, so they run none
		// (spec amendment 969b171)
		if err := e.s.activateGeneration(e.s.genDir(e.meta.Generation)); err != nil {
			return err
		}
		// If fstab's /usr bind is live it still points at the OUTGOING
		// generation's tree (bind sources resolve at mount time): swap it
		// onto the new current before anything writes through /usr. On
		// arch, establish the bind on first activation too: post-boot the
		// runtime /usr IS the current gen tree (fstab), so activation
		// hooks (schemas, icon/mime caches) must write the GEN tree, not
		// the on-disk farm the bind will hide.
		if e.meta.Distro == "arch" {
			usr := filepath.Join(e.s.chroot, "usr")
			genUsr := filepath.Join(e.s.chroot, "kod/generation/current/usr")
			if !isMountpoint(usr) && lexists(genUsr) {
				if err := run("mount", "-o", "bind", genUsr, usr); err != nil {
					fmt.Printf("WARNING: /usr bind (live view): %v (boot fstab remounts)\n", err)
				}
			}
			if err := e.remountUsrBind(); err != nil {
				fmt.Printf("WARNING: /usr bind remount: %v (the next boot remounts it)\n", err)
			}
		}
		// Review Focus 2: locale-gen needs the LIVE activated /etc — it can
		// only run after the flip. ponytail: full file regen per activation
		// (locale-gen is idempotent); add a per-locale check if it gets slow.
		// needLocaleGen is only armed by configure_locale's arch/deb branch.
		if e.needLocaleGen {
			if err := e.chrootSh(e.s.chroot, "locale-gen"); err != nil {
				return fmt.Errorf("activate_generation: locale-gen: %w", err)
			}
		}
		// Arch's pacman install hooks never run: the executor installs
		// packages directly, bypassing pacman. Everything they ship is
		// replayed generically at the end of this block (runAlpmHookSweep,
		// Exec lines verbatim from the hook files) against the LIVE
		// activated root, after the flip (they need the final /etc). Parity,
		// not a fix: desktop-file-utils ships /usr/bin/update-desktop-database
		// --quiet with no dir argument, exactly what this block used to run.
		// Only the hooks whose payload kodos must own stay curated here, and
		// they run first.
		if e.meta.Distro == "arch" {
			// The boot-critical pair the sweep deliberately skips: sysusers
			// is NOT WARNING-tolerant, because base's groups (disk, utmp,
			// systemd-journal, kvm...) uncreated leave the system's own
			// udev/tmpfiles/login plumbing broken at boot. The packaged
			// tmpfiles hook runs a broader --create than the /run,/var
			// prefixes kodos owns, so the restricted form stays here.
			if err := e.chrootSh(e.s.chroot, "systemd-sysusers"); err != nil {
				return fmt.Errorf("activate_generation: systemd-sysusers: %w", err)
			}
			if err := e.chrootSh(e.s.chroot,
				"systemd-tmpfiles --create --prefix=/run --prefix=/var"); err != nil {
				fmt.Printf("WARNING: systemd-tmpfiles --create: %v (continuing)\n", err)
			}
			// No 2026 Arch package ships an icon-cache hook (gtk3/gtk4/adwaita/hicolor checked), so this one stays curated.
			if err := e.chrootSh(e.s.chroot,
				"command -v gtk-update-icon-cache >/dev/null || exit 0; "+
					"for d in /usr/share/icons/*/; do [ -e \"$d/index.theme\" ] && "+
					"gtk-update-icon-cache -q \"$d\"; done; exit 0"); err != nil {
				fmt.Printf("WARNING: gtk-update-icon-cache: %v (continuing)\n", err)
			}
			// Generic replay of the alpm transaction hooks the packages ship
			// (schemas, mime/desktop dbs, ca trust, gio/gtk module caches, hwdb…):
			// kodos never runs pacman, so nothing else would. Absolute Exec paths,
			// chrooted into the live root (its /usr bind is the new gen tree),
			// idempotent rebuilds, never fatal: a missing cache is a degraded app,
			// not an unbootable machine.
			e.runAlpmHookSweep(e.s.chroot)
		}
		return nil
	case "create_user":
		return e.createUser(act)
	case "enable_service":
		return e.enableService(act)
	case "enable_home_service":
		return e.enableHomeService(act)
	case "install_bootloader":
		return e.installBootloader(act)
	case "configure_flatpak_remote":
		return e.configureFlatpakRemote(act)
	case "install_flatpak":
		return e.installFlatpak(act)
	case "install_aur_packages":
		return e.installAurPackages(act)
	case "install_artifacts":
		return e.installArtifacts(act)
	default:
		return fmt.Errorf("unknown op %q", op)
	}
}

func summarize(act map[string]any) string {
	switch act["op"] {
	case "partition_disk":
		if act["wipe"] == true {
			return fmt.Sprintf("%s (force-wipe: destroys the existing table)", act["device"])
		}
		return fmt.Sprintf("%v", act["device"])
	case "copy_tree":
		return fmt.Sprintf("%s -> %s", act["src"], act["dst"])
	case "install_packages":
		return fmt.Sprintf("(%d packages)", len(strList(act, "names")))
	case "configure_repos":
		return act["mirror"].(string)
	case "write_file":
		return act["path"].(string)
	case "create_generation":
		return fmt.Sprintf("(%d packages)", len(strList(act, "packages")))
	}
	return ""
}

// ---- implemented ops ----

// renderMirrorList/renderPacmanConf: arch repo config, distro-neutral action
// fields (mirror/branches) -> pacman's files. Defaults stay pacman's own.
func renderMirrorList(mirror string) string {
	return "## kodos-managed: repos.base.mirror\nServer = " + mirror + "/$repo/os/$arch\n"
}

func renderPacmanConf(branches []string) string {
	var b strings.Builder
	b.WriteString("[options]\n")
	// Without an explicit Architecture, every mirror URL that carries the
	// $arch variable fails to resolve on the installed system.
	b.WriteString("Architecture = auto\n")
	b.WriteString("HoldPkg = pacman glibc\n")
	b.WriteString("CleanMethod = KeepCurrent\n")
	b.WriteString("SigLevel = Required DatabaseOptional\n")
	b.WriteString("LocalFileSigLevel = Optional\n")
	b.WriteString("ParallelDownloads = 5\n")
	for _, br := range branches {
		b.WriteString("\n[" + br + "]\nInclude = /etc/pacman.d/mirrorlist\n")
	}
	return b.String()
}

// renderSourcesList: deb's sources.list — one deb line, suite and
// space-joined components. Debuggability only: kodos resolves from the
// index snapshot it fetched itself; apt never runs on the target (no
// deb-src — YAGNI).
func renderSourcesList(mirror, suite string, components []string) string {
	return fmt.Sprintf("deb %s %s %s\n", mirror, suite, strings.Join(components, " "))
}

func (e *executor) configureRepos(act map[string]any) error {
	e.mirror, _ = act["mirror"].(string)
	e.branches = strList(act, "branches")
	// local (file://) repos: captured for BOTH distros — apk resolves them
	// live, arch serves them via getRetry's file:// path (mkarchrepo.sh).
	e.localRepos = nil
	repos, _ := act["repos"].([]any)
	for _, r := range repos {
		m, _ := r.(map[string]any)
		name, url := field(m, "name"), field(m, "url")
		if name == "" || url == "" {
			return fmt.Errorf("configureRepos: malformed repos entry (name=%q url=%q) — generator bug", name, url)
		}
		hostSrc, _ := m["src"].(string)
		e.localRepos = append(e.localRepos, struct{ name, url, hostSrc string }{name, url, hostSrc})
	}
	if e.meta != nil && e.meta.Distro == "deb" {
		e.suite = field(act, "suite")
		e.components = strList(act, "components")
		return e.writeFileTo("/etc/apt/sources.list",
			renderSourcesList(e.mirror, e.suite, e.components), 0o644)
	}
	if e.meta != nil && e.meta.Distro == "arch" {
		// arch: one mirror pattern covers every repo; sections only list names
		if err := e.writeFileTo("/etc/pacman.d/mirrorlist", renderMirrorList(e.mirror), 0o644); err != nil {
			return err
		}
		return e.writeFileTo("/etc/pacman.conf", renderPacmanConf(e.branches), 0o644)
	}
	var b strings.Builder
	for _, br := range e.branches {
		b.WriteString(e.mirror + "/" + br + "\n")
	}
	if err := e.writeFileTo("/etc/apk/repositories", b.String(), 0o644); err != nil {
		return err
	}
	// write per-name .list files for local file:// repos
	for _, lr := range e.localRepos {
		if err := e.writeFileTo("/etc/apk/repositories.d/"+lr.name+".list", lr.url+"\n", 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (e *executor) writeFile(act map[string]any) error {
	path, _ := act["path"].(string)
	content, _ := act["content"].(string)
	content, err := expandUUIDTokens(content, func(dev string) (string, error) {
		return runOut("blkid", "-o", "value", "-s", "UUID", dev)
	})
	if err != nil {
		return fmt.Errorf("write_file %s: %w", path, err)
	}
	content, err = expandMachineIdTokens(content, e.targetMachineId)
	if err != nil {
		return fmt.Errorf("write_file %s: %w", path, err)
	}
	// config `files` src entries arrive base64-encoded (the IR JSON transport
	// is text-only); tokens above never match inside base64, so expand first.
	if enc, _ := act["encoding"].(string); enc != "" {
		if enc != "base64" {
			return fmt.Errorf("write_file %s: unknown encoding %q", path, enc)
		}
		raw, derr := base64.StdEncoding.DecodeString(content)
		if derr != nil {
			return fmt.Errorf("write_file %s: bad base64 content: %w", path, derr)
		}
		content = string(raw)
	}
	mode := os.FileMode(0o644)
	if s, ok := act["mode"].(string); ok { // config `files` entries carry it
		m, perr := strconv.ParseInt(s, 8, 32) // "0600" is a valid base-8 literal
		if perr != nil {
			return fmt.Errorf("write_file %s: bad mode %q (octal string, e.g. \"0600\")", path, s)
		}
		mode = os.FileMode(m & 0o7777)
	} else if path == "/etc/sudoers" || strings.HasPrefix(path, "/etc/sudoers.d/") {
		mode = 0o440 // sudo silently ignores sudoers files it deems too open
	}
	return e.writeFileTo(path, content, mode)
}

func (e *executor) writeFileTo(path, content string, mode os.FileMode) error {
	// resolve chroot-rooted managed links first: the live etc entry may be a
	// symlink into /kod, and those targets are only meaningful rooted at the
	// chroot — the host runs an arbitrary distro with its own root layout.
	p := e.s.chrootResolve(filepath.Join(e.s.chroot, path))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		return err
	}
	// WriteFile KEEPS the mode of a pre-existing file: a managed write with a
	// different mode (the 0600 secrets sidecar) must never inherit an old one.
	return os.Chmod(p, mode)
}

// targetMachineId reads the target's existing /etc/machine-id (so the id is
// stable across applies) or, if absent/corrupt, generates a fresh random 32
// lowercase hex id — the same shape systemd-machine-id-setup produces.
func (e *executor) targetMachineId() (string, error) {
	p := e.s.chrootResolve(filepath.Join(e.s.chroot, "etc/machine-id"))
	existing, _ := os.ReadFile(p)
	return resolveMachineId(string(existing), func() (string, error) {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		return hex.EncodeToString(b[:]), nil
	})
}

// installPackages resolves the FULL dependency closure with apk's own
// solver (add --simulate; the config's names are requests, not a closure:
// busybox/musl/baselayout arrive only via depends), then fetches each .apk
// into the store. lockfile.lua now locks the whole closure, so this live
// resolve ENFORCES the lock: pinned version resolving elsewhere = hard lock
// drift error; a dep the live repos added that the lock lacks is loud
// (repo moved after locking — re-snapshot and relock).
func (e *executor) installPackages(act map[string]any) error {
	if e.mirror == "" {
		return fmt.Errorf("install_packages before configure_repos: no repos captured")
	}
	names := strList(act, "names")
	if e.meta.Distro == "arch" || e.meta.Distro == "deb" {
		// lockfile.lua already emitted the FULL closure as pins: the pins
		// ARE the resolved set; no live solver on the arch/deb exec paths.
		for _, n := range names {
			if _, ok := e.meta.Packages[n]; !ok {
				return fmt.Errorf("install_packages %s: not pinned in generation metadata", n)
			}
		}
		resolved := map[string]string{}
		for n, pin := range e.meta.Packages {
			resolved[n] = pin.Version
		}
		if err := e.fetchMissing(resolved); err != nil {
			return err
		}
		e.resolved = resolved
		fmt.Printf("install_packages: %d requested -> %d pinned (arch/deb: lockfile closure is authoritative)\n",
			len(names), len(resolved))
		return nil
	}
	addArgs := []string{}
	for _, n := range names {
		if pin, ok := e.meta.Packages[n]; ok {
			addArgs = append(addArgs, n+"="+pin.Version)
		} else {
			addArgs = append(addArgs, n)
		}
	}
	resolved, err := e.apkSimulate(addArgs)
	if err != nil {
		return err
	}
	var unpinned []string
	for name, ver := range resolved {
		if pin, ok := e.meta.Packages[name]; ok {
			if pin.Version != ver {
				return fmt.Errorf("lock drift: %s resolves to %s but metadata pins %s",
					name, ver, pin.Version)
			}
		} else {
			unpinned = append(unpinned, name+"-"+ver)
		}
	}
	if err := e.fetchMissing(resolved); err != nil {
		return err
	}
	slices.Sort(unpinned)
	if len(unpinned) > 0 {
		fmt.Printf("WARNING: %d deps NOT in the locked closure (repo drifted since the lock — re-snapshot indexes and relock): %s\n",
			len(unpinned), strings.Join(unpinned, " "))
	}
	e.resolved = resolved
	fmt.Printf("install_packages: %d requested -> %d resolved (full closure)\n", len(names), len(resolved))
	return nil
}

// apkSimulate: scratch apk db under <chroot>/.kodos-apkdb keeps the solver
// out of the generation/activation model entirely.
func (e *executor) apkSimulate(addArgs []string) (map[string]string, error) {
	db := filepath.Join(e.s.chroot, ".kodos-apkdb")
	os.MkdirAll(filepath.Join(db, "lib/apk/db"), 0o755)
	os.MkdirAll(filepath.Join(db, "etc/apk"), 0o755)
	if !lexists(filepath.Join(db, "lib/apk/db/installed")) {
		os.WriteFile(filepath.Join(db, "lib/apk/db/installed"), nil, 0o644)
	}
	if !lexists(filepath.Join(db, "etc/apk/world")) {
		os.WriteFile(filepath.Join(db, "etc/apk/world"), nil, 0o644)
	}
	args := []string{"--root", db, "--no-cache", "--allow-untrusted"}
	for _, b := range e.branches {
		args = append(args, "-X", e.mirror+"/"+b)
	}
	for _, lr := range e.localRepos {
		// Use host-abs src path when available (declarative, from generate.lua);
		// fall back to raw url for host-absolute file:// test repos (Task 7 path).
		url := lr.url
		if lr.hostSrc != "" {
			url = "file://" + lr.hostSrc
		}
		args = append(args, "-X", url)
	}
	args = append(args, "add", "--simulate")
	args = append(args, addArgs...)
	out, err := runOut(e.apk, args...)
	if err != nil {
		return nil, fmt.Errorf("apk dependency resolve: %w", err)
	}
	resolved := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, ") Installing "); i >= 0 {
			rest := line[i+len(") Installing "):]
			name, ver, ok := strings.Cut(rest, " (")
			if !ok {
				continue
			}
			resolved[name] = strings.TrimSuffix(ver, ")")
		}
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("apk resolved nothing: %s", out)
	}
	return resolved, nil
}

// fetchParallel: bounded mirror-fetch concurrency (#34). Constant on
// purpose — mirrors do not like large fan-out and nobody has asked for a
// knob (ponytail: revisit only when someone does).
const fetchParallel = 6

// fetchMissing: fetch+unpack every resolved package not already in the store.
// Sorted (map order is random) with one progress line per package: a full
// install is hundreds of downloads over minutes — silence looks like a hang.
// The progress line prints when a fetch *completes* (counter still counts to
// len(todo)); #34's workers interleave the lines, so the mutex keeps each
// line whole.
func (e *executor) fetchMissing(resolved map[string]string) error {
	type pv struct{ name, ver string }
	var todo []pv
	for name, ver := range resolved {
		if dst := filepath.Join(e.s.store(), name, ver); !isRealDir(dst) {
			todo = append(todo, pv{name, ver})
		}
	}
	slices.SortFunc(todo, func(a, b pv) int { return strings.Compare(a.name, b.name) })
	// Store/cache paths are already per-package, so only the first-error
	// record and the progress counter need the mutex. On the first hard
	// error the pool stops STARTING new fetches (drains the channel) and
	// returns after <=fetchParallel in-flight downloads finish: the partial
	// store stays valid — entries land only in their own complete dirs, and
	// the next apply re-fetches just the missing ones (#34).
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		firstEr error
		done    int
	)
	ch := make(chan pv)
	for w := 0; w < min(fetchParallel, len(todo)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range ch {
				mu.Lock()
				aborted := firstEr != nil
				mu.Unlock()
				if aborted {
					continue
				}
				if err := e.fetchUnpack(t.name, t.ver); err != nil {
					mu.Lock()
					if firstEr == nil {
						firstEr = fmt.Errorf("fetch %s %s: %w", t.name, t.ver, err)
					}
					mu.Unlock()
					continue
				}
				mu.Lock()
				done++
				fmt.Printf("  fetch %d/%d: %s %s\n", done, len(todo), t.name, t.ver)
				mu.Unlock()
			}
		}()
	}
	for _, t := range todo {
		ch <- t
	}
	close(ch)
	wg.Wait()
	// Abort visibility (#34 review): progress lines stop mid-count on an
	// abort, which reads like the rest vanished. Say the skip is deliberate
	// (the error itself still surfaces once, via the return, not twice).
	if firstEr != nil && done < len(todo) {
		fmt.Printf("  fetch aborted after %d/%d: rest skipped, next apply re-fetches them\n", done, len(todo))
	}
	return firstEr
}

func (e *executor) fetchUnpack(name, version string) error {
	if e.meta.Distro == "arch" {
		return e.fetchUnpackArch(name, version)
	}
	if e.meta.Distro == "deb" {
		return e.fetchUnpackDeb(name, version)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	var body io.ReadCloser
	var lastErr error
	// try local file:// repos first
	for _, lr := range e.localRepos {
		// Use host-abs src path when available (declarative); fall back to
		// stripping file:// for host-absolute test repos (Task 7 path).
		var base string
		if lr.hostSrc != "" {
			base = lr.hostSrc
		} else {
			base = strings.TrimPrefix(lr.url, "file://")
		}
		apkPath := base + "/" + e.arch + "/" + name + "-" + version + ".apk"
		f, err := os.Open(apkPath)
		if err == nil {
			body = f
			break
		}
		lastErr = err
	}
	if body == nil {
		for _, br := range e.branches {
			url := fmt.Sprintf("%s/%s/%s/%s-%s.apk", e.mirror, br, e.arch, name, version)
			resp, err := getRetry(client, url)
			if err != nil {
				lastErr = err
				continue
			}
			if resp.StatusCode == 200 {
				body = resp.Body
				break
			}
			resp.Body.Close()
			lastErr = fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
		}
	}
	if body == nil {
		return fmt.Errorf("fetch %s-%s: %w", name, version, lastErr)
	}
	defer body.Close()

	dst := filepath.Join(e.s.store(), name, version)
	os.RemoveAll(dst) // re-runs must not inherit half-extracted state
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if err := unpackApkStream(body, dst, name); err != nil {
		os.RemoveAll(dst) // same rule as arch: no half-extracted warm entries
		return err
	}
	return nil
}

// fetchUnpackArch: pinned version+sha256 are the contract — the URL list is
// tried repo by repo (pin's repo first), the download is verified BEFORE any
// store mutation, and a mismatch or 404 fails closed naming name, version
// and every attempted URL (rolling-mirror drift must be loud, never silent).
func (e *executor) fetchUnpackArch(name, version string) error {
	pin, ok := e.meta.Packages[name]
	if !ok || pin.Repo == "" || pin.Checksum == "" || pin.Arch == "" {
		return fmt.Errorf("arch fetch %s-%s: no repo/checksum/arch pin", name, version)
	}
	repos := []string{pin.Repo}
	for _, br := range e.branches {
		if br != pin.Repo {
			repos = append(repos, br)
		}
	}
	// A rolling mirror may have dropped the pinned filename; the archive keeps
	// old tarballs. It is tried last, with the same sha256 pin as the mirror.
	urls := make([]string, 0, len(repos)+len(e.localRepos)+1)
	// local (file://) repos first: self-hosted packages (kodos itself)
	// exist nowhere else; a miss there is one cheap 404 for mirror pkgs.
	for _, lr := range e.localRepos {
		base := lr.url
		if lr.hostSrc != "" {
			base = "file://" + lr.hostSrc
		}
		urls = append(urls, archPkgURL(base, pin.Repo, e.arch, name, version, pin.Arch))
	}
	for _, r := range repos {
		urls = append(urls, archPkgURL(e.mirror, r, e.arch, name, version, pin.Arch))
	}
	urls = append(urls, archArchiveURL(archArchiveBase, name, version, pin.Arch))
	// #103 PR 2: dated ALA replay — the lock's archive date and the days
	// before it, pin's repo first. Inert without a loaded lock.
	if e.replayDate != "" {
		for _, d := range alaDateWalk(e.replayDate) {
			prefix := strings.TrimRight(archArchiveBase, "/") + "/repos/" + strings.ReplaceAll(d, "-", "/")
			for _, r := range repos {
				urls = append(urls, archPkgURL(prefix, r, e.arch, name, version, pin.Arch))
			}
		}
	}
	client := httpsClient(pkgFetchTimeout())
	// One deterministic scratch path for every rung; the single deferred
	// remove covers this and every future error path structurally (the
	// rf.Open path once leaked — same fix as fetchUnpackDeb).
	tmp := filepath.Join(e.s.cache(), name+"-"+version+".pkg.tar.zst.kodos-tmp")
	defer os.Remove(tmp)
	var lastErr error
	var tried []string
	for _, url := range urls {
		tried = append(tried, url)
		// one retry per URL for transport flakes only (dead TLS handshake,
		// mid-stream reset): package fetches are idempotent temp writes.
		// HTTP statuses come back unwrapped, so a rolling-mirror 404 stays
		// exactly as loud as before.
		resp, err := getRetry(client, url)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", url, err)
			continue
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			lastErr = fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
			continue
		}
		os.MkdirAll(e.s.cache(), 0o755)
		f, err := os.Create(tmp)
		if err != nil {
			resp.Body.Close()
			return err
		}
		_, err = io.Copy(f, resp.Body)
		resp.Body.Close()
		f.Close()
		if err != nil {
			lastErr = fmt.Errorf("%s: download: %w", url, err)
			continue
		}
		if err := verifySha256(tmp, pin.Checksum); err != nil {
			return fmt.Errorf("arch fetch %s-%s: %w", name, version, err)
		}
		dst := filepath.Join(e.s.store(), name, version)
		os.RemoveAll(dst)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		rf, err := os.Open(tmp)
		if err != nil {
			return err
		}
		err = unpackArchStream(rf, dst, name)
		rf.Close()
		if err != nil {
			// never leave a half-extracted entry warm: the next apply
			// must re-fetch, not stamp a truncated tree (M4).
			os.RemoveAll(dst)
			return err
		}
		return nil
	}
	return fmt.Errorf("fetch %s-%s: %w (tried: %s)", name, version, lastErr, strings.Join(tried, ", "))
}

// unpackApkStream unpacks a .apk (tar.gz) stream into dst (pure,
// selftested). Modes come from hdr.FileInfo().Mode() IN FULL: .Perm()
// silently drops the setuid/setgid bits, and a sudo/su/passwd that lost
// them breaks guest privilege handling in ways only noticed at boot.
func unpackApkStream(body io.Reader, dst, name string) error {
	gz, err := gzip.NewReader(body) // .apk is a tar.gz
	if err != nil {
		return fmt.Errorf("unpack %s: %w", name, err)
	}
	defer gz.Close()
	return unpackTarStream(gz, dst, name)
}

// unpackTarStream walks an already-decompressed tar into dst (shared by
// apk's tar.gz and arch's .pkg.tar.zst).
func unpackTarStream(r io.Reader, dst, name string) error {
	tr := tar.NewReader(r)
	// dir modes are content too, but applying them DURING the walk locks
	// the subtree against later entries for an unprivileged unpacker
	// (bluez ships /etc/bluetooth 0555: root system fetch never notices,
	// a user-store fetch dies on the first file inside). Collect them and
	// apply after the whole stream is written: modes still end up exact,
	// and chmod needs no write bit on the dir itself.
	type dirMode struct {
		path string
		mode os.FileMode
	}
	var dirModes []dirMode
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			for _, d := range dirModes {
				if err := os.Chmod(d.path, d.mode); err != nil {
					return err
				}
			}
			return nil
		}
		if err != nil {
			return err
		}
		p := filepath.Join(dst, hdr.Name)
		if p == dst {
			// GNU tar ships a "./" root directory entry and real debs carry
			// one (base-passwd 3.6.7 and jq 1.7.1-6+deb13u3, field VM
			// 2026-12-20). dst already exists — callers MkdirAll before
			// unpacking — and a package's root mode must not stomp the
			// store root's mode, so skip the entry. Names resolving
			// outside dst still fail closed below.
			continue
		}
		if !strings.HasPrefix(p, dst+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe path in %s: %s", name, hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			// baselayout ships /tmp + /var/tmp 1777, /root 0700,
			// /var/empty 0555 — recorded below, chmod'ed at the end.
			dirModes = append(dirModes, dirMode{p, hdr.FileInfo().Mode()})
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p) // existing file would keep its OLD mode through O_TRUNC
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_EXCL, hdr.FileInfo().Mode())
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			f.Close()
			// chmod AFTER the copy: the kernel strips setuid/setgid on
			// writes (file_remove_privs) depending on fsuid/capabilities —
			// creation mode alone is not enough for sudo/passwd to work
			// in the guest.
			if err := os.Chmod(p, hdr.FileInfo().Mode()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if err := os.Symlink(hdr.Linkname, p); err != nil {
				return err
			}
		case tar.TypeLink:
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if err := os.Link(filepath.Join(dst, hdr.Linkname), p); err != nil {
				return err
			}
		default:
			fmt.Printf("skip %s: unsupported tar entry %s (%c)\n", hdr.Name, hdr.Name, hdr.Typeflag)
		}
	}
}

// configureNetwork renders NetworkManager keyfiles (same format on all
// supported families). psk travels as a secret reference; the raw value is
// read from the 0600 secrets store here and written ONLY into the 0600
// keyfile. uuids derive from the profile name: reruns are byte-stable.
var kodosUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// connUUID renders a canonical RFC-4122 v4 UUID derived from the
// connection name: same name => same UUID across installs (keyfile
// profiles are declarative), but spelled the way UUID parsers expect.
func connUUID(name string) string {
	sum := sha256.Sum256([]byte("kodos-conn/" + name))
	sum[6] = sum[6]&0x0f | 0x40 // version 4
	sum[8] = sum[8]&0x3f | 0x80 // variant 10xx
	u := hex.EncodeToString(sum[:16])
	return u[0:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:32]
}

// nmFamily renders one NM address-family keyfile section. Absent config
// -> method=auto (DHCP, unchanged default). Present -> method=manual with
// indexed addresses and semicolon-joined lists, per nm-settings-keyfile(5)
// (address1=..., gateway=, dns=a;b;, dns-search=lab;).
func nmFamily(family string, cfg any) string {
	m, ok := cfg.(map[string]any)
	if !ok {
		return "[" + family + "]\nmethod=auto\n"
	}
	var b strings.Builder
	b.WriteString("[" + family + "]\nmethod=manual\n")
	addrs, _ := m["addresses"].([]any)
	for i, a := range addrs {
		s, _ := a.(string)
		fmt.Fprintf(&b, "address%d=%s\n", i+1, s)
	}
	if gw, _ := m["gateway"].(string); gw != "" {
		b.WriteString("gateway=" + gw + "\n")
	}
	for _, f := range []struct{ key, prop string }{
		{"dns", "dns"}, {"domains", "dns-search"},
	} {
		list, _ := m[f.key].([]any)
		if len(list) == 0 {
			continue
		}
		parts := make([]string, 0, len(list))
		for _, x := range list {
			s, _ := x.(string)
			parts = append(parts, s)
		}
		b.WriteString(f.prop + "=" + strings.Join(parts, ";") + ";\n")
	}
	return b.String()
}

func (e *executor) configureNetwork(act map[string]any) error {
	list, _ := act["connections"].([]any)
	for _, item := range list {
		c, _ := item.(map[string]any)
		name, _ := c["name"].(string)
		ctype, _ := c["type"].(string)
		if name == "" || ctype == "" {
			return fmt.Errorf("configure_network: malformed connection entry")
		}
		var nmType, body string
		// #94: match.mac binds the profile to a device MAC via the type
		// section (nmcli's type-specific `mac`); match.name becomes
		// [connection] interface-name below.
		match, _ := c["match"].(map[string]any)
		mac, _ := match["mac"].(string)
		switch ctype {
		case "ethernet":
			nmType = "802-3-ethernet"
			if mac != "" {
				body = "\n[802-3-ethernet]\nmac-address=" + mac + "\n"
			}
		case "wifi":
			nmType = "802-11-wireless"
			ssid, _ := c["ssid"].(string)
			pskRef, _ := c["psk"].(map[string]any)
			key, _ := pskRef["secret"].(string)
			psk, ok := e.secrets[key]
			if !ok {
				return fmt.Errorf("configure_network %s: secret %q not in secrets store", name, key)
			}
			macLine := ""
			if mac != "" {
				macLine = "mac-address=" + mac + "\n"
			}
			body = fmt.Sprintf("\n[wifi]\n%sssid=%s\nmode=infrastructure\n\n[wifi-security]\nkey-mgmt=wpa-psk\npsk=%s\n",
				macLine, ssid, psk)
		default:
			return fmt.Errorf("configure_network %s: unknown type %q", name, ctype)
		}
		// Deterministic v4 UUID from the connection name (stable profile
		// id across installs). Hand-splicing hex once produced a 2-char
		// 4th segment; NM silently rejects such keyfiles (see selftest).
		uuid := connUUID(name)
		if !kodosUUIDRe.MatchString(uuid) {
			return fmt.Errorf("configure_network %s: internal bug, bad uuid %q", name, uuid)
		}
		connBlock := fmt.Sprintf("[connection]\nid=%s\nuuid=%s\ntype=%s\n", name, uuid, nmType)
		if ifname, _ := match["name"].(string); ifname != "" {
			connBlock += "interface-name=" + ifname + "\n"
		}
		content := connBlock + "\n" +
			nmFamily("ipv4", c["ipv4"]) + "\n" +
			nmFamily("ipv6", c["ipv6"]) + body
		p := filepath.Join(e.s.chroot, "/etc/NetworkManager/system-connections", name+".nmconnection")
		os.Remove(p) // never append onto an existing 0600 file
		// parent at vanilla mode 0755 (MkdirAll would otherwise stamp 0700
		// onto /etc/NetworkManager itself); only system-connections is
		// 0700, because it holds keyfiles with psks.
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			return err
		}
		fmt.Printf("wrote %s (mode 0600, psk from secrets)\n", strings.TrimPrefix(p, e.s.chroot))
	}
	return nil
}

func (e *executor) createGeneration(act map[string]any) error {
	// Extract and validate generations_keep from action (default 5)
	generationsKeep := 5
	if k, ok := act["generations_keep"].(float64); ok {
		if int(k) < 1 {
			return fmt.Errorf("create_generation: generations_keep must be >= 1, got %d", int(k))
		}
		generationsKeep = int(k)
	}

	// Resolve the LIVE current symlink to get its generation number.
	// We protect BOTH the live current AND the new idx: current is boot-critical
	// (still active until activate_generation runs), idx is the imminent target.
	protect := []int{e.meta.Generation}
	currentLink := filepath.Join(e.s.root(), "generation", "current")
	if target, err := os.Readlink(currentLink); err == nil {
		liveCurrent, convErr := strconv.Atoi(filepath.Base(target))
		if convErr != nil {
			// Fail closed, and strictly (Atoi, never a %d prefix scan): a
			// present-but-unparseable current (human hand-edit, "2abc") must
			// neither drop the boot-critical gen from protection nor be
			// believed as a number it is not.
			return fmt.Errorf("cannot prune: current alias target %q is not a generation number", target)
		}
		if liveCurrent != e.meta.Generation {
			protect = append(protect, liveCurrent)
		}
	}
	// (if current doesn't exist yet — first install — only idx needs protection)

	// Live /etc edits made after the last activation (shadow's
	// groupadd/useradd rename the managed file away) must be captured into
	// the current store before it is seeded forward into the new generation.
	// (live mode: walk the NEW gen's etc if it exists from a rerun, mutation
	// source = the LIVE root's etc; create-time hook sync gets the gen-side
	// mode via runPostInstalls.)
	if err := e.syncMutatedEtc(filepath.Join(e.s.genDir(e.meta.Generation), "etc"),
		filepath.Join(e.s.chroot, "etc")); err != nil {
		return err
	}
	names := strList(act, "packages")
	toInstall := make(map[string]string, len(names))
	if e.resolved != nil {
		// install_packages already closed the set with apk's solver:
		// the generation carries the FULL closure (musl, busybox, ...)
		for n, v := range e.resolved {
			toInstall[n] = v
		}
		for _, n := range names {
			if _, ok := toInstall[n]; !ok {
				return fmt.Errorf("create_generation: %s missing from resolved closure", n)
			}
		}
	} else {
		// no apk run this process (dry-run/selftest): fall back to pins
		for _, n := range names {
			pin, ok := e.meta.Packages[n]
			if !ok {
				return fmt.Errorf("create_generation: %s not pinned in metadata", n)
			}
			toInstall[n] = pin.Version
		}
	}
	idx := e.meta.Generation
	prev := ""
	if cand := e.s.genDir(idx - 1); idx > 0 && isRealDir(cand) {
		prev = cand
	}
	e.lastGen = toInstall
	genDir, err := e.s.createGeneration(toInstall, idx, prev)
	if err != nil {
		return err
	}
	// Arch has no local kodos.apk: the static binary is an unmanaged file in
	// the active generation. Carry it forward or gen N+1 boots without kodos.
	if err := e.carryUnmanagedKodos(genDir); err != nil {
		return err
	}
	// Write generation.json with metadata + executor stamps
	if err := e.writeGenerationManifest(genDir); err != nil {
		return err
	}

	// Prune old generations, protecting live current + new idx; GC store
	if err := e.s.pruneGenerations(generationsKeep, protect); err != nil {
		return err
	}

	fmt.Printf("generation %d created (%d packages)\n", idx, len(toInstall))
	return nil
}

// stampGeneration writes generation.json manifest for a generation directory,
// stamping metadata with timestamp, config_hash, and kernel_args.
// Used by both executor's create_generation handler and selftest.
func stampGeneration(genDir string, meta *metadata, kernelArgs []string, metadataFileBytes, actionsFileBytes []byte) error {
	// Compute config_hash: sha256 of metadata file if provided, else actions stream
	var configHash string
	if len(metadataFileBytes) > 0 {
		// Primary: hash the -metadata file (version lock is the contract)
		h := sha256.Sum256(metadataFileBytes)
		configHash = hex.EncodeToString(h[:])
	} else if len(actionsFileBytes) > 0 {
		// Fallback: no -metadata (selftest/synth flows), use actions stream
		h := sha256.Sum256(actionsFileBytes)
		configHash = hex.EncodeToString(h[:])
	}

	// Stamp the metadata with manifest fields
	meta.Timestamp = time.Now().UTC().Format(time.RFC3339)
	meta.ConfigHash = configHash
	meta.KernelArgs = kernelArgs

	// Marshal metadata struct directly (now has the extra fields)
	manifestJSON, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal generation manifest: %w", err)
	}

	manifestPath := filepath.Join(genDir, "generation.json")
	if err := os.WriteFile(manifestPath, manifestJSON, 0o644); err != nil {
		return fmt.Errorf("write generation.json: %w", err)
	}
	return nil
}

func (e *executor) writeGenerationManifest(genDir string) error {
	return stampGeneration(genDir, e.meta, e.kernelArgs, e.metadataFileBytes, e.actionsFileBytes)
}
