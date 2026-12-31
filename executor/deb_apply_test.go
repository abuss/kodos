package main

// TestDebApplyBootstrap: the PR-1 acceptance proof — a deb generation
// applies end to end against an httptest mirror into an EMPTY temp root
// (bootstrap shape): generate.lua proves the deb stream shape, lockfile.lua
// locks the synthetic closure, and cmdExec runs the deb actions against the
// mirror. Kept in its own file (plan Task 7 allowed the split from
// debidx_test.go's unit scope).
//
// The stream omits the device-level ops (partition/format/mount,
// install_bootloader) and configure_locale: the former need real block
// devices, the latter's locale-gen activation hook needs an executable
// target shell a synthetic closure cannot ship. Those paths are pinned by
// their unit tests (files_test.go gates, TestFetchUnpackDeb, apply-level
// suites); everything PR 1 wires for deb — index shape, resolver closure,
// sha-gated fetch/unpack, sources.list, generation create+activate — runs
// here.

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDebApplyBootstrap(t *testing.T) {
	// Fixtures: ktest-base carries etc/hello plus the checkGenRunnable pair
	// (bin/sh, sbin/init — Lstat only, contents irrelevant); ktest-dep
	// carries a marker. Both at pool paths under the mirror.
	base := makeDebFixture(t, "gz",
		debFile{"bin/sh", "sh-stub\n"}, debFile{"sbin/init", "init-stub\n"})
	dep := makeDebFixture(t, "gz", debFile{"etc/dep-marker", "dep-0.5\n"})
	baseSum, depSum := sha256.Sum256(base), sha256.Sum256(dep)

	basePath := "pool/main/k/ktest-base/ktest-base_1.0_amd64.deb"
	depPath := "pool/main/k/ktest-dep/ktest-dep_0.5_amd64.deb"
	pkgs := fmt.Sprintf(`Package: ktest-base
Version: 1.0
Filename: %s
SHA256: %s
Depends: ktest-dep (>= 0.5)

Package: ktest-dep
Version: 0.5
Filename: %s
SHA256: %s
`, basePath, hex.EncodeToString(baseSum[:]), depPath, hex.EncodeToString(depSum[:]))

	// Mini mirror: gzipped Packages at the canonical index path (the test
	// hands lockfile.lua the plain file, test-deb.lua convention) and the
	// .deb fixtures at their pool paths.
	mux := http.NewServeMux()
	mux.HandleFunc("/debian/dists/trixie/main/binary-amd64/Packages.gz", func(w http.ResponseWriter, r *http.Request) {
		gz := gzip.NewWriter(w)
		gz.Write([]byte(pkgs))
		gz.Close()
	})
	mux.HandleFunc("/debian/"+basePath, func(w http.ResponseWriter, r *http.Request) { w.Write(base) })
	mux.HandleFunc("/debian/"+depPath, func(w http.ResponseWriter, r *http.Request) { w.Write(dep) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mirror := srv.URL + "/debian"

	// Minimal deb config + synthetic index in a temp dir.
	confDir := t.TempDir()
	cfgPath := filepath.Join(confDir, "system.lua")
	os.WriteFile(cfgPath, []byte(`return {
    repos = { base = { type = "deb", mirror = "`+mirror+`", suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debtest", locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod" },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "ktest-base" } },
}
`), 0o644)
	idxPath := filepath.Join(confDir, "Packages")
	os.WriteFile(idxPath, []byte(pkgs), 0o644)

	// generate.lua: the deb stream shape — suite/components ride
	// configure_repos (Task 2), default components applied.
	genOut, err := runLuaScript("generate.lua", []string{cfgPath}, confDir)
	if err != nil {
		t.Fatalf("generate.lua: %v", err)
	}
	var gen actionsFile
	if err := json.Unmarshal([]byte(genOut), &gen); err != nil {
		t.Fatalf("generate.lua output not actions JSON: %v\n%s", err, genOut)
	}
	if gen.Distro != "deb" {
		t.Fatalf("distro = %q, want deb", gen.Distro)
	}
	var sawRepos, sawInstall, sawCreate, sawActivate bool
	for _, a := range gen.Actions {
		switch a["op"] {
		case "configure_repos":
			sawRepos = true
			if a["type"] != "deb" || a["suite"] != "trixie" {
				t.Errorf("configure_repos deb fields = %v/%v, want deb/trixie", a["type"], a["suite"])
			}
			if comp, _ := a["components"].([]any); len(comp) == 0 {
				t.Error("configure_repos: no components (backend.default_components must apply)")
			}
		case "install_packages":
			sawInstall = true
		case "create_generation":
			sawCreate = true
		case "activate_generation":
			sawActivate = true
		}
	}
	if !sawRepos || !sawInstall || !sawCreate || !sawActivate {
		t.Fatalf("stream missing ops: repos=%v install=%v create=%v activate=%v",
			sawRepos, sawInstall, sawCreate, sawActivate)
	}

	// lockfile.lua (-noboot keeps the closure to the config's own packages):
	// the generation JSON is cmdExec's metadata.
	lockOut, err := runLuaScript("lockfile.lua",
		[]string{"0", "-noboot", idxPath, "--", cfgPath}, confDir)
	if err != nil {
		t.Fatalf("lockfile.lua: %v", err)
	}

	// cmdExec: deb actions (TestCmdExecLockGate pattern) + that metadata +
	// an EMPTY temp root (bootstrap shape).
	root := t.TempDir()
	actionsPath := filepath.Join(root, "actions.json")
	os.WriteFile(actionsPath, []byte(`{"schema_version":1,"distro":"deb","actions":[
		{"op":"configure_repos","type":"deb","mirror":"`+mirror+`","suite":"trixie","components":["main","contrib"]},
		{"op":"install_packages","names":["ktest-base"]},
		{"op":"create_generation","packages":["ktest-base"],"root":"/kod","generations_keep":5},
		{"op":"activate_generation"}
	]}`), 0o644)
	metadataPath := filepath.Join(root, "generation.json")
	os.WriteFile(metadataPath, []byte(lockOut), 0o644)

	old := os.Stdout
	rp, wp, perr := os.Pipe()
	if perr != nil {
		t.Fatal(perr)
	}
	os.Stdout = wp
	execErr := cmdExec([]string{"-actions", actionsPath, "-metadata", metadataPath, "-root", root})
	wp.Close()
	os.Stdout = old
	out, _ := io.ReadAll(rp)
	if execErr != nil {
		t.Fatalf("cmdExec: %v\n--- stdout ---\n%s", execErr, out)
	}
	if !strings.Contains(string(out), "1 requested -> 2 pinned") {
		t.Errorf("resolved-count line must name the closure size (2):\n%s", out)
	}

	// etc/hello extracted: store dst and the generation dst (seedEtc).
	for _, p := range []string{
		filepath.Join(root, "kod/store/ktest-base/1.0/etc/hello"),
		filepath.Join(root, "kod/generation/0/etc/hello"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	// sources.list carries the deb line.
	want := "deb " + mirror + " trixie main contrib\n"
	if got, err := os.ReadFile(filepath.Join(root, "etc/apt/sources.list")); err != nil || string(got) != want {
		t.Errorf("sources.list = %q (err %v), want %q", got, err, want)
	}
	// Activation flipped current (chroot-absolute target).
	if tgt, err := os.Readlink(filepath.Join(root, "kod/generation/current")); err != nil || tgt != "/kod/generation/0" {
		t.Errorf("current link = %q (err %v), want /kod/generation/0", tgt, err)
	}
}

// debApplySetup: shared infra for the PR-2 apply+lock integration tests —
// the PR 1 trixie-shaped httptest mirror (with per-prefix request counters)
// plus PATH shims that let the FULL generated stream (mounts, locale-gen,
// install_bootloader) run unprivileged: every privileged op resolves
// through exec.Command (run/chrootSh/mount), so stubs stand in (precedent:
// user_test.go's shims). blkid answers the UUID/TYPE queries the mount,
// fstab and bootloader paths make. Returns the root+config of a completed
// apply #1 (live resolve: one index fetch, one pool fetch per closure
// member), the counters, and poolBytes (the live mux's pin->bytes table —
// tests mutate it to simulate mirror rotation).
func debApplySetup(t *testing.T) (root, cfgPath string, dists, pool *atomic.Int64, poolBytes map[string][]byte) {
	t.Helper()

	// Every install-set name must resolve (the closure is fatal on a miss):
	// base + kernel + bootloader + locale sets + the config's own package.
	// base-files/dash/systemd/systemd-sysv model Debian's real usrmerge and
	// boot-critical ownership. ktest-app carries the kernel stamps and a usr/
	// marker for installBootloader's live-/usr re-merge.
	names := []string{"apt", "base-files", "dash", "systemd", "systemd-sysv", "tzdata",
		"linux-image-amd64", "firmware-linux", "grub-efi-amd64", "efibootmgr",
		"locales", "ktest-app"}
	var sb strings.Builder
	poolBytes = map[string][]byte{}
	for _, name := range names {
		fixture := makeDebFixture(t, "gz")
		switch name {
		case "base-files":
			fixture = makeDebFixtureWithLinks(t, "gz", []debLink{
				{"bin", "usr/bin"}, {"sbin", "usr/sbin"}, {"lib", "usr/lib"},
			})
		case "dash":
			fixture = makeDebFixture(t, "gz", debFile{"usr/bin/sh", "sh-stub\n"})
		case "systemd":
			fixture = makeDebFixture(t, "gz", debFile{"usr/lib/systemd/systemd", "init-stub\n"})
		case "systemd-sysv":
			fixture = makeDebFixtureWithLinks(t, "gz", []debLink{
				{"usr/sbin/init", "../lib/systemd/systemd"},
			})
		case "ktest-app":
			fixture = makeDebFixture(t, "gz",
				debFile{"boot/vmlinuz-6.12.0-testdeb", "vmlinuz-stub\n"},
				debFile{"usr/share/debtest-marker", "usr-0.1\n"})
		}
		sum := sha256.Sum256(fixture)
		poolPath := fmt.Sprintf("pool/main/%s/%s/%s_1.0_amd64.deb", name[:1], name, name)
		poolBytes["/debian/"+poolPath] = fixture
		fmt.Fprintf(&sb, "Package: %s\nVersion: 1.0\nFilename: %s\nSHA256: %s\n\n",
			name, poolPath, hex.EncodeToString(sum[:]))
	}

	shim := t.TempDir()
	for name, body := range map[string]string{
		"mount":    "#!/bin/sh\nexit 0\n",
		"modprobe": "#!/bin/sh\nexit 0\n",
		// Stands in for chroot(2)+/bin/sh: the script runs "inside" the
		// target. The real grub-install creates /boot/grub (the grub.cfg
		// write relies on it); locale-gen needs nothing on disk.
		"chroot": "#!/bin/sh\n" +
			"case \"$5\" in\n" +
			"  *grub-install*) mkdir -p \"$1/boot/grub\" ;;\n" +
			"  *update-initramfs*) printf 'initrd-stub\\n' > \"$1/boot/initrd.img-6.12.0-testdeb\" ;;\n" +
			"esac\n" +
			"exit 0\n",
		"blkid": "#!/bin/sh\ncase \"$*\" in\n" +
			"  *UUID*) echo test-uuid-0000-0000-000000000001 ;;\n" +
			"  *TYPE*) echo ext4 ;;\n" +
			"esac\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(shim, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", shim+":"+os.Getenv("PATH"))

	var distsN, poolN atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/debian/dists/", func(w http.ResponseWriter, r *http.Request) {
		distsN.Add(1)
		gz := gzip.NewWriter(w)
		gz.Write([]byte(sb.String()))
		gz.Close()
	})
	mux.HandleFunc("/debian/pool/", func(w http.ResponseWriter, r *http.Request) {
		poolN.Add(1)
		b, ok := poolBytes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	root = t.TempDir()
	cfgPath = writeCfg(t, t.TempDir(), "config.lua",
		strings.Replace(debConfigLua, "http://mirror.invalid", srv.URL+"/debian", 1))

	// apply #1: live resolve. inplace strips the partition/format/swap ops;
	// the rest of the stream runs through the shims against the temp root.
	if err := apply(applyOpts{config: cfgPath, root: root, inplace: true}); err != nil {
		t.Fatalf("apply #1: %v", err)
	}
	if got := distsN.Load(); got != 1 {
		t.Errorf("apply #1 index fetches = %d, want 1", got)
	}
	if got := poolN.Load(); got != int64(len(names)) {
		t.Errorf("apply #1 pool fetches = %d, want %d", got, len(names))
	}
	return root, cfgPath, &distsN, &poolN, poolBytes
}

// TestDebApplyConsumesLock: the PR-2 acceptance proof — a deb generation
// applies live, `lock record` stamps it, and a second apply consumes the
// lock: ZERO index fetches, packages re-fetched strictly from the lock's
// filename pins, and the staged generation matches the lock pin-for-pin.
//
// apply #2 runs against a COLD root carrying only the recorded lock — the
// lock's deployment shape. A warm store would skip every fetch (#34's
// re-fetch-just-the-missing), hiding the pin path entirely.
func TestDebApplyConsumesLock(t *testing.T) {
	root, cfgPath, dists, pool, _ := debApplySetup(t)

	if err := cmdLock([]string{"record", "-root", root, cfgPath}); err != nil {
		t.Fatalf("record: %v", err)
	}
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.Distro != "deb" || lf.SourceGeneration != 0 {
		t.Fatalf("lock stamp: distro=%q gen=%d, want deb/0", lf.Distro, lf.SourceGeneration)
	}
	for n, pin := range lf.Packages {
		if pin.Filename == "" || pin.Checksum == "" {
			t.Errorf("pin %s lacks filename/checksum: %#v", n, pin)
		}
	}

	// The cold root installs from the lock alone.
	root2 := t.TempDir()
	lockB, err := os.ReadFile(lockPathFor(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPathFor(root2)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPathFor(root2), lockB, 0o600); err != nil {
		t.Fatal(err)
	}

	distsBefore, poolBefore := dists.Load(), pool.Load()
	if err := apply(applyOpts{config: cfgPath, root: root2, inplace: true}); err != nil {
		t.Fatalf("apply #2 (lock consume): %v", err)
	}
	if got := dists.Load(); got != distsBefore {
		t.Errorf("consume fetched indexes: dists %d -> %d, want unchanged", distsBefore, got)
	}
	if got, want := pool.Load(), poolBefore+int64(len(lf.Packages)); got != want {
		t.Errorf("consume pool fetches = %d, want %d (packages re-fetched from the lock's pins)", got, want)
	}

	// The staged generation is the lock echoed: stamps + pin-for-pin.
	genB, err := os.ReadFile(filepath.Join(root2, "kod/actions", "generation-0.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gen struct {
		Kind     string            `json:"kind"`
		Distro   string            `json:"distro"`
		Kernel   string            `json:"kernel"`
		Packages map[string]pkgPin `json:"packages"`
	}
	if err := json.Unmarshal(genB, &gen); err != nil {
		t.Fatal(err)
	}
	if gen.Kind != "kodos-generation" || gen.Distro != "deb" {
		t.Errorf("staged generation: kind=%q distro=%q, want kodos-generation/deb", gen.Kind, gen.Distro)
	}
	if gen.Kernel != "linux-image-amd64-1.0" {
		t.Errorf("kernel stamp = %q, want linux-image-amd64-1.0", gen.Kernel)
	}
	if len(gen.Packages) != len(lf.Packages) {
		t.Fatalf("staged packages = %d, lock = %d", len(gen.Packages), len(lf.Packages))
	}
	for n, want := range lf.Packages {
		if got := gen.Packages[n]; got != want {
			t.Errorf("pin %s: staged %#v, lock %#v", n, got, want)
		}
	}
}

// TestDebApplyLockFailureModes: the fail-closed pins around consume —
// config drift dies in the gate BEFORE staging; a pin without a filename
// dies at fetch time AFTER the generation is staged.
func TestDebApplyLockFailureModes(t *testing.T) {
	root, cfgPath, _, _, _ := debApplySetup(t)
	if err := cmdLock([]string{"record", "-root", root, cfgPath}); err != nil {
		t.Fatalf("record: %v", err)
	}

	// (a) drift: the config drops a requested package — apply fails closed
	// with the lock-carries-it message, and kod/actions keeps ONLY apply
	// #1's staged files (the gate runs before staging).
	base, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	dropCfg := writeCfg(t, filepath.Dir(cfgPath), "drop.lua",
		strings.Replace(string(base),
			`packages = { { repo = "base", name = "ktest-app" } },`, "packages = {},", 1))
	err = apply(applyOpts{config: dropCfg, root: root, inplace: true})
	if err == nil || !strings.Contains(err.Error(), "config no longer requests ktest-app") ||
		!strings.Contains(err.Error(), "but the lock carries it") {
		t.Fatalf("drift apply: want fail-closed drift error, got %v", err)
	}
	ents, err := os.ReadDir(filepath.Join(root, "kod/actions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 2 {
		t.Errorf("staging ran after the drift gate: kod/actions holds %d files, want 2", len(ents))
	}

	// (b) a pin without a filename fails at fetch time — after staging (the
	// generation is written, then exec dies naming the pin). Cold root so
	// the store must fetch the blanked pin (apt sorts first in fetchMissing).
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	pin := lf.Packages["apt"]
	pin.Filename = ""
	lf.Packages["apt"] = pin
	root3 := t.TempDir()
	if err := writeLockFile(lockPathFor(root3), lf); err != nil {
		t.Fatal(err)
	}
	err = apply(applyOpts{config: cfgPath, root: root3, inplace: true})
	if err == nil || !strings.Contains(err.Error(), "no filename/checksum pin") {
		t.Fatalf("missing-pin apply: want fetch-time pin error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root3, "kod/actions", "generation-0.json")); err != nil {
		t.Errorf("missing-pin apply must stage the generation before exec fails: %v", err)
	}
}

// TestDebReplayFromSnapshot: the PR-3 acceptance proof — a recorded lock
// whose pins have been rotated out of the live mirror replays through the
// snapshot.debian.org rung: apply #2's live rung 404s on every pin, the
// snapshot rung (second httptest server, debSnapshotBase swapped) serves
// the bytes, checksums verify, and the cold root installs. Hermetic: never
// touches snapshot.debian.org.
func TestDebReplayFromSnapshot(t *testing.T) {
	root, cfgPath, dists, pool, poolBytes := debApplySetup(t)

	if err := cmdLock([]string{"record", "-root", root, cfgPath}); err != nil {
		t.Fatalf("record: %v", err)
	}
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.ArchiveDate == "" {
		t.Fatal("record stamped no archive_date — the snapshot rung would stay inert")
	}
	lockB, err := os.ReadFile(lockPathFor(root))
	if err != nil {
		t.Fatal(err)
	}
	coldRoot := func() string {
		r := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(lockPathFor(r)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockPathFor(r), lockB, 0o600); err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Simulate mirror rotation: the snapshot rung needs the bytes, so copy
	// them out first, then drop every pin from the live mux.
	snapBytes := make(map[string][]byte, len(poolBytes))
	for k, v := range poolBytes {
		snapBytes[strings.TrimPrefix(k, "/debian/")] = v
		delete(poolBytes, k)
	}
	var snapN atomic.Int64
	snapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snapN.Add(1)
		// r.URL.Path = /archive/debian/<ts>/<pool path>; the fake archive
		// serves any timestamp (the ts format itself is pinned by
		// TestDebSnapshotURL).
		_, poolPath, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/archive/debian/"), "/")
		b, ok := snapBytes[poolPath]
		if !found || !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(snapSrv.Close)
	oldBase := debSnapshotBase
	debSnapshotBase = snapSrv.URL + "/archive/debian"
	t.Cleanup(func() { debSnapshotBase = oldBase })

	// Cold root carrying only the recorded lock — the deployment shape.
	root2 := coldRoot()

	distsBefore, poolBefore := dists.Load(), pool.Load()
	if err := apply(applyOpts{config: cfgPath, root: root2, inplace: true}); err != nil {
		t.Fatalf("apply #2 (replay): %v", err)
	}
	if got := dists.Load(); got != distsBefore {
		t.Errorf("replay fetched indexes: dists %d -> %d, want unchanged", distsBefore, got)
	}
	// Every pin: one live 404 (rotated out), then the snapshot rung serves it.
	if got, want := pool.Load()-poolBefore, int64(len(lf.Packages)); got != want {
		t.Errorf("live pool probes = %d, want %d (404s, one per pin)", got, want)
	}
	if got, want := snapN.Load(), int64(len(lf.Packages)); got != want {
		t.Errorf("snapshot fetches = %d, want %d", got, want)
	}
	// The snapshot bytes actually landed in the store (ktest-app's usr file).
	if _, err := os.Stat(filepath.Join(root2, "kod/store/ktest-app/1.0/usr/share/debtest-marker")); err != nil {
		t.Errorf("replayed store content missing: %v", err)
	}

	// (b) snapshot serves wrong bytes: the pin's checksum must hard-fail —
	// never fall through, never stamp.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("wrong bytes"))
	}))
	t.Cleanup(badSrv.Close)
	debSnapshotBase = badSrv.URL
	if err := apply(applyOpts{config: cfgPath, root: coldRoot(), inplace: true}); err == nil ||
		!strings.Contains(err.Error(), "deb fetch") ||
		!strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("wrong-bytes snapshot: want checksum hard fail, got %v", err)
	}

	// (c) both rungs 404: fail closed naming every tried URL.
	nfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(nfSrv.Close)
	debSnapshotBase = nfSrv.URL
	if err := apply(applyOpts{config: cfgPath, root: coldRoot(), inplace: true}); err == nil ||
		!strings.Contains(err.Error(), "tried") {
		t.Fatalf("double-404: want fail-closed 'tried' error, got %v", err)
	}
}
