package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// config user files may carry src = <file>: userconf.lua ships the bytes
// base64-encoded (JSON transport is text-only); user apply must decode.
func TestUserFileContent(t *testing.T) {
	b, err := userFileContent(userFile{Path: ".face", Content: "AQL/", Encoding: "base64"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "\x01\x02\xff" {
		t.Fatalf("content = %q, want bytes 01 02 ff", b)
	}
	if b, err := userFileContent(userFile{Path: ".x", Content: "plain"}); err != nil || string(b) != "plain" {
		t.Fatalf("plain content = %q, err %v", b, err)
	}
	if _, err := userFileContent(userFile{Path: ".x", Content: "!!!", Encoding: "base64"}); err == nil {
		t.Fatal("invalid base64 must be a hard error")
	}
}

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

// TestUserApplyUserLocalRepoFetch drives userApply end-to-end, offline:
// the SYSTEM config has NO local repos and its mirror serves only index
// files (every .apk URL 404s). dummy exists only in the USER's src extra
// repo. Before the fix, x.localRepos came only from the system config, so
// the fetch walked the mirror and failed; the pin line must prove the user
// src repo participates in the FETCH path, not just the lock.
func TestUserApplyUserLocalRepoFetch(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline fixture unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)
	t.Setenv("HOME", t.TempDir())

	backendPkgs := []string{"alpine-base", "dbus", "e2fsprogs", "efibootmgr",
		"grub", "grub-efi", "linux-firmware", "linux-lts", "mkinitfs",
		"musl-locales", "musl-locales-lang", "openrc", "tzdata"}
	user := t.TempDir()
	userArch := filepath.Join(user, "x86_64")
	if err := os.MkdirAll(userArch, 0o755); err != nil {
		t.Fatal(err)
	}
	// a real src repo: .apk files next to the index, that is what the
	// fetch path opens
	apks := []string{writeApkFixture(t, userArch, "dummy", "1.0-r0")}
	for _, p := range backendPkgs {
		apks = append(apks, writeApkFixture(t, userArch, p, "1.0-r0"))
	}
	runApkIndex(t, apkTools, filepath.Join(userArch, "APKINDEX.tar.gz"), apks)

	// The system mirror serves ONLY the APKINDEX (no dummy in it, no
	// .apk files at all): every package must be fetched through the
	// user's src repo.
	mirrorIdx := filepath.Join(t.TempDir(), "mirror-index.tar.gz")
	runApkIndex(t, apkTools, mirrorIdx, apks[1:])
	mirrorBlob, err := os.ReadFile(mirrorIdx)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "APKINDEX") {
			w.Write(mirrorBlob)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {} }`, srv.URL+"/v3.24")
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
		t.Fatalf("user-only package did not pin; printed:\n%s", out)
	}
}

// TestUserApplyRejectsBaseRepoName: generate.lua hardcodes the machine's
// remote repo as repos.base, so a user config redefining it would silently
// shadow the system repo. The append-only guard's name list must include
// "base", not just the system local repo names.
func TestUserApplyRejectsBaseRepoName(t *testing.T) {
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

	usrCfg := filepath.Join(t.TempDir(), "config.lua")
	usrLua := `return { packages = {}, repos = { base = { type = "apk", mirror = "file://unused", branches = { "main" } } } }`
	if err := os.WriteFile(usrCfg, []byte(usrLua), 0o600); err != nil {
		t.Fatal(err)
	}
	err := userApply([]string{"-config", usrCfg})
	if err == nil || !strings.Contains(err.Error(), "repos are append-only: cannot redefine base") {
		t.Fatalf("error = %v, want cannot-redefine-base", err)
	}
}

// TestUserApplyRelativeConfig pins that -config is made absolute before
// userconf.lua runs: runLuaScript chdirs to the embedded lua dir, so a
// relative path that os.Stat accepted against cwd would silently miss the
// dofile and fall through to a seed-only apply.
func TestUserApplyRelativeConfig(t *testing.T) {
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

	dir := t.TempDir()
	// deliberately broken lua: applying it must fail loudly, proving the
	// file was actually loaded through the relative -config path
	if err := os.WriteFile(filepath.Join(dir, "config.lua"), []byte("return {{{ not lua"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	err := userApply([]string{"-config", "config.lua"})
	if err == nil || strings.Contains(err.Error(), "no user config") {
		t.Fatalf("relative -config silently skipped the user config: err = %v", err)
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

func TestUserApplyHomeUnset(t *testing.T) {
	t.Setenv("HOME", "")
	err := userApply(nil)
	if err == nil || err.Error() != "user: HOME is not set" {
		t.Fatalf("userApply error = %v", err)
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
func writeApkFixture(t *testing.T, dir, name, version string, contentPaths ...string) string {
	t.Helper()
	return writeApkFixtureDepends(t, dir, name, version, "", contentPaths...)
}

// writeApkFixtureDepends adds a .PKGINFO depend line so lockfile.lua's
// closure lock pulls the dependency in (pins C1's full-closure fix).
func writeApkFixtureDepends(t *testing.T, dir, name, version, depends string, contentPaths ...string) string {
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
	if depends != "" {
		pkginfo += "depend = " + depends + "\n"
	}
	if err := tw.WriteHeader(&tar.Header{Name: ".PKGINFO", Mode: 0o644, Size: int64(len(pkginfo))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(pkginfo)); err != nil {
		t.Fatal(err)
	}
	for _, p := range contentPaths {
		body := "hi from kodos\n"
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// ====================================================================
// Task 5: stamp + activate (generation, farm, environment, prune)
// ====================================================================

func TestActivateFarm(t *testing.T) {
	home := t.TempDir()
	genHome := filepath.Join(home, ".kodos", "generation", "1", "home")
	for _, f := range []struct{ rel, body string }{
		{".gitconfig", "desired\n"},
		{".config/git/config", "desired2\n"},
		{".profile", "p1\n"},
		{".bashrc", "desired3\n"},
		{".zprofile", "z\n"},
	} {
		p := filepath.Join(genHome, f.rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// foreign regular file at a managed rel: must survive, content offered as .kodosnew
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("foreign\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// foreign symlink: also refused, never replaced
	if err := os.Symlink("/etc/passwd", filepath.Join(home, ".bashrc")); err != nil {
		t.Fatal(err)
	}
	// pre-existing managed symlink (points under generation/): left alone
	if err := os.Symlink(filepath.Join(genHome, ".profile"), filepath.Join(home, ".profile")); err != nil {
		t.Fatal(err)
	}
	// stale managed link for a rel that dropped out of the config
	if err := os.Symlink(filepath.Join(genHome, ".gone"), filepath.Join(home, ".gone")); err != nil {
		t.Fatal(err)
	}
	// stale entry that went foreign in the meantime: must NOT be removed
	if err := os.WriteFile(filepath.Join(home, ".keepme"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	newRels := []string{".gitconfig", ".profile", ".config/git/config", ".bashrc", ".zprofile"}
	refused, err := activateFarm(home, genHome, []string{".gone", ".keepme"}, newRels)
	if err != nil {
		t.Fatal(err)
	}
	// planFarm sorts actions by rel, so refusals come back sorted
	if len(refused) != 2 || refused[0] != ".bashrc" || refused[1] != ".gitconfig" {
		t.Fatalf("refused = %v, want [.bashrc .gitconfig]", refused)
	}

	if b, _ := os.ReadFile(filepath.Join(home, ".gitconfig")); string(b) != "foreign\n" {
		t.Errorf("foreign file overwritten: %q", b)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".gitconfig.kodosnew")); err != nil || string(b) != "desired\n" {
		t.Errorf(".kodosnew = %q, err=%v", b, err)
	}
	if tgt, err := os.Readlink(filepath.Join(home, ".bashrc")); err != nil || tgt != "/etc/passwd" {
		t.Errorf("foreign symlink replaced: %q %v", tgt, err)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".bashrc.kodosnew")); err != nil || string(b) != "desired3\n" {
		t.Errorf("symlink .kodosnew = %q, err=%v", b, err)
	}
	// managed link kept as-is (still under the generation root)
	if tgt, err := os.Readlink(filepath.Join(home, ".profile")); err != nil || tgt != filepath.Join(genHome, ".profile") {
		t.Errorf("managed link touched: %q %v", tgt, err)
	}
	// absent rels become symlinks through the current alias
	for _, rel := range []string{".zprofile", ".config/git/config"} {
		tgt, err := os.Readlink(filepath.Join(home, rel))
		want := filepath.Join(home, ".kodos", "generation", "current", "home", rel)
		if err != nil || tgt != want {
			t.Errorf("link %s = %q (err %v), want %q", rel, tgt, err, want)
		}
	}
	// stale managed link removed; stale foreign kept
	if _, err := os.Lstat(filepath.Join(home, ".gone")); !os.IsNotExist(err) {
		t.Errorf("stale managed link not removed")
	}
	if b, err := os.ReadFile(filepath.Join(home, ".keepme")); err != nil || string(b) != "mine\n" {
		t.Errorf("stale foreign entry disturbed: %q %v", b, err)
	}

	// idempotent re-activate: same refusals, foreign files untouched
	refused, err = activateFarm(home, genHome, newRels, newRels)
	if err != nil || len(refused) != 2 {
		t.Fatalf("re-activate: refused=%v err=%v", refused, err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".gitconfig")); string(b) != "foreign\n" {
		t.Errorf("re-activate overwrote foreign file: %q", b)
	}
}

func TestUserPruneGenerations(t *testing.T) {
	genRoot := filepath.Join(t.TempDir(), "generation")
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7} {
		d := filepath.Join(genRoot, strconv.Itoa(n))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(genRoot, "keepme"), 0o755); err != nil {
		t.Fatal(err)
	}
	// non-canonical numeric lookalikes are not generation candidates
	for _, junk := range []string{"07", "-3"} {
		if err := os.MkdirAll(filepath.Join(genRoot, junk), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("7", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := userPruneGenerations(genRoot, 5, []int{7}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{2, 3, 4, 5, 6, 7} {
		if _, err := os.Stat(filepath.Join(genRoot, strconv.Itoa(n))); err != nil {
			t.Errorf("gen %d pruned: %v", n, err)
		}
	}
	if _, err := os.Stat(filepath.Join(genRoot, "1")); !os.IsNotExist(err) {
		t.Errorf("gen 1 not pruned")
	}
	if _, err := os.Stat(filepath.Join(genRoot, "keepme")); err != nil {
		t.Errorf("non-numeric entry removed: %v", err)
	}
	for _, junk := range []string{"07", "-3"} {
		if _, err := os.Stat(filepath.Join(genRoot, junk)); err != nil {
			t.Errorf("non-canonical dir %s removed: %v", junk, err)
		}
	}

	// protect list keeps a generation outside the window (broken-alias target)
	if err := os.Remove(filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("3", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := userPruneGenerations(genRoot, 2, []int{3}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(genRoot, "3")); err != nil {
		t.Errorf("protected generation 3 pruned: %v", err)
	}
	for _, n := range []int{6, 7} {
		if _, err := os.Stat(filepath.Join(genRoot, strconv.Itoa(n))); err != nil {
			t.Errorf("window generation %d pruned: %v", n, err)
		}
	}
	for _, n := range []int{2, 4, 5} {
		if _, err := os.Stat(filepath.Join(genRoot, strconv.Itoa(n))); !os.IsNotExist(err) {
			t.Errorf("gen %d not pruned", n)
		}
	}
}

// runCaptured runs fn with os.Stdout swapped to a pipe, returning everything
// it printed plus its error.
func runCaptured(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = w, w // both on one pipe: notes are stderr now
	err = fn()
	w.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(r)
	return string(out), err
}

// runUserApplyProc runs userApply in-process, capturing stdout.
func runUserApplyProc(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runCaptured(t, func() error { return userApply(args) })
}

func TestUserApplyStampActivateFarm(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	// mirror stage: dummy fixture (with a usr/bin entry) + the backend
	// packages lockfile.lua demands, served over http like a real mirror.
	stage := t.TempDir()
	backendPkgs := []string{"alpine-base", "dbus", "e2fsprogs", "efibootmgr",
		"grub", "grub-efi", "linux-firmware", "linux-lts", "mkinitfs",
		"musl-locales", "musl-locales-lang", "openrc", "tzdata"}
	apks := []string{writeApkFixture(t, stage, "dummy", "1.0-r0", "usr/bin/dummy-hello", "usr/lib/libdummy.so")}
	for _, p := range backendPkgs {
		apks = append(apks, writeApkFixture(t, stage, p, "1.0-r0"))
	}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			http.ServeFile(w, r, filepath.Join(stage, filepath.Base(r.URL.Path)))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	// seeded user environment with an aur package: exercises the additive
	// merge seed path and the USER NOTE surfacing (stderr).
	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {}, users = { %s = { name = %q, group = "users", environment = { packages = { { repo = "aur", name = "quick" } } } } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	userPath := filepath.Join(t.TempDir(), "config.lua")
	userBase := `return {
  packages = { { repo = "base", name = "dummy" } },
  files = {
    g = { path = ".greeting", content = "hi from kodos\n", mode = "0600" },
    n = { path = ".cfg/nested", content = "hi from kodos\n" },
`
	if err := os.WriteFile(userPath, []byte(userBase+"  },\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	t.Logf("apply output:\n%s", out)
	// -noboot wants lock: only the declared package is fetched.
	if !strings.Contains(out, "fetch 1/1: dummy 1.0-r0") {
		t.Errorf("no fetch line in output:\n%s", out)
	}
	// seeded aur entry now flows (#48) but AUR is arch-only: alpine test
	// backend must warn and skip it, never pin "quick".
	if !strings.Contains(out, "WARNING: user aur: AUR is arch-only — skipped quick") {
		t.Errorf("arch-only AUR warning not surfaced:\n%s", out)
	}

	k := filepath.Join(home, ".kodos")
	userStore := filepath.Join(home, ".cache", "kodos", "store")

	// store got the fetched package
	if _, err := os.Stat(filepath.Join(userStore, "dummy", "1.0-r0", "usr", "bin", "dummy-hello")); err != nil {
		t.Errorf("package not in user store: %v", err)
	}

	// generation stamped with the manifest pins (nextGeneration starts at 0,
	// the system convention)
	genDir := filepath.Join(k, "generation", "0")
	stampRaw, err := os.ReadFile(filepath.Join(genDir, "generation.json"))
	if err != nil {
		t.Fatalf("generation stamp missing: %v", err)
	}
	var stamp metadata
	if err := json.Unmarshal(stampRaw, &stamp); err != nil {
		t.Fatalf("bad stamp: %v", err)
	}
	if stamp.SchemaVersion != 1 || stamp.Generation != 0 || stamp.Distro != "alpine" {
		t.Errorf("stamp = %+v", stamp)
	}
	if pin, ok := stamp.Packages["dummy"]; !ok || pin.Version != "1.0-r0" {
		t.Errorf("stamp packages = %+v", stamp.Packages)
	}
	if _, ok := stamp.Packages["quick"]; ok {
		t.Errorf("arch-only AUR package pinned on alpine: %+v", stamp.Packages)
	}
	if len(stamp.KernelArgs) != 0 {
		t.Errorf("stamp kernel args = %v", stamp.KernelArgs)
	}
	// stamped home files, with configured modes
	b, err := os.ReadFile(filepath.Join(genDir, "home", ".greeting"))
	if err != nil || string(b) != "hi from kodos\n" {
		t.Errorf("stamp home/.greeting = %q, err=%v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(genDir, "home", ".greeting")); err == nil && fi.Mode().Perm() != 0o600 {
		t.Errorf(".greeting mode = %o, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(genDir, "home", ".cfg", "nested")); err != nil {
		t.Errorf("nested stamp path missing: %v", err)
	}

	// alias points at the generation with a relative target
	if target, err := os.Readlink(filepath.Join(k, "generation", "current")); err != nil || target != "0" {
		t.Errorf("alias target = %q (err %v), want 0", target, err)
	}

	// farm links land under $HOME and resolve through the alias into the generation
	for _, rel := range []string{".greeting", ".cfg/nested"} {
		fi, err := os.Lstat(filepath.Join(home, rel))
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("farm %s not a symlink: %v %v", rel, fi, err)
			continue
		}
		got, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil || string(got) != "hi from kodos\n" {
			t.Errorf("farm %s = %q err=%v", rel, got, err)
		}
		abs, _ := filepath.EvalSymlinks(filepath.Join(home, rel))
		if want := filepath.Join(genDir, "home", rel); abs != want {
			t.Errorf("farm %s resolves to %s, want %s", rel, abs, want)
		}
	}

	// environment file: static bin+lib lines
	envRaw, err := os.ReadFile(filepath.Join(k, "environment"))
	if err != nil {
		t.Fatalf("environment: %v", err)
	}
	if env := string(envRaw); env != environmentLine() {
		t.Errorf("environment = %q, want %q", env, environmentLine())
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "usr", "lib")); err != nil {
		t.Errorf("bin farm has no usr/lib tree: %v", err)
	}

	// usr farm: ~/.local/usr is a managed symlink into the current gen's
	// MERGED usr tree; its files are hardlinks into the user store entry
	usrLink := filepath.Join(home, ".local", "usr")
	if fi, err := os.Lstat(usrLink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("~/.local/usr not a symlink: %v %v", fi, err)
	}
	bin := filepath.Join(usrLink, "bin", "dummy-hello")
	if _, err := os.ReadFile(bin); err != nil {
		t.Errorf("usr farm dummy-hello: %v", err)
	}
	gi, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	si, err := os.Stat(filepath.Join(userStore, "dummy", "1.0-r0", "usr", "bin", "dummy-hello"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(gi, si) {
		t.Errorf("farm dummy-hello is not a hardlink into the user store entry")
	}

	// foreign real file at a managed rel: REFUSED + .kodosnew + apply continues
	foreign := filepath.Join(home, ".profile")
	if err := os.WriteFile(foreign, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userPath, []byte(userBase+"    p = { path = \".profile\", content = \"hi from kodos\\n\" },\n  },\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("second apply failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "REFUSED .profile") {
		t.Errorf("no REFUSED line in output:\n%s", out)
	}
	if b, _ := os.ReadFile(foreign); string(b) != "mine\n" {
		t.Errorf("foreign file overwritten: %q", b)
	}
	if b, err := os.ReadFile(foreign + ".kodosnew"); err != nil || string(b) != "hi from kodos\n" {
		t.Errorf(".kodosnew = %q err=%v", b, err)
	}
	if target, _ := os.Readlink(filepath.Join(k, "generation", "current")); target != "1" {
		t.Errorf("alias after second apply = %q, want 1", target)
	}
	// within-window prune keeps the rollback target (oldGen unprotected but
	// inside the window): exactly generations 0 and 1 remain
	if got := userGenerations(filepath.Join(k, "generation")); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Errorf("generations after second apply = %v, want [0 1]", got)
	}
	// links created in apply 1 now resolve to generation 1 through the alias
	abs, _ := filepath.EvalSymlinks(filepath.Join(home, ".greeting"))
	if want := filepath.Join(k, "generation", "1", "home", ".greeting"); abs != want {
		t.Errorf("link after re-apply resolves to %s, want %s", abs, want)
	}

	// the bin farm link follows the alias: still one link, now gen 1's tree
	if abs, _ := filepath.EvalSymlinks(filepath.Join(home, ".local", "usr")); abs != filepath.Join(k, "generation", "1", "usr") {
		t.Errorf("bin farm resolves to %s, want generation 1's usr tree", abs)
	}

	// foreign real dir at ~/.local/usr: REFUSED, never touched (farm rule)
	if err := os.Remove(filepath.Join(home, ".local", "usr")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".local", "usr"), 0755); err != nil {
		t.Fatal(err)
	}
	usrKept := filepath.Join(home, ".local", "usr", "mine")
	if err := os.WriteFile(usrKept, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// warm apply reuses the store: no fetch lines
	out, err = runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("third apply failed: %v\noutput:\n%s", err, out)
	}
	if strings.Contains(out, "fetch") {
		t.Errorf("warm apply re-fetched:\n%s", out)
	}
	if !strings.Contains(out, "REFUSED .local/usr") {
		t.Errorf("no REFUSED .local/usr line:\n%s", out)
	}
	if b, err := os.ReadFile(usrKept); err != nil || string(b) != "mine\n" {
		t.Errorf("foreign .local/usr overwritten: %q %v", b, err)
	}
	for _, n := range []int{0, 1, 2} {
		if _, err := os.Stat(filepath.Join(k, "generation", strconv.Itoa(n))); err != nil {
			t.Errorf("generation %d missing after 3 applies: %v", n, err)
		}
	}

	// self-heal: hand-deleting the aliased generation must not break the
	// next apply (old-home walk treats IsNotExist as "nothing to age out")
	if err := os.RemoveAll(filepath.Join(k, "generation", "2")); err != nil {
		t.Fatal(err)
	}
	out, err = runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("apply after deleted gen dir failed: %v\noutput:\n%s", err, out)
	}
	// nextGeneration numbers from the surviving dirs, so the deleted slot 2
	// is recreated; what matters is that apply succeeded and re-aliased.
	if target, _ := os.Readlink(filepath.Join(k, "generation", "current")); target != "2" {
		t.Errorf("alias after self-heal apply = %q, want 2", target)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".greeting")); err != nil || string(b) != "hi from kodos\n" {
		t.Errorf("farm link broken after self-heal: %q %v", b, err)
	}
}

// TestUserApplyDependencyClosure pins C1: user apply must lock and fetch
// the FULL dependency closure, not just the declared names: "app" alone
// must pull its depend "libx" into the store and merge it into the gen
// usr tree. It also pins the files-stage refusals: two entries claiming
// one path, and an out-of-range octal mode.
func TestUserApplyDependencyClosure(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	stage := t.TempDir()
	backendPkgs := []string{"alpine-base", "dbus", "e2fsprogs", "efibootmgr",
		"grub", "grub-efi", "linux-firmware", "linux-lts", "mkinitfs",
		"musl-locales", "musl-locales-lang", "openrc", "tzdata"}
	apks := []string{
		writeApkFixtureDepends(t, stage, "app", "1.0-r0", "libx", "usr/bin/app-tool"),
		writeApkFixture(t, stage, "libx", "1.0-r0", "usr/bin/libx-tool"),
		writeApkFixture(t, stage, "sysworld", "1.0-r0", "usr/bin/sysworld-tool"),
	}
	for _, p := range backendPkgs {
		apks = append(apks, writeApkFixture(t, stage, p, "1.0-r0"))
	}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "APKINDEX") {
			http.ServeFile(w, r, filepath.Join(stage, "APKINDEX.tar.gz"))
			return
		}
		base := filepath.Base(r.URL.Path)
		for _, a := range apks {
			if filepath.Base(a) == base {
				http.ServeFile(w, r, a)
				return
			}
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = { { repo = "base", name = "sysworld" } }, users = { %s = { name = %q, group = "users", environment = { packages = {} } } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	userPath := filepath.Join(t.TempDir(), "config.lua")
	writeCfg := func(body string) {
		if err := os.WriteFile(userPath, []byte("return { "+body+" }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// declared "app" only: the closure must pull "libx" (fetched, pinned,
	// hardlinked into the merged usr tree).
	writeCfg(`packages = { { repo = "base", name = "app" } }`)
	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	for _, want := range []string{"app 1.0-r0", "libx 1.0-r0"} {
		if !strings.Contains(out, want) {
			t.Errorf("closure fetch missing %q:\n%s", want, out)
		}
	}
	userStore := filepath.Join(home, ".cache", "kodos", "store")
	genTool := filepath.Join(home, ".kodos", "generation", "current", "usr", "bin", "libx-tool")
	storeTool := filepath.Join(userStore, "libx", "1.0-r0", "usr", "bin", "libx-tool")
	genFi, err := os.Stat(genTool)
	if err != nil {
		t.Fatalf("dependency not merged into usr tree: %v", err)
	}
	storeFi, err := os.Stat(storeTool)
	if err != nil {
		t.Fatalf("dependency not in user store: %v", err)
	}
	if !os.SameFile(genFi, storeFi) {
		t.Errorf("gen %s is not a hardlink of the store entry", genTool)
	}
	stampRaw, err := os.ReadFile(filepath.Join(home, ".kodos", "generation", "0", "generation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stamp metadata
	if err := json.Unmarshal(stampRaw, &stamp); err != nil {
		t.Fatal(err)
	}
	if pin, ok := stamp.Packages["libx"]; !ok || pin.Version != "1.0-r0" {
		t.Errorf("stamp packages = %+v, want libx pinned", stamp.Packages)
	}

	// the SYSTEM world's packages are not the user's closure: a system-only
	// package must never be fetched or stamped into the profile (the odin
	// 697-package flood).
	if _, ok := stamp.Packages["sysworld"]; ok {
		t.Errorf("system-world package flooded the user lock")
	}
	// -noboot: the backend base/kernel/bootloader set boots nothing in a
	// user profile: linux, grub & co. must stay out of the lock.
	for _, boot := range []string{"linux-lts", "linux-firmware", "grub", "alpine-base", "mkinitfs"} {
		if _, ok := stamp.Packages[boot]; ok {
			t.Errorf("boot/base package %q joined the user lock", boot)
		}
	}
	if strings.Contains(out, "sysworld") {
		t.Errorf("system-world package fetched for the user profile:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "usr", "bin", "sysworld-tool")); err == nil {
		t.Errorf("system-world tool merged into the user usr tree")
	}

	// two file entries claiming the same path: refused, no generation
	// consumed, no staging debris left behind.
	writeCfg(`packages = { { repo = "base", name = "app" } }, files = {
    a = { path = ".dup", content = "one\n" },
    b = { path = ".dup", content = "two\n" },
  }`)
	_, err = runUserApplyProc(t, "-config", userPath)
	if err == nil || !strings.Contains(err.Error(), "claim the same path") {
		t.Errorf("duplicate path accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".kodos", "generation", "1.staging")); !os.IsNotExist(err) {
		t.Errorf("failed apply left staging debris")
	}

	// mode out of octal range: refused before any file is written.
	writeCfg(`packages = { { repo = "base", name = "app" } }, files = {
    m = { path = ".moded", content = "x\n", mode = "77777" },
  }`)
	_, err = runUserApplyProc(t, "-config", userPath)
	if err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("out-of-range mode accepted: %v", err)
	}
}

// TestActivateUserUsrForeignLink pins I3: only the exact managed target
// (genRoot/current/usr) is ours. A symlink into any OTHER place under
// genRoot — e.g. a generation's home tree planted by a files.path trick —
// is foreign wiring: REFUSED, never retargeted.
func TestActivateUserUsrForeignLink(t *testing.T) {
	home := t.TempDir()
	genRoot := filepath.Join(home, ".kodos", "generation")
	managed := filepath.Join(genRoot, "current", "usr")
	if err := os.MkdirAll(managed, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".local", "usr")
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(managed, link); err != nil {
		t.Fatal(err)
	}
	out, err := runCaptured(t, func() error { return activateUserUsr(home, genRoot) })
	if err != nil || strings.Contains(out, "REFUSED") {
		t.Errorf("managed alias link rejected: %v\n%s", err, out)
	}

	sneaky := filepath.Join(genRoot, "0", "home", ".local", "usr")
	if err := os.MkdirAll(sneaky, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sneaky, link); err != nil {
		t.Fatal(err)
	}
	out, err = runCaptured(t, func() error { return activateUserUsr(home, genRoot) })
	if err != nil {
		t.Fatalf("activateUserUsr: %v\n%s", err, out)
	}
	if !strings.Contains(out, "REFUSED .local/usr") {
		t.Errorf("foreign genRoot link treated as managed:\n%s", out)
	}
	if target, _ := os.Readlink(link); target != sneaky {
		t.Errorf("foreign link retargeted to %q", target)
	}
}

func TestEnvironmentLine(t *testing.T) {
	want := "export PATH=\"$HOME/.local/usr/bin:$HOME/.local/usr/local/bin${PATH:+:$PATH}\"\n" +
		"export LD_LIBRARY_PATH=\"$HOME/.local/usr/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\"\n" +
		"export GI_TYPELIB_PATH=\"$HOME/.local/usr/lib/girepository-1.0${GI_TYPELIB_PATH:+:$GI_TYPELIB_PATH}\"\n" +
		"export XDG_DATA_DIRS=\"$HOME/.local/usr/share:/usr/local/share:/usr/share${XDG_DATA_DIRS:+:$XDG_DATA_DIRS}\"\n"
	if got := environmentLine(); got != want {
		t.Errorf("environmentLine = %q, want %q", got, want)
	}
}

// TestRunUserHookReplay drives the user-level replay with #!/bin/sh stubs
// under a temp usr tree, logging "tool args" to an absolute path: every
// rebuilder that exists runs against the tree's own share dirs, icon caches
// rebuild only for dirs holding index.theme, a missing tool is skipped
// silently, and a failing tool warns without stopping the rest.
func TestRunUserHookReplay(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(root, "hook.log")
	putTool := func(tool, body string) {
		t.Helper()
		p := filepath.Join(root, "bin", tool)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	logBody := func(tool string) string {
		return fmt.Sprintf("printf '%%s %%s\\n' \"%s\" \"$*\" >> %s\n", tool, logPath)
	}
	for _, tool := range []string{"glib-compile-schemas", "gtk-update-icon-cache",
		"update-desktop-database", "update-mime-database"} {
		putTool(tool, logBody(tool))
	}
	for _, dir := range []string{"share/glib-2.0/schemas", "share/applications",
		"share/mime", "share/icons/hicolor", "share/icons/empty"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "share/icons/hicolor/index.theme"),
		[]byte("[Icon Theme]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	readLog := func() string {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return ""
		}
		return string(b)
	}

	_, err := runCaptured(t, func() error { runUserHookReplay(root); return nil })
	if err != nil {
		t.Fatal(err)
	}
	log := readLog()
	for _, want := range []string{
		"glib-compile-schemas " + filepath.Join(root, "share/glib-2.0/schemas") + "\n",
		"gtk-update-icon-cache -q " + filepath.Join(root, "share/icons/hicolor") + "\n",
		"update-desktop-database --quiet " + filepath.Join(root, "share/applications") + "\n",
		"update-mime-database " + filepath.Join(root, "share/mime") + "\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("hook log missing %q, got:\n%s", want, log)
		}
	}
	if strings.Contains(log, filepath.Join(root, "share/icons/empty")) {
		t.Errorf("icon dir without index.theme got an icon cache run:\n%s", log)
	}

	// missing tool: skipped silently, no panic, no new line.
	if err := os.Remove(filepath.Join(root, "bin", "update-mime-database")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	out, err := runCaptured(t, func() error { runUserHookReplay(root); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "update-mime-database") {
		t.Errorf("missing tool mentioned: %q", out)
	}
	if log := readLog(); strings.Contains(log, "update-mime-database") {
		t.Errorf("missing tool ran anyway:\n%s", log)
	}

	// failing tool: warns, remaining hooks still run.
	putTool("glib-compile-schemas", "exit 3\n")
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	out, err = runCaptured(t, func() error { runUserHookReplay(root); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "WARNING: user hook glib-compile-schemas") {
		t.Errorf("failing hook not warned about: %q", out)
	}
	log = readLog()
	for _, want := range []string{"gtk-update-icon-cache", "update-desktop-database"} {
		if !strings.Contains(log, want) {
			t.Errorf("hook %s skipped after an earlier one failed:\n%s", want, log)
		}
	}
}

// TestStampUserUsrMerge pins the merged-tree stamp: files land as HARDLINKS
// into the generation's usr tree (same inode as the store entry), directories
// merge across packages, a file carried twice goes to the first by sorted
// name with a NOTE for the loser, package-internal symlinks are recreated,
// and absolute interpreter shebangs are rewritten to the generation's own
// interpreter through the current alias (only when the profile provides it).
func TestStampUserUsrMerge(t *testing.T) {
	tmp := t.TempDir()
	userStore := filepath.Join(tmp, "store")
	put := func(pkg, ver, rel, content string) {
		t.Helper()
		p := filepath.Join(userStore, pkg, ver, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, pv := range [][2]string{{"aaa", "1.0"}, {"bbb", "2.0"}} {
		put(pv[0], pv[1], "usr/bin/shared", pv[0]+"\n")
		put(pv[0], pv[1], "usr/bin/"+pv[0]+"-only", pv[0]+"\n")
		put(pv[0], pv[1], "usr/lib/libshared.so", pv[0]+"\n")
		put(pv[0], pv[1], "usr/lib/python3.14/site-packages/"+pv[0]+".py", pv[0]+"\n")
	}
	put("aaa", "1.0", "usr/bin/python3", "interpreter-standin\n")
	put("aaa", "1.0", "usr/bin/needs-interp", "#!/usr/bin/python3 -s\nprint('hi')\n")
	put("bbb", "2.0", "usr/bin/foreign-interp", "#!/usr/bin/ruby\nputs 1\n")
	if err := os.Symlink("shared", filepath.Join(userStore, "aaa", "1.0", "usr", "bin", "lnk")); err != nil {
		t.Fatal(err)
	}
	// Arch-style package: the real binary lives under usr/lib and the
	// launcher is an ABSOLUTE in-package symlink (helix 25.07.1-2 ships
	// exactly usr/bin/helix -> /usr/lib/helix/hx, #86), plus an absolute
	// link to something no pinned package provides (system dependency)
	put("helix", "25.07", "usr/lib/helix/hx", "ELF-standin\n")
	put("brave-bin", "1.0", "opt/brave/brave", "brave-elf\n")
	put("aaa", "1.0", "opt/shared-dir/content", "directory owner\n")
	put("bbb", "2.0", "opt/brave/metadata", "owned by bbb\n")
	put("bbb", "2.0", "opt/alias/payload", "must stay out\n")
	outsideDir := filepath.Join(tmp, "opt-outside")
	if err := os.MkdirAll(filepath.Join(userStore, "aaa", "1.0", "opt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../opt-outside", filepath.Join(userStore, "aaa", "1.0", "opt", "alias")); err != nil {
		t.Fatal(err)
	}
	braveOpt := filepath.Join(userStore, "brave-bin", "1.0", "opt", "brave")
	if err := os.MkdirAll(braveOpt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("brave", filepath.Join(braveOpt, "metadata")); err != nil {
		t.Fatal(err)
	}
	braveTopOpt := filepath.Join(userStore, "brave-bin", "1.0", "opt")
	if err := os.Symlink("brave", filepath.Join(braveTopOpt, "shared-dir")); err != nil {
		t.Fatal(err)
	}
	braveBin := filepath.Join(userStore, "brave-bin", "1.0", "usr", "bin")
	if err := os.MkdirAll(braveBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/opt/brave/brave", filepath.Join(braveBin, "brave")); err != nil {
		t.Fatal(err)
	}
	hx := filepath.Join(userStore, "helix", "25.07", "usr", "bin")
	if err := os.MkdirAll(hx, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/lib/helix/hx", filepath.Join(hx, "helix")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/share/never-pinned", filepath.Join(hx, "sysdep")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "outside")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret")
	if err := os.WriteFile(outsideSecret, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(userStore, "aaa", "1.0", "opt", "vendor")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/opt/vendor/secret", filepath.Join(hx, "vendor-secret")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/../../outside", filepath.Join(hx, "escape")); err != nil {
		t.Fatal(err)
	}

	genDir := filepath.Join(tmp, "gen")
	pins := map[string]pkgPin{"bbb": {Version: "2.0"}, "aaa": {Version: "1.0"}, "helix": {Version: "25.07"}, "brave-bin": {Version: "1.0"}}
	out, err := runCaptured(t, func() error { return stampUserUsr(genDir, userStore, pins) })
	if err != nil {
		t.Fatalf("stampUserUsr: %v\n%s", err, out)
	}

	// hardlinked into the tree (same inode as the winning store entry), NOT symlinked
	owner := map[string]string{"usr/bin/shared": "aaa", "usr/bin/aaa-only": "aaa",
		"usr/bin/bbb-only": "bbb", "usr/lib/libshared.so": "aaa"}
	for rel, pkg := range owner {
		gi, err := os.Stat(filepath.Join(genDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		if gi.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s: symlink, want hardlink", rel)
		}
		si, err := os.Stat(filepath.Join(userStore, pkg, pins[pkg].Version, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(gi, si) {
			t.Errorf("%s: not a hardlink into %s's store entry", rel, pkg)
		}
	}
	// directories MERGE: one python3.14 dir carries both packages' files
	for _, rel := range []string{"usr/lib/python3.14/site-packages/aaa.py",
		"usr/lib/python3.14/site-packages/bbb.py"} {
		if _, err := os.Stat(filepath.Join(genDir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("merged dir lost %s: %v", rel, err)
		}
	}
	// collision NOTE for the loser
	if !strings.Contains(out, "NOTE: bbb 2.0: usr/bin/shared already provided by aaa") {
		t.Errorf("no collision NOTE in output:\n%s", out)
	}
	// package-internal symlink recreated verbatim
	if tgt, err := os.Readlink(filepath.Join(genDir, "usr", "bin", "lnk")); err != nil || tgt != "shared" {
		t.Errorf("lnk -> %q, %v; want -> shared", tgt, err)
	}
	// #86: ABSOLUTE in-package symlink must be re-linked relative into the
	// farm — a verbatim copy points at the (nonexistent) system path and
	// dangles while its binary sits in the very same tree
	tgt, err := os.Readlink(filepath.Join(genDir, "usr", "bin", "helix"))
	if err != nil {
		t.Errorf("usr/bin/helix missing: %v", err)
	} else if filepath.IsAbs(tgt) {
		t.Errorf("usr/bin/helix must be re-linked farm-relative, got absolute %q", tgt)
	} else if st, err := os.Stat(filepath.Join(genDir, "usr", "bin", "helix")); err != nil || !st.Mode().IsRegular() {
		t.Errorf("usr/bin/helix must resolve to the farm's own usr/lib/helix/hx: %v", err)
	}
	// absolute target NO pinned package provides stays verbatim (system dep)
	if tgt, err := os.Readlink(filepath.Join(genDir, "usr", "bin", "sysdep")); err != nil || tgt != "/usr/share/never-pinned" {
		t.Errorf("system-dep absolute link changed: %q, %v", tgt, err)
	}
	if tgt, err := os.Readlink(filepath.Join(genDir, "usr", "bin", "escape")); err != nil || tgt != "/usr/../../outside" {
		t.Errorf("escaping absolute link was rewritten outside the generation: %q, %v", tgt, err)
	}
	if tgt, err := os.Readlink(filepath.Join(genDir, "usr", "bin", "vendor-secret")); err != nil || tgt != "/opt/vendor/secret" {
		t.Errorf("symlinked-ancestor escape was rewritten: %q, %v", tgt, err)
	}
	if b, err := os.ReadFile(filepath.Join(genDir, "opt", "brave", "metadata")); err != nil || string(b) != "owned by bbb\n" {
		t.Errorf("later /opt symlink replaced an existing file: %q, %v", b, err)
	}
	if !strings.Contains(out, "brave-bin 1.0: opt/brave/metadata already provided by bbb") {
		t.Errorf("missing /opt collision note:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(outsideDir, "payload")); !os.IsNotExist(err) {
		t.Errorf("later package traversed an opt directory symlink: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(genDir, "opt", "shared-dir", "content")); err != nil || string(b) != "directory owner\n" {
		t.Errorf("later /opt symlink replaced an existing directory: %q, %v", b, err)
	}
	if !strings.Contains(out, "brave-bin 1.0: opt/shared-dir already provided by aaa") {
		t.Errorf("missing symlink-over-directory note:\n%s", out)
	}
	brave := filepath.Join(genDir, "usr", "bin", "brave")
	if tgt, err := os.Readlink(brave); err != nil || filepath.IsAbs(tgt) {
		t.Errorf("usr/bin/brave must be farm-relative: %q, %v", tgt, err)
	} else {
		live := filepath.Join(tmp, "home", ".local", "usr")
		if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(genDir, "usr"), live); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(live, "bin", "brave")); err != nil || string(b) != "brave-elf\n" {
			t.Errorf("activated usr/bin/brave does not resolve into opt: %q, %v", b, err)
		}
	}
	// shebang rewrite: profile provides python3 (rewritten through the alias,
	// flags kept, exec bit kept); ruby it does not (left untouched)
	patched, err := os.ReadFile(filepath.Join(genDir, "usr", "bin", "needs-interp"))
	if err != nil {
		t.Fatal(err)
	}
	want := "#!" + filepath.Join(tmp, "current", "usr", "bin", "python3") + " -s\nprint('hi')\n"
	if string(patched) != want {
		t.Errorf("patched shebang = %q, want %q", string(patched), want)
	}
	if fi, err := os.Stat(filepath.Join(genDir, "usr", "bin", "needs-interp")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("patched file mode = %v, want 0755", fi.Mode())
	}
	untouched, err := os.ReadFile(filepath.Join(genDir, "usr", "bin", "foreign-interp"))
	if err != nil || !strings.HasPrefix(string(untouched), "#!/usr/bin/ruby") {
		t.Errorf("foreign-interp modified: %q, %v", string(untouched), err)
	}
	// the store entry behind the rewritten file stays pristine
	pristine, err := os.ReadFile(filepath.Join(userStore, "aaa", "1.0", "usr", "bin", "needs-interp"))
	if err != nil || !strings.HasPrefix(string(pristine), "#!/usr/bin/python3 -s") {
		t.Errorf("store entry modified by rewrite: %q, %v", string(pristine), err)
	}
}

// ====================================================================
// Task 6: user status + rollback
// ====================================================================

// writeUserGen stamps a minimal user generation (generation.json + home/ tree)
// and returns the generation dir.
func writeUserGen(t *testing.T, genRoot string, n int, pins map[string]pkgPin, files map[string]string) string {
	t.Helper()
	genDir := filepath.Join(genRoot, strconv.Itoa(n))
	if err := os.MkdirAll(filepath.Join(genDir, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := metadata{SchemaVersion: 1, Generation: n, Distro: "arch", Packages: pins, KernelArgs: []string{}}
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(genDir, "generation.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		p := filepath.Join(genDir, "home", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return genDir
}

func TestUserStatusPinsAndFiles(t *testing.T) {
	home := t.TempDir()
	genRoot := filepath.Join(home, ".kodos", "generation")
	writeUserGen(t, genRoot, 0, map[string]pkgPin{"rbpkg": {Version: "1.0-r0"}}, map[string]string{".greeting": "v0\n"})
	writeUserGen(t, genRoot, 1,
		map[string]pkgPin{"sl": {Version: "5.05-6"}, "rbpkg": {Version: "1.0-r0"}},
		map[string]string{".greeting": "v1\n", ".cfg/nested": "n\n"})
	if err := os.Symlink("1", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := userStatusTo(&buf, home); err != nil {
		t.Fatalf("userStatusTo: %v", err)
	}
	out := buf.String()
	t.Logf("status output:\n%s", out)
	for _, want := range []string{
		"current → " + filepath.Join(genRoot, "1"),
		"generations: 0 1",
		"pin rbpkg 1.0-r0",
		"pin sl 5.05-6",
		"file .cfg/nested",
		"file .greeting",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	// pins and files are each sorted; rbpkg before sl proves package ordering
	if strings.Index(out, "pin rbpkg") > strings.Index(out, "pin sl") {
		t.Errorf("pins not sorted:\n%s", out)
	}
}

// TestUserStatusBrokenAlias pins the Review Focus: a current alias whose
// target is gone yields a BROKEN line (returned as the error main prints)
// while the generation list still prints.
func TestUserStatusBrokenAlias(t *testing.T) {
	home := t.TempDir()
	genRoot := filepath.Join(home, ".kodos", "generation")
	writeUserGen(t, genRoot, 2, map[string]pkgPin{"rbpkg": {Version: "1.0-r0"}}, map[string]string{".greeting": "v2\n"})
	if err := os.Symlink("9", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err := userStatusTo(&buf, home)
	if err == nil || !strings.Contains(err.Error(), "BROKEN") {
		t.Fatalf("broken alias: err = %v, want BROKEN", err)
	}
	out := buf.String()
	if !strings.Contains(out, "generations: 2") {
		t.Errorf("generation list not printed on broken alias:\n%s", out)
	}
}

// TestUserRollbackFlipsFarmAndEnvironment pins the second Review Focus:
// rollback to an explicit N flips the alias, relinks the farm to the target
// gen's home tree, and rewrites environment (static bin-farm line since the
// farm landed: the alias flip is what retargets it).
func TestUserRollbackFlipsFarmAndEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	genRoot := filepath.Join(home, ".kodos", "generation")

	writeUserGen(t, genRoot, 0, map[string]pkgPin{"rbpkg": {Version: "1.0-r0"}}, map[string]string{".greeting": "v0\n"})
	writeUserGen(t, genRoot, 1, map[string]pkgPin{"rbpkg": {Version: "2.0-r0"}}, map[string]string{".greeting": "v1\n", ".extra": "e1\n"})
	if err := os.Symlink("1", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	// farm links through the alias, as activateFarm creates them
	for _, rel := range []string{".greeting", ".extra"} {
		if err := os.Symlink(filepath.Join(genRoot, "current", "home", rel), filepath.Join(home, rel)); err != nil {
			t.Fatal(err)
		}
	}
	// store entries for both pins (userBinDirs keeps only existing dirs)
	userStore := filepath.Join(home, ".cache", "kodos", "store")
	for _, ver := range []string{"1.0-r0", "2.0-r0"} {
		if err := os.MkdirAll(filepath.Join(userStore, "rbpkg", ver, "usr", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".kodos", "environment"),
		[]byte(environmentLine()), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runCaptured(t, func() error { return userRollback([]string{"0"}) })
	if err != nil {
		t.Fatalf("userRollback: %v\noutput:\n%s", err, out)
	}
	t.Logf("rollback output:\n%s", out)
	if !strings.Contains(out, "rollback: generation 1 -> 0") {
		t.Errorf("no rollback line:\n%s", out)
	}

	if target, _ := os.Readlink(filepath.Join(genRoot, "current")); target != "0" {
		t.Errorf("alias after rollback = %q, want 0", target)
	}
	// farm content swapped through the alias
	if b, err := os.ReadFile(filepath.Join(home, ".greeting")); err != nil || string(b) != "v0\n" {
		t.Errorf(".greeting after rollback = %q (err %v), want v0", b, err)
	}
	abs, _ := filepath.EvalSymlinks(filepath.Join(home, ".greeting"))
	if want := filepath.Join(genRoot, "0", "home", ".greeting"); abs != want {
		t.Errorf(".greeting resolves to %s, want %s", abs, want)
	}
	// a rel only the newer gen carried is aged out (managed link removed)
	if _, err := os.Lstat(filepath.Join(home, ".extra")); !os.IsNotExist(err) {
		t.Errorf("stale managed link .extra survived rollback: %v", err)
	}
	// environment is the static bin-farm line (the alias flip retargets it)
	env, err := os.ReadFile(filepath.Join(home, ".kodos", "environment"))
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != environmentLine() {
		t.Errorf("environment = %q, want the static line", env)
	}
	// rollback (re)creates the ~/.local/usr link off the flipped alias
	usrLink := filepath.Join(home, ".local", "usr")
	if fi, err := os.Lstat(usrLink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("~/.local/usr after rollback: %v %v", fi, err)
	} else if target, _ := os.Readlink(usrLink); target != filepath.Join(genRoot, "current", "usr") {
		t.Errorf(".local/usr -> %q, want the current alias usr tree", target)
	}
}

// TestUserRollbackBrokenAliasRefuses pins the first Review Focus: with the
// current alias pointing at a missing generation, implicit rollback refuses
// (no guessing) and touches nothing; an explicit N is still allowed and
// heals the farm through the alias.
func TestUserRollbackBrokenAliasRefuses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	genRoot := filepath.Join(home, ".kodos", "generation")
	writeUserGen(t, genRoot, 1, map[string]pkgPin{"rbpkg": {Version: "1.0-r0"}}, map[string]string{".greeting": "v1\n"})
	if err := os.Symlink("9", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".greeting")
	if err := os.Symlink(filepath.Join(genRoot, "current", "home", ".greeting"), link); err != nil {
		t.Fatal(err)
	}

	out, err := runCaptured(t, func() error { return userRollback(nil) })
	if err == nil {
		t.Fatalf("implicit rollback on broken alias succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(err.Error(), "no usable current alias") {
		t.Errorf("refusal error = %v, want it to name the broken alias", err)
	}
	if target, _ := os.Readlink(filepath.Join(genRoot, "current")); target != "9" {
		t.Errorf("refused rollback touched the alias: %q", target)
	}
	if tgt, _ := os.Readlink(link); tgt != filepath.Join(genRoot, "current", "home", ".greeting") {
		t.Errorf("refused rollback touched the farm link: %q", tgt)
	}

	// explicit N: no guessing involved, so it proceeds and heals
	if _, err := runCaptured(t, func() error { return userRollback([]string{"1"}) }); err != nil {
		t.Fatalf("explicit rollback on broken alias: %v", err)
	}
	if target, _ := os.Readlink(filepath.Join(genRoot, "current")); target != "1" {
		t.Errorf("alias after explicit rollback = %q, want 1", target)
	}
	if b, err := os.ReadFile(link); err != nil || string(b) != "v1\n" {
		t.Errorf("farm link not healed: %q (err %v)", b, err)
	}
}

// TestUserRollbackPreviousSkipsUnreadable: implicit rollback picks the
// highest generation BELOW current whose generation.json still loads.
func TestUserRollbackPreviousSkipsUnreadable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	genRoot := filepath.Join(home, ".kodos", "generation")
	writeUserGen(t, genRoot, 0, map[string]pkgPin{"rbpkg": {Version: "1.0-r0"}}, map[string]string{".greeting": "v0\n"})
	writeUserGen(t, genRoot, 1, map[string]pkgPin{"rbpkg": {Version: "2.0-r0"}}, map[string]string{".greeting": "v1\n"})
	if err := os.WriteFile(filepath.Join(genRoot, "1", "generation.json"), []byte("{corrupt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeUserGen(t, genRoot, 2, map[string]pkgPin{"rbpkg": {Version: "3.0-r0"}}, map[string]string{".greeting": "v2\n"})
	if err := os.Symlink("2", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}

	if _, err := runCaptured(t, func() error { return userRollback(nil) }); err != nil {
		t.Fatalf("implicit rollback: %v", err)
	}
	if target, _ := os.Readlink(filepath.Join(genRoot, "current")); target != "0" {
		t.Errorf("alias = %q, want 0 (unreadable gen 1 must be skipped)", target)
	}
	// explicit N at an unreadable generation is refused too
	_, err := runCaptured(t, func() error { return userRollback([]string{"1"}) })
	if err == nil || !strings.Contains(err.Error(), "no generation 1") {
		t.Errorf("explicit rollback to unreadable gen: err = %v", err)
	}
	if target, _ := os.Readlink(filepath.Join(genRoot, "current")); target != "0" {
		t.Errorf("refused explicit rollback touched the alias: %q", target)
	}
}

// TestUserShellPlan pins the user shell contract: a BROKEN or absent current
// alias yields a named error that points at kodos user apply (nothing is
// guessed); otherwise the plan is the farm bin dirs — the same merged usr
// tree the login shell sees via ~/.kodos/environment.
func TestUserShellPlan(t *testing.T) {
	home := t.TempDir()
	genRoot := filepath.Join(home, ".kodos", "generation")

	// never applied: absent alias is an error that names kodos user apply
	if _, err := userShellPlan(home); err == nil || !strings.Contains(err.Error(), "kodos user apply") {
		t.Errorf("no alias: got %v; want error naming kodos user apply", err)
	}

	writeUserGen(t, genRoot, 3, map[string]pkgPin{"sl": {Version: "5.05-6"}}, nil)
	if err := os.MkdirAll(filepath.Join(genRoot, "3", "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("3", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".local"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(genRoot, "current", "usr"), filepath.Join(home, ".local", "usr")); err != nil {
		t.Fatal(err)
	}
	bins, err := userShellPlan(home)
	if err != nil {
		t.Fatal(err)
	}
	wantBin := filepath.Join(home, ".local", "usr", "bin")
	if len(bins) != 1 || bins[0] != wantBin {
		t.Errorf("bins = %v; want [%s]", bins, wantBin)
	}

	// BROKEN alias: same named-error contract
	if err := os.Remove(filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("9", filepath.Join(genRoot, "current")); err != nil {
		t.Fatal(err)
	}
	if _, err := userShellPlan(home); err == nil || !strings.Contains(err.Error(), "kodos user apply") {
		t.Errorf("broken alias: got %v; want error naming kodos user apply", err)
	}
}

// ---- #48: user-level AUR, flatpak, prune guard ----

func TestUserBuildAur(t *testing.T) {
	tmp := t.TempDir()
	buildRoot := filepath.Join(tmp, "build")
	userStore := filepath.Join(tmp, "store")
	name := "fakeaur"

	art := filepath.Join(tmp, name+"-1.0-1-x86_64.pkg.tar.zst")
	writeTzstArtifact(t, art,
		tzstMember{".PKGINFO", 0o644, "pkgname = fakeaur\npkgver = 1.0-1\narch = x86_64\n"},
		tzstMember{"usr/bin/" + name, 0o755, "#!/bin/sh\necho hi\n"})

	// Shims stand in for the host tools: git no-ops (the clone dir is
	// pre-populated), makepkg drops the artifact fixture into its cwd and
	// counts invocations.
	shim := t.TempDir()
	count := filepath.Join(shim, "builds")
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mksh := fmt.Sprintf("#!/bin/sh\necho x >> %s\ncp %s .\n", count, art)
	if err := os.WriteFile(filepath.Join(shim, "makepkg"), []byte(mksh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+":"+os.Getenv("PATH"))
	builds := func() int { b, _ := os.ReadFile(count); return strings.Count(string(b), "x") }

	dir := filepath.Join(buildRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pkgbuild := filepath.Join(dir, "PKGBUILD")
	if err := os.WriteFile(pkgbuild, []byte("pkgver=1.0\npkgrel=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// non-arch backend: warn + skip, nothing touched
	pins, err := userBuildAur(buildRoot, userStore, "alpine", []string{name})
	if err != nil || len(pins) != 0 || builds() != 0 {
		t.Fatalf("alpine AUR must skip: pins=%v builds=%d err=%v", pins, builds(), err)
	}

	// arch: build, harvest into the user store, pin repo=aur with checksum
	pins, err = userBuildAur(buildRoot, userStore, "arch", []string{name})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := pins[name]; !ok || p.Version != "1.0-1" || p.Repo != "aur" || p.Checksum == "" {
		t.Errorf("aur pins = %+v", pins)
	}
	if builds() != 1 {
		t.Errorf("builds = %d, want 1", builds())
	}
	if _, err := os.Stat(filepath.Join(userStore, name, "1.0-1", "usr", "bin", name)); err != nil {
		t.Errorf("artifact not unpacked into user store: %v", err)
	}
	// makepkg --config replaces /etc/makepkg.conf entirely, so the build
	// config must source it (odin: blind override => empty $PKGEXT => every
	// user AUR build failed).
	conf, err := os.ReadFile(filepath.Join(buildRoot, "makepkg.conf"))
	if err != nil || !strings.Contains(string(conf), ". /etc/makepkg.conf") {
		t.Errorf("build makepkg.conf must source the distro default: %q (%v)", conf, err)
	}

	// warm: static PKGBUILD at the stored version must not rebuild
	pins, err = userBuildAur(buildRoot, userStore, "arch", []string{name})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := pins[name]; !ok || p.Version != "1.0-1" {
		t.Errorf("warm pins = %+v", pins)
	}
	if builds() != 1 {
		t.Errorf("warm reuse failed: builds = %d, want 1", builds())
	}

	// drift: pkgrel bump rebuilds (the shim re-emits the same fixture, so
	// the harvested version stays 1.0-1; what matters is the rebuild)
	if err := os.WriteFile(pkgbuild, []byte("pkgver=1.0\npkgrel=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := userBuildAur(buildRoot, userStore, "arch", []string{name}); err != nil {
		t.Fatal(err)
	}
	if builds() != 2 {
		t.Errorf("drift rebuild missing: builds = %d, want 2", builds())
	}

	// build failure: warn + skip, apply continues, no pin for the name
	failing := "#!/bin/sh\necho '===> ERROR: makedepends missing' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(shim, "makepkg"), []byte(failing), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pkgbuild, []byte("pkgver=1.0\npkgrel=3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pins, err = userBuildAur(buildRoot, userStore, "arch", []string{name})
	if err != nil {
		t.Fatalf("AUR build failure must not abort apply: %v", err)
	}
	if _, ok := pins[name]; ok {
		t.Errorf("failed build pinned anyway: %+v", pins)
	}
}

func TestUserApplyFlatpak(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	stage := t.TempDir()
	apks := []string{writeApkFixture(t, stage, "dummy", "1.0-r0", "usr/bin/dummy-hello")}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			http.ServeFile(w, r, filepath.Join(stage, filepath.Base(r.URL.Path)))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	// fake flatpak: records every invocation
	shim := t.TempDir()
	fpLog := filepath.Join(shim, "calls")
	if err := os.WriteFile(filepath.Join(shim, "flatpak"),
		[]byte("#!/bin/sh\necho \"$@\" >> "+fpLog+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+":"+os.Getenv("PATH"))

	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } }, flatpak = { type = "flatpak", name = "flathub", url = "https://dl.flathub.org/repo/flathub.flatpakrepo" } }, system = { host_name = "test", locale = { default = "C.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {}, users = { %s = { name = %q, group = "users", environment = { packages = { { repo = "flatpak", name = "org.test.App" } } } } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	userPath := filepath.Join(t.TempDir(), "config.lua")
	if err := os.WriteFile(userPath, []byte(`return { packages = { { repo = "base", name = "dummy" }, { repo = "flatpak", name = "org.user.App" } } }`), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "flatpak install --user flathub: org.test.App org.user.App") {
		t.Errorf("no flatpak install line:\n%s", out)
	}
	logged, err := os.ReadFile(fpLog)
	if err != nil {
		t.Fatalf("flatpak never invoked: %v", err)
	}
	callLog := string(logged)
	if !strings.Contains(callLog, "remote-add --user --if-not-exists flathub https://dl.flathub.org/repo/flathub.flatpakrepo") {
		t.Errorf("remote not added at user scope:\n%s", callLog)
	}
	if !strings.Contains(callLog, "install -y --noninteractive --user flathub org.test.App org.user.App") {
		t.Errorf("apps not installed at user scope:\n%s", callLog)
	}

	// apps are STATE: no pin, no store entry
	stampRaw, err := os.ReadFile(filepath.Join(home, ".kodos", "generation", "0", "generation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stamp metadata
	if err := json.Unmarshal(stampRaw, &stamp); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"org.test.App", "org.user.App"} {
		if _, ok := stamp.Packages[id]; ok {
			t.Errorf("flatpak app pinned: %+v", stamp.Packages)
		}
	}
	if _, ok := stamp.Packages["dummy"]; !ok {
		t.Errorf("base package lost: %+v", stamp.Packages)
	}

	// system config WITHOUT repos.flatpak (and no flatpak seed): the USER's
	// apps must fail loud at apply, generate's own rule only sees system
	// declarations.
	noRemote := filepath.Join(t.TempDir(), "config.lua")
	noRemoteLua := strings.Replace(sysLua, `, flatpak = { type = "flatpak", name = "flathub", url = "https://dl.flathub.org/repo/flathub.flatpakrepo" }`, "", 1)
	noRemoteLua = strings.Replace(noRemoteLua, `environment = { packages = { { repo = "flatpak", name = "org.test.App" } } }`, `environment = { dotfiles = "none" }`, 1)
	if err := os.WriteFile(noRemote, []byte(noRemoteLua), 0o600); err != nil {
		t.Fatal(err)
	}
	userSystemConfigPath = noRemote
	out, err = runUserApplyProc(t, "-config", userPath)
	if err == nil || !strings.Contains(err.Error(), "no repos.flatpak remote") {
		t.Errorf("missing system remote must fail loud: err=%v out=%s", err, out)
	}
}

func TestPruneGenerationsPreservesUserGenRefs(t *testing.T) {
	writeGen := func(dir, pkgs string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"schema_version":1,"packages":` + pkgs + `}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "generation.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	chroot := t.TempDir()
	s := &system{chroot: chroot}
	gen := filepath.Join(chroot, "kod", "generation")
	writeGen(filepath.Join(gen, "0"), `{"onlyold":{"version":"1"},"shared":{"version":"1"}}`)
	writeGen(filepath.Join(gen, "1"), `{"shared":{"version":"1"}}`)
	writeGen(filepath.Join(gen, "2"), `{"shared":{"version":"1"}}`)
	writeGen(filepath.Join(gen, "3"), `{"shared":{"version":"1"}}`)
	store := filepath.Join(chroot, "kod", "store")
	for _, e := range []struct{ pkg, ver string }{{"onlyold", "1"}, {"shared", "1"}} {
		if err := os.MkdirAll(filepath.Join(store, e.pkg, e.ver), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// a user profile pins ONLYOLD: no surviving SYSTEM generation does.
	writeGen(filepath.Join(chroot, "home", "alice", ".kodos", "generation", "7"),
		`{"onlyold":{"version":"1"}}`)

	// keep=1 unprotected + protect{3}: survivors {3,2}, pruned {0,1}
	if err := s.pruneGenerations(1, []int{3}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(gen, "0")); !os.IsNotExist(err) {
		t.Errorf("gen0 not pruned")
	}
	if _, err := os.Stat(filepath.Join(store, "shared", "1")); err != nil {
		t.Errorf("shared entry GC'd despite survivor pin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store, "onlyold", "1")); err != nil {
		t.Errorf("onlyold GC'd out from under a user pin: %v", err)
	}

	// unparseable user stamp: fail closed, the whole store GC is skipped
	chroot2 := t.TempDir()
	s2 := &system{chroot: chroot2}
	gen2 := filepath.Join(chroot2, "kod", "generation")
	writeGen(filepath.Join(gen2, "0"), `{"gone":{"version":"1"}}`)
	writeGen(filepath.Join(gen2, "1"), `{"keep":{"version":"1"}}`)
	writeGen(filepath.Join(gen2, "2"), `{"keep":{"version":"1"}}`)
	store2 := filepath.Join(chroot2, "kod", "store")
	if err := os.MkdirAll(filepath.Join(store2, "gone", "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGen(filepath.Join(chroot2, "home", "bob", ".kodos", "generation", "0"), "{broken")
	if err := s2.pruneGenerations(1, []int{2}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(gen2, "0")); !os.IsNotExist(err) {
		t.Errorf("gen0 dir must still be pruned")
	}
	if _, err := os.Stat(filepath.Join(store2, "gone", "1")); err != nil {
		t.Errorf("store GC must be skipped when a user stamp is unreadable: %v", err)
	}
}

// ---- #49: user-store GC ----

func TestUserStoreGC(t *testing.T) {
	home := t.TempDir()
	genRoot := filepath.Join(home, ".kodos", "generation")
	store := filepath.Join(home, ".cache", "kodos", "store")

	writeGen := func(g int, pkgs string) {
		dir := filepath.Join(genRoot, strconv.Itoa(g))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"schema_version":1,"packages":` + pkgs + "}\n"
		if err := os.WriteFile(filepath.Join(dir, "generation.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkEntry := func(root, pkg, ver string) {
		d := filepath.Join(root, pkg, ver, "usr", "bin")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, pkg), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeGen(1, `{"keepme":{"version":"1"},"olddep":{"version":"2"}}`)
	writeGen(2, `{"keepme":{"version":"1"}}`)
	mkEntry(store, "keepme", "1")    // referenced → kept
	mkEntry(store, "keepme", "0")    // older version, unreferenced → collected
	mkEntry(store, "olddep", "2")    // referenced by gen 1 → kept
	mkEntry(store, "orphan", "9")    // ephemeral shell leftover → collected
	mkEntry(store, "orphanpkg", "3") // sole version → pkg dir dropped too

	if err := gcUserStore(genRoot, store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store, "keepme", "1")); err != nil {
		t.Errorf("referenced entry gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store, "olddep", "2")); err != nil {
		t.Errorf("referenced entry gone: %v", err)
	}
	for _, gone := range []string{"keepme/0", "orphan/9", "orphanpkg"} {
		if _, err := os.Stat(filepath.Join(store, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Errorf("%s not collected: %v", gone, err)
		}
	}

	// unreadable surviving stamp: whole GC skipped, fail-closed
	writeGen(3, "{broken")
	mkEntry(store, "fresh", "1")
	if err := gcUserStore(genRoot, store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store, "fresh", "1")); err != nil {
		t.Errorf("GC must skip entirely on a corrupt stamp: %v", err)
	}

	// zero generations: nothing to base a decision on → skip, store intact
	genRoot2 := filepath.Join(t.TempDir(), "gen")
	store2 := filepath.Join(t.TempDir(), "store")
	mkEntry(store2, "x", "1")
	if err := gcUserStore(genRoot2, store2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store2, "x", "1")); err != nil {
		t.Errorf("GC with no generations must not wipe the store: %v", err)
	}
}

func TestRunUserSettings(t *testing.T) {
	// happy path: argv success runs silently
	if err := runUserSettings([]userSetting{
		{Writer: "git", Argv: []string{"true"}},
	}); err != nil {
		t.Fatalf("successful action must not error: %v", err)
	}
	// tolerant action fails: SKIP line, apply continues (missing schema,
	// headless box, no git — all normal for the same shared config)
	if err := runUserSettings([]userSetting{
		{Writer: "dconf", Argv: []string{"false"}, Tolerant: true},
		{Writer: "git", Argv: []string{"true"}},
	}); err != nil {
		t.Fatalf("tolerant failure must SKIP and continue: %v", err)
	}
	// non-tolerant failure stops the apply
	if err := runUserSettings([]userSetting{
		{Writer: "git", Argv: []string{"false"}},
	}); err == nil {
		t.Fatal("non-tolerant failure must error")
	}
	// handler-emitted argv must be non-empty; defense against a broken handler
	if err := runUserSettings([]userSetting{{Writer: "x", Argv: nil}}); err == nil {
		t.Fatal("empty argv must error")
	}
	// the argv vector is exec'd, never run through a shell: a payload that
	// breaks shell quoting must survive as a single literal argument
	dir := t.TempDir()
	weird := `safe'; touch pwned'`
	if err := runUserSettings([]userSetting{{Writer: "t", Argv: []string{
		"touch", filepath.Join(dir, weird),
	}}}); err != nil {
		t.Fatalf("argv exec failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, weird)); err != nil {
		t.Errorf("argv element was not executed literally: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); !os.IsNotExist(err) {
		t.Error("settings argv reached a shell — must be exec-only")
	}
}

// fetch (#fetch): declared repos materialize under ~/.kodos/fetch before
// file staging. First clone failure is fatal (link entries could not stage);
// refreshing an existing clone is tolerant, an offline apply keeps the last
// fetched content.
func TestUserFetchGit(t *testing.T) {
	src := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main", src)
	run("-C", src, "config", "user.email", "t@example.com")
	run("-C", src, "config", "user.name", "tester")
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("one\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("-C", src, "add", "f.txt")
	run("-C", src, "commit", "-q", "-m", "one")

	home := t.TempDir()
	fetches := map[string]userFetch{"dotconfig": {Type: "git", URL: "file://" + src, Ref: "main"}}
	if err := resolveUserFetches(home, fetches); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(home, ".kodos", "fetch", "dotconfig", "f.txt"))
	if err != nil || string(got) != "one\n" {
		t.Fatalf("clone content = %q, err %v", got, err)
	}

	// re-apply with an upstream change: the existing clone refreshes
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("two\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("-C", src, "commit", "-q", "-am", "two")
	if err := resolveUserFetches(home, fetches); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(home, ".kodos", "fetch", "dotconfig", "f.txt")); err != nil || string(got) != "two\n" {
		t.Fatalf("after refresh content = %q, err %v", got, err)
	}

	// broken remote over an existing clone: tolerant, old content survives
	if err := resolveUserFetches(home, map[string]userFetch{
		"dotconfig": {Type: "git", URL: "file:///nonexistent-repo", Ref: "main"},
	}); err != nil {
		t.Fatalf("offline refresh must not fail the apply: %v", err)
	}

	// first-clone failure is honestly fatal
	if err := resolveUserFetches(home, map[string]userFetch{
		"gone": {Type: "git", URL: "file:///nonexistent-repo"},
	}); err == nil {
		t.Fatal("first clone failure must fail the apply")
	}
}

// link entries stage as symlinks INSIDE the generation (the farm link then
// chains through), and fetch: src entries are read from the fetch tree at
// staging time (userconf.lua deliberately leaves them unresolved).
func TestStageUserFilesLinkAndFetchSrc(t *testing.T) {
	home := t.TempDir()
	fetchRoot := filepath.Join(home, ".kodos", "fetch")
	if err := os.MkdirAll(filepath.Join(fetchRoot, "repo", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(fetchRoot, "repo", "sub")
	if err := os.WriteFile(filepath.Join(target, "file"), []byte("fetched\n"), 0644); err != nil {
		t.Fatal(err)
	}

	rels, err := stageUserFiles(map[string]userFile{
		"tree":  {Path: ".config/nvim", Link: "fetch:repo/sub"},
		"link":  {Path: ".link", Link: "fetch:repo/sub/file"},
		"copy":  {Path: ".copy", Src: "fetch:repo/sub/file"},
		"plain": {Path: ".plain", Content: "hi"},
	}, home, home)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rels, ",") != ".config/nvim,.copy,.link,.plain" {
		t.Fatalf("rels = %v", rels)
	}
	genHome := filepath.Join(home, "home")
	fi, err := os.Lstat(filepath.Join(genHome, ".config", "nvim"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("tree link entry is not a symlink: %v %v", fi, err)
	}
	if tgt, _ := os.Readlink(filepath.Join(genHome, ".config", "nvim")); tgt != target {
		t.Errorf("tree link target = %q, want %q", tgt, target)
	}
	for _, rel := range []string{".link", ".copy"} {
		if b, err := os.ReadFile(filepath.Join(genHome, rel)); err != nil || string(b) != "fetched\n" {
			t.Errorf("%s through chain: %q, err %v", rel, b, err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(genHome, ".copy")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("fetch: src entry must stage as a real file: %v %v", fi, err)
	}

	cases := map[string]map[string]userFile{
		"missing target":      {".x": {Path: ".x", Link: "fetch:repo/nope"}},
		"escaping target":     {".x": {Path: ".x", Link: "fetch:repo/../../escape"}},
		"non-fetch link":      {".x": {Path: ".x", Link: "/absolute/target"}},
		"non-fetch fetch-src": {".x": {Path: ".x", Src: "fetch-nope/x"}},
	}
	for label, files := range cases {
		dir := t.TempDir()
		if _, err := stageUserFiles(files, dir, home); err == nil {
			t.Errorf("%s must be rejected", label)
		}
	}

	dir := t.TempDir()
	if _, err := stageUserFiles(map[string]userFile{
		"a": {Path: ".p", Content: "1"}, "b": {Path: ".p", Content: "2"},
	}, dir, home); err == nil {
		t.Error("two entries claiming the same path must error")
	}
}

// #47: file-writing settings (rc files, ssh config) — whole-content writes
// at HOME-relative paths, mode enforced even over a pre-existing file.
func TestRunUserSettingsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"),
		[]byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runUserSettings([]userSetting{
		{Writer: "ssh", Path: ".ssh/config", Content: "Host x\n", Mode: "0600"},
		{Writer: "zsh", Path: ".zshrc", Content: "export A=1\n"},
	})
	if err != nil {
		t.Fatalf("runUserSettings: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if err != nil || string(got) != "Host x\n" {
		t.Errorf("ssh config: %q err %v", got, err)
	}
	if fi, err := os.Stat(filepath.Join(home, ".ssh", "config")); err != nil ||
		fi.Mode().Perm() != 0o600 {
		t.Errorf("ssh config mode: %v err %v", fi.Mode(), err)
	}
	if _, err := os.ReadFile(filepath.Join(home, ".zshrc")); err != nil {
		t.Errorf("zshrc missing: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(home, ".zshrc")); err != nil ||
		fi.Mode().Perm() != 0o644 {
		t.Errorf("default mode: %v err %v", fi.Mode(), err)
	}
	// path escapes stay out
	for _, bad := range []string{"../evil", "/etc/passwd"} {
		if err := runUserSettings([]userSetting{
			{Writer: "x", Path: bad, Content: "pwn"},
		}); err == nil {
			t.Errorf("path %q must be rejected", bad)
		}
	}
}

// #105: user-profile artifacts pin into the farm like any package.
func TestUserApplyArtifactFarmLink(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	stage := t.TempDir()
	apks := []string{writeApkFixture(t, stage, "dummy", "1.0-r0", "usr/bin/dummy-hello")}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			http.ServeFile(w, r, filepath.Join(stage, filepath.Base(r.URL.Path)))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	// artifact source: a real binary file the profile vouches for
	srcDir := t.TempDir()
	toolBytes := []byte("#!/bin/sh\necho mytool\n")
	sum := sha256.Sum256(toolBytes)
	sha := hex.EncodeToString(sum[:])
	toolSrc := filepath.Join(srcDir, "mytool")
	if err := os.WriteFile(toolSrc, toolBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {}, users = { %s = { name = %q, group = "users" } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	userPath := filepath.Join(t.TempDir(), "config.lua")
	userLua := fmt.Sprintf(`return {
  packages = { { repo = "base", name = "dummy" } },
  artifacts = { { name = "mytool", src = %q, sha256 = %q } },
}`, toolSrc, sha)
	if err := os.WriteFile(userPath, []byte(userLua), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	ver := "sha-" + sha[:12]
	if !strings.Contains(out, "pin mytool "+ver+" [artifact]") {
		t.Errorf("badged artifact pin line missing:\n%s", out)
	}

	userStore := filepath.Join(home, ".cache", "kodos", "store")
	storeFile := filepath.Join(userStore, "mytool", ver, "usr", "bin", "mytool")
	b, err := os.ReadFile(storeFile)
	if err != nil || string(b) != string(toolBytes) {
		t.Fatalf("artifact not staged in user store: %v", err)
	}

	genDir := filepath.Join(home, ".kodos", "generation", "0")
	stampRaw, err := os.ReadFile(filepath.Join(genDir, "generation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stamp metadata
	if err := json.Unmarshal(stampRaw, &stamp); err != nil {
		t.Fatal(err)
	}
	pin, ok := stamp.Packages["mytool"]
	if !ok || pin.Repo != "artifact" || pin.Checksum != sha || pin.Version != ver {
		t.Errorf("stamp artifact pin = %+v (ok=%v)", pin, ok)
	}

	// farm: ~/.local/usr/bin/mytool resolves and is a hardlink into the store
	farm := filepath.Join(home, ".local", "usr", "bin", "mytool")
	if b, err := os.ReadFile(farm); err != nil || string(b) != string(toolBytes) {
		t.Errorf("farm artifact missing: %v", err)
	}
	fi, err := os.Stat(farm)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("farm artifact not executable: %v", fi.Mode())
	}
	si, err := os.Stat(storeFile)
	if err == nil && !os.SameFile(fi, si) {
		t.Error("farm artifact is not a hardlink into the user store entry")
	}
}

// artifact name colliding with a profile package name is refused before any fetch
func TestUserApplyArtifactCollision(t *testing.T) {
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	stage := t.TempDir()
	apks := []string{writeApkFixture(t, stage, "dummy", "1.0-r0", "usr/bin/dummy-hello")}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			http.ServeFile(w, r, filepath.Join(stage, filepath.Base(r.URL.Path)))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {}, users = { %s = { name = %q, group = "users" } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })

	userPath := filepath.Join(t.TempDir(), "config.lua")
	userLua := fmt.Sprintf(`return {
  packages = { { repo = "base", name = "dummy" } },
  artifacts = { { name = "dummy", src = "/nonexistent/dummy", sha256 = %q } },
}`, strings.Repeat("ab", 32))
	if err := os.WriteFile(userPath, []byte(userLua), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runUserApplyProc(t, "-config", userPath)
	if err == nil {
		t.Fatalf("colliding artifact must abort apply, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "collides with a package name") {
		t.Errorf("collision error not surfaced in apply error: %v", err)
	}
	if strings.Contains(out, "fetch 1/1") {
		t.Errorf("apply fetched despite collision:\n%s", out)
	}
}

// #104 e2e harness: the #105 farm setup (dummy apk mirror + offline apk tools),
// with an extra handler for release asset paths. Returns HOME and output.
func userApplyArtifactHarness(t *testing.T, extra func(w http.ResponseWriter, r *http.Request) bool) (home, srvURL string) {
	t.Helper()
	apkTools, err := filepath.Abs(filepath.Join("..", "vm", "apk-tools-static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(apkTools); err != nil {
		t.Skipf("offline apk tool unavailable: %v", err)
	}
	t.Setenv("KODOS_APK", apkTools)

	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")

	stage := t.TempDir()
	apks := []string{writeApkFixture(t, stage, "dummy", "1.0-r0", "usr/bin/dummy-hello")}
	runApkIndex(t, apkTools, filepath.Join(stage, "APKINDEX.tar.gz"), apks)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/main/") {
			http.ServeFile(w, r, filepath.Join(stage, filepath.Base(r.URL.Path)))
			return
		}
		if extra != nil && extra(w, r) {
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	sysCfg := filepath.Join(t.TempDir(), "config.lua")
	login := os.Getenv("USER")
	if login == "" {
		login = filepath.Base(home)
	}
	sysLua := fmt.Sprintf(`return { repos = { base = { type = "apk", mirror = %q, branches = { "main" } } }, system = { host_name = "test", locale = { default = "en_US.UTF-8" } }, boot = { bootloader = { type = "grub", efi = true, timeout = 10 } }, storage = { devices = { unused = { device = "/dev/null", type = "gpt", partitions = { { name = "u", size = "1G", type = "8300", filesystem = "ext4" } } } } }, generations = { storage = "store", root = "/kod" }, packages = {}, users = { %s = { name = %q, group = "users" } } }`, srv.URL+"/v3.24", login, login)
	if err := os.WriteFile(sysCfg, []byte(sysLua), 0o600); err != nil {
		t.Fatal(err)
	}
	old := userSystemConfigPath
	userSystemConfigPath = sysCfg
	t.Cleanup(func() { userSystemConfigPath = old })
	return home, srv.URL
}

// #104: a local .tar.gz artifact src extracts into the farm.
func TestUserApplyArtifactTarGZ(t *testing.T) {
	home, _ := userApplyArtifactHarness(t, nil)

	archive := makeTarGZ(t, t.TempDir(), map[string]string{"mytool": "#!/bin/sh\necho mytool\n"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archiveBytes)
	sha := hex.EncodeToString(sum[:])

	userPath := filepath.Join(t.TempDir(), "config.lua")
	userLua := fmt.Sprintf(`return { packages = { { repo = "base", name = "dummy" } }, artifacts = { { name = "mytool", src = %q, sha256 = %q } } }`, archive, sha)
	if err := os.WriteFile(userPath, []byte(userLua), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	ver := "sha-" + sha[:12]
	if !strings.Contains(out, "pin mytool "+ver+" [artifact]") {
		t.Errorf("badged artifact pin line missing:\n%s", out)
	}
	storeFile := filepath.Join(home, ".cache", "kodos", "store", "mytool", ver, "usr", "bin", "mytool")
	b, err := os.ReadFile(storeFile)
	if err != nil || string(b) != "#!/bin/sh\necho mytool\n" {
		t.Fatalf("store entry wrong: %v", err)
	}
	farm := filepath.Join(home, ".local", "usr", "bin", "mytool")
	if b, err := os.ReadFile(farm); err != nil || string(b) != "#!/bin/sh\necho mytool\n" {
		t.Errorf("farm artifact wrong: %v", err)
	}
	fi, err := os.Stat(farm)
	if err != nil {
		t.Fatal(err)
	}
	if si, err := os.Stat(storeFile); err == nil && !os.SameFile(fi, si) {
		t.Error("farm artifact is not a hardlink into the user store entry")
	}
}

// #104: a release stanza fetches through the seams and pins badged [github].
func TestUserApplyArtifactRelease(t *testing.T) {
	archive := makeTarGZ(t, t.TempDir(), map[string]string{"mytool": "#!/bin/sh\necho mytool\n"})
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archiveBytes)
	sha := hex.EncodeToString(sum[:])

	home, srvURL := userApplyArtifactHarness(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/o/r/releases/download/v1.2.3/mytool_linux.tar.gz" {
			w.Write(archiveBytes)
			return true
		}
		return false
	})
	t.Setenv("KODOS_GITHUB_BASE", srvURL)
	t.Setenv("KODOS_GITHUB_API", srvURL)

	userPath := filepath.Join(t.TempDir(), "config.lua")
	userLua := fmt.Sprintf(`return { packages = { { repo = "base", name = "dummy" } }, artifacts = { { name = "mytool", sha256 = %q, git = { repo = "github:o/r", tag = "v1.2.3", asset = "mytool_linux.tar.gz" } } } }`, sha)
	if err := os.WriteFile(userPath, []byte(userLua), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runUserApplyProc(t, "-config", userPath)
	if err != nil {
		t.Fatalf("user apply failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "pin mytool v1.2.3 [github]") {
		t.Errorf("badged github pin line missing:\n%s", out)
	}
	farm := filepath.Join(home, ".local", "usr", "bin", "mytool")
	if b, err := os.ReadFile(farm); err != nil || string(b) != "#!/bin/sh\necho mytool\n" {
		t.Errorf("farm artifact wrong: %v", err)
	}
	stampRaw, err := os.ReadFile(filepath.Join(home, ".kodos", "generation", "0", "generation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stamp metadata
	if err := json.Unmarshal(stampRaw, &stamp); err != nil {
		t.Fatal(err)
	}
	pin, ok := stamp.Packages["mytool"]
	if !ok || pin.Repo != "github" || pin.Version != "v1.2.3" || pin.Checksum != sha {
		t.Errorf("stamp release pin = %+v (ok=%v)", pin, ok)
	}
}
