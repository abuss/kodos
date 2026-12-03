package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPlanFarm tests planFarm behavior: create links, refuse foreign, unlink stale managed, keep current managed, ignore stale foreign.
func TestPlanFarm(t *testing.T) {
	tests := []struct {
		name     string
		oldFiles []string
		newFiles []string
		state    map[string]linkState
		want     []farmAction
	}{
		{
			name:     "empty",
			oldFiles: []string{},
			newFiles: []string{},
			state:    map[string]linkState{},
			want:     []farmAction{},
		},
		{
			name:     "new files only: create links",
			oldFiles: []string{},
			newFiles: []string{"bin/foo", "lib/bar"},
			state: map[string]linkState{
				"bin/foo": linkAbsent,
				"lib/bar": linkAbsent,
			},
			want: []farmAction{
				{op: farmLink, rel: "bin/foo"},
				{op: farmLink, rel: "lib/bar"},
			},
		},
		{
			name:     "new file with foreign link: refuse",
			oldFiles: []string{},
			newFiles: []string{"bin/foo"},
			state: map[string]linkState{
				"bin/foo": linkForeign,
			},
			want: []farmAction{
				{op: farmRefuse, rel: "bin/foo"},
			},
		},
		{
			name:     "old file managed: unlink",
			oldFiles: []string{"bin/old"},
			newFiles: []string{},
			state: map[string]linkState{
				"bin/old": linkManaged,
			},
			want: []farmAction{
				{op: farmUnlink, rel: "bin/old"},
			},
		},
		{
			name:     "old file foreign: ignore",
			oldFiles: []string{"bin/old"},
			newFiles: []string{},
			state: map[string]linkState{
				"bin/old": linkForeign,
			},
			want: []farmAction{},
		},
		{
			name:     "old and new share managed rel: no action",
			oldFiles: []string{"bin/foo"},
			newFiles: []string{"bin/foo"},
			state: map[string]linkState{
				"bin/foo": linkManaged,
			},
			want: []farmAction{},
		},
		{
			name:     "mixed: create new, unlink old managed, refuse foreign, keep shared",
			oldFiles: []string{"bin/old", "bin/shared", "bin/stale_foreign"},
			newFiles: []string{"bin/new", "bin/shared", "bin/refuse_foreign"},
			state: map[string]linkState{
				"bin/old":            linkManaged,
				"bin/shared":         linkManaged,
				"bin/stale_foreign":  linkForeign,
				"bin/new":            linkAbsent,
				"bin/refuse_foreign": linkForeign,
			},
			want: []farmAction{
				{op: farmLink, rel: "bin/new"},
				{op: farmUnlink, rel: "bin/old"},
				{op: farmRefuse, rel: "bin/refuse_foreign"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := planFarm(tt.oldFiles, tt.newFiles, tt.state)
			if !eqFarmActions(got, tt.want) {
				t.Errorf("planFarm(%v, %v, state) = %v, want %v",
					tt.oldFiles, tt.newFiles, got, tt.want)
			}
		})
	}
}

// eqFarmActions compares two []farmAction for equality (order matters, as planFarm sorts by rel).
func eqFarmActions(a, b []farmAction) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].op != b[i].op || a[i].rel != b[i].rel {
			return false
		}
	}
	return true
}

// TestCurrentGenerationRelative tests currentGeneration with a relative symlink
// target (the user-level case: genDir/current -> N).
func TestCurrentGenerationRelative(t *testing.T) {
	root := t.TempDir()
	genDir := filepath.Join(root, "generation")
	if err := os.MkdirAll(genDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create generation directory
	gen5 := filepath.Join(genDir, "5")
	if err := os.MkdirAll(gen5, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create symlink: genDir/current -> 5 (relative)
	linkPath := filepath.Join(genDir, "current")
	if err := os.Symlink("5", linkPath); err != nil {
		t.Fatal(err)
	}

	// Should resolve the relative target against genDir
	n, why := currentGeneration(root, genDir)
	if n != 5 || why != "" {
		t.Errorf("relative link: got n=%d why=%q, want n=5 why=''", n, why)
	}
}

// TestCurrentGenerationLegacyAbsolute tests currentGeneration with an absolute
// symlink target (the legacy system case: genDir/current -> /kod/generation/N).
func TestCurrentGenerationLegacyAbsolute(t *testing.T) {
	root := t.TempDir()
	genDir := filepath.Join(root, "kod", "generation")
	if err := os.MkdirAll(genDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create generation directory
	gen3 := filepath.Join(genDir, "3")
	if err := os.MkdirAll(gen3, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create symlink: genDir/current -> /kod/generation/3 (absolute)
	linkPath := filepath.Join(genDir, "current")
	if err := os.Symlink("/kod/generation/3", linkPath); err != nil {
		t.Fatal(err)
	}

	// Should resolve the absolute target against chroot
	n, why := currentGeneration(root, genDir)
	if n != 3 || why != "" {
		t.Errorf("absolute link: got n=%d why=%q, want n=3 why=''", n, why)
	}
}

// TestCurrentGenerationNoAlias tests currentGeneration when the alias is absent.
func TestCurrentGenerationNoAlias(t *testing.T) {
	root := t.TempDir()
	genDir := filepath.Join(root, "generation")
	if err := os.MkdirAll(genDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// No symlink created
	n, why := currentGeneration(root, genDir)
	if n >= 0 || why != "" {
		t.Errorf("no alias: got n=%d why=%q, want n<0 why=''", n, why)
	}
}

// TestCurrentGenerationBrokenTargetNotParseable tests currentGeneration
// when the symlink target is not a valid generation number.
func TestCurrentGenerationBrokenTargetNotParseable(t *testing.T) {
	root := t.TempDir()
	genDir := filepath.Join(root, "generation")
	if err := os.MkdirAll(genDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create symlink: genDir/current -> notagen (relative)
	linkPath := filepath.Join(genDir, "current")
	if err := os.Symlink("notagen", linkPath); err != nil {
		t.Fatal(err)
	}

	n, why := currentGeneration(root, genDir)
	if n >= 0 {
		t.Errorf("broken target (not parseable): n should be negative, got %d", n)
	}
	if why == "" {
		t.Error("broken target (not parseable): why should not be empty")
	}
}

// TestCurrentGenerationBrokenTargetNotExist tests currentGeneration
// when the symlink target directory does not exist.
func TestCurrentGenerationBrokenTargetNotExist(t *testing.T) {
	root := t.TempDir()
	genDir := filepath.Join(root, "generation")
	if err := os.MkdirAll(genDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create symlink to non-existent directory
	linkPath := filepath.Join(genDir, "current")
	if err := os.Symlink("5", linkPath); err != nil {
		t.Fatal(err)
	}

	n, why := currentGeneration(root, genDir)
	if n >= 0 {
		t.Errorf("broken target (not exist): n should be negative, got %d", n)
	}
	if why == "" {
		t.Error("broken target (not exist): why should not be empty")
	}
}

// TestUserIndexesExtraLocalRepo: userIndexes turns one declared local
// (src) extra repo into its index path. The system-first, extras-appended
// ordering is pinned end-to-end by
// TestUserApplySystemLocalRepoWinsConflict.
func TestUserIndexesExtraLocalRepo(t *testing.T) {
	user := t.TempDir()
	if err := os.MkdirAll(filepath.Join(user, "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}
	idx := "P:dummy\nV:2.0-r0\nC:sha256:x\n\n"
	if err := os.WriteFile(filepath.Join(user, "x86_64", "APKINDEX.tar.gz"), apkIndexTarGz(t, idx), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := userIndexes([]userRepo{{name: "user", repoType: "apk", src: user}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != filepath.Join(user, "x86_64", "APKINDEX.tar.gz") {
		t.Fatalf("userIndexes = %v", got)
	}
}

// TestUserApplySystemLocalRepoWinsConflict drives userApply end-to-end,
// offline (Review Focus): the SYSTEM config declares vm/repo as a local
// repo (config `repositories` key), the user config adds an extra repo
// carrying a conflicting dummy, and the printed pin must be the SYSTEM
// version. Inverting the indexes = append(indexes, extra...) wiring in
// userApply fails this test.
func TestUserApplySystemLocalRepoWinsConflict(t *testing.T) {
	sysRepo, err := filepath.Abs(filepath.Join("..", "vm", "repo"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sysRepo); err != nil {
		t.Skipf("offline fixture unavailable: %v", err)
	}
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODOS_APK", apkTools)
	t.Setenv("HOME", t.TempDir())

	// The user repo carries the conflicting dummy (must LOSE to the system
	// fixture: system indexes come first, first index wins) plus the
	// alpine-backend base/kernel/bootloader/locale packages the offline
	// vm/repo fixture does not carry.
	backendPkgs := []string{"alpine-base", "dbus", "e2fsprogs", "efibootmgr",
		"grub", "grub-efi", "linux-firmware", "linux-lts", "mkinitfs",
		"musl-locales", "musl-locales-lang", "openrc", "tzdata"}
	stage := t.TempDir()
	apks := []string{writeApkFixture(t, stage, "dummy", "9.9-r9")}
	for _, p := range backendPkgs {
		apks = append(apks, writeApkFixture(t, stage, p, "1.0-r0"))
	}
	user := t.TempDir()
	if err := os.MkdirAll(filepath.Join(user, "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}
	runApkIndex(t, apkTools, filepath.Join(user, "x86_64", "APKINDEX.tar.gz"), apks)

	// The system mirror serves ONLY the backend packages: the conflicting
	// dummy reaches the lock through the system local repo or the user
	// repo, never the mirror.
	mirrorIdx := filepath.Join(t.TempDir(), "mirror-index.tar.gz")
	runApkIndex(t, apkTools, mirrorIdx, apks[1:])
	mirrorBlob, err := os.ReadFile(mirrorIdx)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			w.Write(mirrorBlob)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, repositories = { syslocal = { url = "file://%s" } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {} }`, srv.URL+"/v3.24", sysRepo)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	usrCfg := filepath.Join(t.TempDir(), "config.lua")
	usrLua := fmt.Sprintf(`return { packages = { { repo = "base", name = "dummy" } }, repos = { extra = { type = "apk", mirror = "unused", src = %q } } }`, user)
	if err := os.WriteFile(usrCfg, []byte(usrLua), 0o600); err != nil {
		t.Fatal(err)
	}

	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = userApply([]string{"-config", usrCfg})
	w.Close()
	os.Stdout = oldOut
	if err != nil {
		t.Fatalf("userApply: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "pin dummy 1.0-r0") {
		t.Fatalf("system local repo did not win the dummy conflict; printed:\n%s", out)
	}
}

func TestUserApplyNoConfigNoSeed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	system := filepath.Join(t.TempDir(), "config.lua")
	valid := `return { repos = { base = { type = "apk", mirror = "file://unused", branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {} }`
	if err := os.WriteFile(system, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = system
	t.Cleanup(func() { userSystemConfigPath = old })
	err := userApply(nil)
	if err == nil || !strings.Contains(err.Error(), "USER ERROR: no user config (") || !strings.Contains(err.Error(), ".environment seed") {
		t.Fatalf("error = %v", err)
	}
}

func TestUserKodosDirHomeUnset(t *testing.T) {
	t.Setenv("HOME", "")
	_, err := userKodosDir()
	if err == nil || err.Error() != "user: HOME is not set" {
		t.Fatalf("userKodosDir error = %v", err)
	}
}

// runApkIndex builds a repo index over fixture .apk files with the
// vendored static apk-tools, the same way build/mkrepo.sh does.
func runApkIndex(t *testing.T, apkTools, out string, apks []string) {
	t.Helper()
	args := append([]string{"index", "--allow-untrusted", "--no-warnings", "-o", out}, apks...)
	if b, err := exec.Command(apkTools, args...).CombinedOutput(); err != nil {
		t.Fatalf("apk index: %v: %s", err, b)
	}
}

// writeApkFixture writes an unsigned fixture .apk (tar.gz with .PKGINFO),
// the same staging build/mkrepo.sh uses, and returns its path.
func writeApkFixture(t *testing.T, dir, name, version string) string {
	t.Helper()
	path := filepath.Join(dir, name+"-"+version+".apk")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	pkginfo := "pkgname = " + name + "\npkgver = " + version +
		"\narch = x86_64\nsize = 4096\npkgdesc = kodos test fixture package" +
		"\nurl = https://example.com\nbuilddate = 1700000000\npackager = kodos\n"
	if err := tw.WriteHeader(&tar.Header{Name: ".PKGINFO", Mode: 0o644, Size: int64(len(pkginfo))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(pkginfo)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
