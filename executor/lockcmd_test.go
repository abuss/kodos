package main

// lockcmd_test.go — the #103 lockfile type: round-trip, fail-closed gates,
// atomic write. Plain testing style, mirroring ir_test.go.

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
	"reflect"
	"strings"
	"testing"
	"time"
)

func seedLock(t *testing.T) *lockFile {
	t.Helper()
	return &lockFile{
		SchemaVersion:    1,
		Kind:             "kodos-lock",
		Distro:           "arch",
		SourceGeneration: 12,
		RecordedAt:       "2026-12-15T00:00:00Z",
		ArchiveDate:      "2026-12-15",
		Requested:        []string{"bash", "linux"},
		Packages: map[string]pkgPin{
			"bash":  {Version: "5.3-p3", Checksum: "aaa", Repo: "core", Arch: "x86_64"},
			"glibc": {Version: "2.43-r0", Checksum: "bbb"},
		},
	}
}

func TestLockRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	in := seedLock(t)
	if err := writeLockFile(path, in); err != nil {
		t.Fatalf("writeLockFile: %v", err)
	}
	got, err := loadLockFile(path)
	if err != nil {
		t.Fatalf("loadLockFile: %v", err)
	}
	if !reflect.DeepEqual(in, got) {
		t.Errorf("round-trip mismatch:\n in %#v\n got %#v", in, got)
	}
}

func TestLockRejectsWrongKind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	b, _ := json.Marshal(map[string]any{"schema_version": 1, "kind": "kodos-generation"})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := loadLockFile(path)
	if err == nil || !strings.Contains(err.Error(), "kodos-lock") {
		t.Fatalf("want error naming kodos-lock, got %v", err)
	}
}

func TestLockRejectsBadSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	b, _ := json.Marshal(map[string]any{"schema_version": 2, "kind": "kodos-lock"})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := loadLockFile(path)
	if err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("want error naming schema_version, got %v", err)
	}
}

func TestLockMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLockFile(path); err == nil {
		t.Fatal("want error on malformed JSON")
	}
}

func TestTryLoadLockMissingIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	lf, err := tryLoadLock(dir)
	if lf != nil || err != nil {
		t.Fatalf("want (nil, nil) for missing lock, got (%v, %v)", lf, err)
	}
}

func TestWriteLockFileModeAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	if err := writeLockFile(path, seedLock(t)); err != nil {
		t.Fatalf("writeLockFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", fi.Mode().Perm())
	}
	if _, err := loadLockFile(path); err != nil {
		t.Errorf("re-load: %v", err)
	}
}

// ---- Task 3: cmdLock (record/update/unlock) ----

func TestLockDiff(t *testing.T) {
	old := &lockFile{Packages: map[string]pkgPin{
		"a": {Version: "1", Checksum: "x"},
		"b": {Version: "1", Checksum: "x"},
		"c": {Version: "1", Checksum: "x"}, // changed below
		"d": {Version: "1", Checksum: "x"}, // only in old
	}}
	nw := &lockFile{Packages: map[string]pkgPin{
		"a": {Version: "1", Checksum: "x"},
		"b": {Version: "1", Checksum: "x"},
		"c": {Version: "2", Checksum: "x"},
		"e": {Version: "1", Checksum: "x"}, // only in new
	}}
	added, removed, changed := lockDiff(old, nw)
	if !reflect.DeepEqual(added, []string{"e"}) {
		t.Errorf("added = %v, want [e]", added)
	}
	if !reflect.DeepEqual(removed, []string{"d"}) {
		t.Errorf("removed = %v, want [d]", removed)
	}
	if !reflect.DeepEqual(changed, []string{"c"}) {
		t.Errorf("changed = %v, want [c]", changed)
	}
	// empty old => all added
	added, removed, _ = lockDiff(&lockFile{}, old)
	if len(added) != 4 || len(removed) != 0 {
		t.Errorf("empty old: added=%v removed=%v, want all 4 added, none removed", added, removed)
	}
}

func TestFormatLockDiffTruncation(t *testing.T) {
	var added []string
	for i := 0; i < 25; i++ {
		added = append(added, "pkg"+string(rune('a'+i%26))+strings.Repeat("x", i))
	}
	out := formatLockDiff(added, nil, nil, 988)
	if !strings.Contains(out, "lock: +25 added, -0 removed, ~0 changed (988 pins)") {
		t.Errorf("count line missing:\n%s", out)
	}
	if !strings.Contains(out, "... and 5 more") {
		t.Errorf("truncation note missing:\n%s", out)
	}
}

func TestLockUnlockE2E(t *testing.T) {
	root := t.TempDir()
	if err := writeLockFile(lockPathFor(root), seedLock(t)); err != nil {
		t.Fatal(err)
	}
	if err := cmdLock([]string{"unlock", "-root", root}); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if _, err := os.Stat(lockPathFor(root)); !os.IsNotExist(err) {
		t.Fatalf("lock still present after unlock: %v", err)
	}
	if err := cmdLock([]string{"unlock", "-root", root}); err != nil {
		t.Fatalf("second unlock must not error: %v", err)
	}
}

// minimal valid arch config (empty {} tables classify as arrays in
// validate.lua, so every dict slot needs a real entry; users is optional)
const archConfigLua = `return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux",
                       branches = { "core", "extra" } } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
             kernel = { modules = { "virtio_pci" } } },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
                         filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    packages = { { repo = "base", name = "htop" } },
}
`

const alpineConfigLua = `return {
    repos = { base = { type = "apk", mirror = "file://unused", branches = { "main" } } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 10 },
             kernel = { modules = { "virtio_pci" } } },
    storage = { devices = { disk0 = { device = "/dev/vda", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
                         filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    packages = {},
}
`

// debConfigLua: minimal deb config (the test-deb.lua fixture shape).
// components are declared so index-only tests fetch exactly one component
// path; the mirror is never dialed by record.
const debConfigLua = `return {
    repos = { base = { type = "deb", mirror = "http://mirror.invalid", suite = "trixie",
                       components = { "main" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debtest", locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod" },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "ktest-app" } },
}
`

func writeCfg(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLockRecordE2E(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua", archConfigLua)

	// fabricate the current generation the lock records FROM
	genDir := filepath.Join(root, "kod", "generation")
	if err := os.MkdirAll(filepath.Join(genDir, "3"), 0o755); err != nil {
		t.Fatal(err)
	}
	genJSON := `{"schema_version":1,"generation":3,"distro":"arch","timestamp":"2026-11-20T10:00:00Z",` +
		`"packages":{"base":{"version":"2.4.10-1","checksum":"aaa"},` +
		`"linux-firmware":{"version":"20261115-1","checksum":"bbb","repo":"extra","arch":"any"}}}`
	if err := os.WriteFile(filepath.Join(genDir, "3", "generation.json"), []byte(genJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("3", filepath.Join(genDir, "current")); err != nil {
		t.Fatal(err)
	}

	if err := cmdLock([]string{"record", "-root", root, cfg}); err != nil {
		t.Fatalf("record: %v", err)
	}
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.SourceGeneration != 3 || lf.Distro != "arch" {
		t.Errorf("stamp: gen=%d distro=%q", lf.SourceGeneration, lf.Distro)
	}
	want := map[string]pkgPin{
		"base":           {Version: "2.4.10-1", Checksum: "aaa"},
		"linux-firmware": {Version: "20261115-1", Checksum: "bbb", Repo: "extra", Arch: "any"},
	}
	if !reflect.DeepEqual(lf.Packages, want) {
		t.Errorf("packages = %#v, want %#v", lf.Packages, want)
	}
	seen := map[string]bool{}
	for _, n := range lf.Requested {
		seen[n] = true
	}
	if !seen["htop"] || !seen["base"] {
		t.Errorf("requested missing config/backend names: %v", lf.Requested)
	}
	if lf.RecordedAt == "" {
		t.Error("recorded_at empty")
	}
	if lf.ArchiveDate != "2026-11-20" {
		t.Errorf("archive_date = %q, want 2026-11-20 (the generation timestamp's date)", lf.ArchiveDate)
	}
}

func TestLockRecordNoTimestampFallsBack(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua", archConfigLua)

	// generation JSON WITHOUT a timestamp: the lock's archive_date stays
	// empty and replayDate falls back to recorded_at's date part.
	genDir := filepath.Join(root, "kod", "generation")
	if err := os.MkdirAll(filepath.Join(genDir, "3"), 0o755); err != nil {
		t.Fatal(err)
	}
	genJSON := `{"schema_version":1,"generation":3,"distro":"arch",` +
		`"packages":{"base":{"version":"2.4.10-1","checksum":"aaa"}}}`
	if err := os.WriteFile(filepath.Join(genDir, "3", "generation.json"), []byte(genJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("3", filepath.Join(genDir, "current")); err != nil {
		t.Fatal(err)
	}

	if err := cmdLock([]string{"record", "-root", root, cfg}); err != nil {
		t.Fatalf("record: %v", err)
	}
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.ArchiveDate != "" {
		t.Errorf("archive_date = %q, want empty (generation has no timestamp)", lf.ArchiveDate)
	}
	if want := lf.RecordedAt[:10]; lf.replayDate() != want {
		t.Errorf("replayDate = %q, want recorded_at's date %q", lf.replayDate(), want)
	}
}

func TestLockRecordRejectsNonArch(t *testing.T) {
	dir := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua", alpineConfigLua)
	err := cmdLock([]string{"record", "-root", t.TempDir(), cfg})
	if err == nil || !strings.Contains(err.Error(), "supports arch and deb only") {
		t.Fatalf("want arch-only gate error, got %v", err)
	}
}

// TestDebInstallSetCoversBootEssentials guards the packages that make a
// Debian generation runnable: usrmerge links, /bin/sh, and /sbin/init.
func TestDebInstallSetCoversBootEssentials(t *testing.T) {
	dir := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua", debConfigLua)
	out, err := runLuaScript("lockfile.lua", []string{"--install-set", "--", cfg}, dir)
	if err != nil {
		t.Fatalf("install-set: %v\n%s", err, out)
	}
	var got struct {
		Requested []string `json:"requested"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode install-set: %v\n%s", err, out)
	}
	seen := map[string]bool{}
	for _, name := range got.Requested {
		seen[name] = true
	}
	for _, name := range []string{"base-files", "dash", "systemd-sysv"} {
		if !seen[name] {
			t.Errorf("deb install set missing %s: %v", name, got.Requested)
		}
	}
}

// TestLockRecordDeb: #12 PR 2 — record works for deb with no extra Go code:
// it copies the stamped generation (pins carry filename) plus the requested
// names from the lua install-set gate, which deb now passes.
func TestLockRecordDeb(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua", debConfigLua)

	// fabricate the current generation the lock records FROM
	genDir := filepath.Join(root, "kod", "generation")
	if err := os.MkdirAll(filepath.Join(genDir, "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	genJSON := `{"schema_version":1,"generation":1,"distro":"deb","timestamp":"2026-12-17T10:00:00Z",` +
		`"packages":{"bash":{"version":"5.2.15-2+b7","checksum":"abc",` +
		`"filename":"pool/main/b/bash/bash_5.2.15-2+b7_amd64.deb"}}}`
	if err := os.WriteFile(filepath.Join(genDir, "1", "generation.json"), []byte(genJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("1", filepath.Join(genDir, "current")); err != nil {
		t.Fatal(err)
	}

	if err := cmdLock([]string{"record", "-root", root, cfg}); err != nil {
		t.Fatalf("record: %v", err)
	}
	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.Distro != "deb" || lf.SourceGeneration != 1 {
		t.Errorf("stamp: distro=%q gen=%d, want deb/1", lf.Distro, lf.SourceGeneration)
	}
	if lf.ArchiveDate != "2026-12-17" {
		t.Errorf("archive_date = %q, want 2026-12-17 (the generation timestamp's date)", lf.ArchiveDate)
	}
	bash := lf.Packages["bash"]
	if bash.Version != "5.2.15-2+b7" || bash.Checksum != "abc" ||
		bash.Filename != "pool/main/b/bash/bash_5.2.15-2+b7_amd64.deb" {
		t.Errorf("bash pin = %#v, want version/checksum/filename preserved", bash)
	}
	seen := map[string]bool{}
	for _, n := range lf.Requested {
		seen[n] = true
	}
	if !seen["apt"] || !seen["ktest-app"] {
		t.Errorf("requested missing deb backend/config names: %v", lf.Requested)
	}
}

// TestLockUpdateDeb: #12 PR 2 — lock update accepts deb: it fetches the
// synthetic index over httptest, the lua closure resolves the full install
// set, and the lock carries filename pins. The diff path runs against the
// seeded old lock.
func TestLockUpdateDeb(t *testing.T) {
	// every install-set name must resolve (the closure is fatal on a miss):
	// base + kernel + bootloader + locale sets + the config's own package
	var sb strings.Builder
	for _, name := range []string{"apt", "base-files", "dash", "systemd", "systemd-sysv", "tzdata",
		"linux-image-amd64", "firmware-linux", "grub-efi-amd64", "efibootmgr",
		"locales", "ktest-app"} {
		sum := sha256.Sum256([]byte(name))
		fmt.Fprintf(&sb, "Package: %s\nVersion: 1.0\nFilename: pool/main/%s/%s/%s_1.0_amd64.deb\nSHA256: %s\n\n",
			name, name[:1], name, name, hex.EncodeToString(sum[:]))
	}
	pkgs := sb.String()

	mux := http.NewServeMux()
	mux.HandleFunc("/debian/dists/trixie/main/binary-amd64/Packages.gz", func(w http.ResponseWriter, r *http.Request) {
		gz := gzip.NewWriter(w)
		gz.Write([]byte(pkgs))
		gz.Close()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	root := t.TempDir()
	cfg := writeCfg(t, dir, "config.lua",
		strings.Replace(debConfigLua, "http://mirror.invalid", srv.URL+"/debian", 1))

	// seed an old lock so the diff path runs
	if err := writeLockFile(lockPathFor(root), &lockFile{
		SchemaVersion: 1, Kind: "kodos-lock", Distro: "deb",
		RecordedAt: "2026-12-01T00:00:00Z",
		Requested:  []string{"bash"},
		Packages:   map[string]pkgPin{"bash": {Version: "5.10", Checksum: "old"}},
	}); err != nil {
		t.Fatal(err)
	}

	old := os.Stdout
	rp, wp, perr := os.Pipe()
	if perr != nil {
		t.Fatal(perr)
	}
	os.Stdout = wp
	updErr := cmdLock([]string{"update", "-root", root, cfg})
	wp.Close()
	os.Stdout = old
	out, _ := io.ReadAll(rp)
	if updErr != nil {
		t.Fatalf("update: %v\n--- stdout ---\n%s", updErr, out)
	}
	if !strings.Contains(string(out), "lock: +") {
		t.Errorf("diff against the seeded lock missing from output:\n%s", out)
	}

	lf, err := tryLoadLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if lf.Distro != "deb" {
		t.Errorf("distro = %q, want deb", lf.Distro)
	}
	if want := time.Now().UTC().Format("2006-01-02"); lf.ArchiveDate != want {
		t.Errorf("archive_date = %q, want today %q", lf.ArchiveDate, want)
	}
	if lf.SourceGeneration != 0 {
		t.Errorf("source_generation = %d, want 0 (an update's closure is not stamped)", lf.SourceGeneration)
	}
	seen := map[string]bool{}
	for _, n := range lf.Requested {
		seen[n] = true
	}
	if !seen["apt"] {
		t.Errorf("requested missing apt: %v", lf.Requested)
	}
	if len(lf.Packages) != 12 {
		t.Errorf("packages = %d, want 12 (closure over the install set)", len(lf.Packages))
	}
	for n, pin := range lf.Packages {
		if pin.Filename == "" || pin.Checksum == "" {
			t.Errorf("pin %s lacks filename/checksum: %#v", n, pin)
		}
	}
}

func TestLockRejectsBadArchiveDate(t *testing.T) {
	for _, bad := range []string{"2026-13-01", "2026-02-30", "yesterday", "20260101", "2026-1-5"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "lock.json")
		b, _ := json.Marshal(map[string]any{"schema_version": 1, "kind": "kodos-lock", "archive_date": bad})
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadLockFile(path); err == nil || !strings.Contains(err.Error(), "archive_date") {
			t.Errorf("archive_date %q: want error naming archive_date, got %v", bad, err)
		}
	}
}

func TestReplayDateFallback(t *testing.T) {
	cases := []struct{ archive, recorded, want string }{
		{"2026-12-15", "2026-12-16T00:00:00Z", "2026-12-15"},
		{"", "2026-12-15T00:00:00Z", "2026-12-15"}, // pre-PR2 lock
		{"", "garbage", ""},                        // rungs stay inert, never fabricate
		{"", "", ""},
	}
	for _, c := range cases {
		lf := &lockFile{ArchiveDate: c.archive, RecordedAt: c.recorded}
		if got := lf.replayDate(); got != c.want {
			t.Errorf("replayDate(archive=%q recorded=%q) = %q, want %q", c.archive, c.recorded, got, c.want)
		}
	}
}

func TestReplayDateForRoot(t *testing.T) {
	dir := t.TempDir()
	got, err := replayDateForRoot(dir) // no lock: inert, not an error
	if err != nil || got != "" {
		t.Fatalf("no lock: (%q, %v), want (\"\", nil)", got, err)
	}
	if err := writeLockFile(lockPathFor(dir), seedLock(t)); err != nil {
		t.Fatal(err)
	}
	if got, err := replayDateForRoot(dir); err != nil || got != "2026-12-15" {
		t.Fatalf("seeded lock: (%q, %v), want (\"2026-12-15\", nil)", got, err)
	}
	// malformed lock fails closed (same policy as apply/status)
	if err := os.WriteFile(lockPathFor(dir), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := replayDateForRoot(dir); err == nil {
		t.Fatal("malformed lock must error, not stay inert")
	}
}

// TestCmdExecLockGate: the cmdExec funnel (apply AND rollback go through
// it) reads the lock under the target root — a malformed lock fails closed
// before any action runs, same policy as apply/status. An empty action
// stream keeps this hermetic (no apk, no network).
func TestCmdExecLockGate(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	actionsPath := filepath.Join(dir, "actions.json")
	metaPath := filepath.Join(dir, "generation.json")
	if err := os.WriteFile(actionsPath,
		[]byte(`{"schema_version":1,"distro":"arch","actions":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath,
		[]byte(`{"schema_version":1,"generation":1,"distro":"arch"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-actions", actionsPath, "-metadata", metaPath, "-root", root}

	if err := cmdExec(args); err != nil { // no lock: inert, exec runs clean
		t.Fatalf("unlocked exec: %v", err)
	}
	if err := writeLockFile(lockPathFor(root), seedLock(t)); err != nil { // valid lock: clean
		t.Fatal(err)
	}
	if err := cmdExec(args); err != nil {
		t.Fatalf("seeded-lock exec: %v", err)
	}
	if err := os.WriteFile(lockPathFor(root), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdExec(args); err == nil || !strings.Contains(err.Error(), "lock.json") { // malformed: fail closed
		t.Fatalf("malformed lock must fail exec closed naming the lock, got %v", err)
	}
}
