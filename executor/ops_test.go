package main

// ops_test.go — the copy_tree self-copy guard (ops.go): the guest's own config
// declares repositories.kodos.src = "/kod/repo", i.e. the SAME directory
// the mapped dst resolves to, so every in-guest `kodos apply` walks straight
// into it. Walking a tree onto itself must be a no-op, and a genuine copy must
// still land (dirs 0755, files 0644).
import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// create_user must reconcile GECOS (passwd col 5, the login-screen display
// name) on an EXISTING account: a user first created by a placeholder config
// ("Install user" from the install media) keeps that name forever otherwise.
// --force-wipe must find nothing stale afterwards: tailZeroSeekSectors is the
// dd seek that zeroes the final 8 MiB (16384 x 512B) of a disk, where the
// backup GPT copies hide. A disk smaller than the zeroed window gets false
// (the head zero already covers it).
func TestTailZeroSeekSectors(t *testing.T) {
	if s, ok := tailZeroSeekSectors(118407778); !ok || s != 118391394 {
		t.Fatalf("60GB-class disk: got seek %d ok=%v", s, ok)
	}
	if _, ok := tailZeroSeekSectors(16384); ok {
		t.Fatal("disk <= 8MiB needs no separate tail zero")
	}
}

func TestCheckGenRunnableRejectsEscapingUsrmergeLinks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root, gen string)
	}{
		{
			name: "cycle",
			setup: func(t *testing.T, root, gen string) {
				if err := os.MkdirAll(filepath.Join(gen, "sbin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("init", filepath.Join(gen, "sbin/init")); err != nil {
					t.Fatal(err)
				}
				write := func(path string) {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				write(filepath.Join(gen, "bin/sh"))
			},
		},
		{
			name: "escape",
			setup: func(t *testing.T, root, gen string) {
				for _, path := range []string{filepath.Join(gen, "sbin/init"), filepath.Join(root, "outside/usr/bin/sh")} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("../outside/usr/bin", filepath.Join(gen, "bin")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "intermediate escape",
			setup: func(t *testing.T, root, gen string) {
				outside := filepath.Join(root, "outside/usr")
				for _, path := range []string{filepath.Join(gen, "sbin/init"), filepath.Join(outside, "bin/sh")} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("usr/bin", filepath.Join(gen, "bin")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(gen, "usr")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "missing before dotdot",
			setup: func(t *testing.T, root, gen string) {
				for _, path := range []string{filepath.Join(gen, "sbin/init"), filepath.Join(gen, "usr/bin/sh")} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("missing/../usr/bin", filepath.Join(gen, "bin")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "file before dotdot",
			setup: func(t *testing.T, root, gen string) {
				for _, path := range []string{filepath.Join(gen, "sbin/init"), filepath.Join(gen, "usr/bin/sh"), filepath.Join(gen, "plain")} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("plain/../usr/bin", filepath.Join(gen, "bin")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "trailing slash on file",
			setup: func(t *testing.T, root, gen string) {
				for _, path := range []string{filepath.Join(gen, "sbin/target"), filepath.Join(gen, "bin/sh")} {
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("ok"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("target/", filepath.Join(gen, "sbin/init")); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			gen := filepath.Join(root, "generation")
			if err := os.MkdirAll(gen, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, root, gen)
			if err := checkGenRunnable(gen, 0, "deb"); err == nil {
				t.Fatal("escaping or cyclic usrmerge link accepted as runnable")
			}
		})
	}
}

// load_kernel_modules must write the AUTHORITATIVE list: a module removed
// from the config must disappear from the machine (jetKVM sr_mod stall).
func TestLoadKernelModulesAuthoritative(t *testing.T) {
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}} // meta nil: alpine /etc/modules path
	if err := e.loadKernelModules(map[string]any{
		"modules": []any{"xhci_pci", "sr_mod"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.loadKernelModules(map[string]any{"modules": []any{"xhci_pci"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc/modules"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "xhci_pci\n" {
		t.Fatalf("authoritative list must drop sr_mod, got %q", b)
	}
}

func TestPasswdNeedsNameGecos(t *testing.T) {
	if !passwdNeedsName("abuss:x:1000:100:Install user:/home/abuss:/bin/bash", "Antal Buss") {
		t.Fatal("placeholder GECOS must trigger a name sync")
	}
	if passwdNeedsName("abuss:x:1000:100:Antal Buss:/home/abuss:/bin/bash", "Antal Buss") {
		t.Fatal("matching GECOS must not re-run usermod")
	}
	if passwdNeedsName("", "Antal Buss") || passwdNeedsName("abuss:x:1000", "Antal Buss") {
		t.Fatal("missing or malformed entry must not sync")
	}
}

// create_user must also reconcile the login shell (#88): useradd -s only
// applies at first creation, so a config shell change on an existing
// account never converges on its own.
func TestPasswdNeedsShellSync(t *testing.T) {
	if !passwdNeedsShell("abuss:x:1000:100:Antal Buss:/home/abuss:/usr/bin/bash", "/usr/bin/zsh") {
		t.Fatal("differing shell must trigger a shell sync")
	}
	if passwdNeedsShell("abuss:x:1000:100:Antal Buss:/home/abuss:/usr/bin/zsh", "/usr/bin/zsh") {
		t.Fatal("matching shell must not re-run usermod")
	}
	if passwdNeedsShell("abuss:x:1000", "/usr/bin/zsh") || passwdNeedsShell("", "/usr/bin/zsh") {
		t.Fatal("missing or malformed entry must not sync")
	}
}

// pam_shells (/etc/pam.d/system-login, enforced by the COSMIC greeter)
// rejects logins whose shell is not in /etc/shells. kodos runs no ALPM
// scriptlets, so zsh's own hook never registers it: create_user must
// (#88).
func TestEnsureShellRegistered(t *testing.T) {
	base := "/bin/sh\n/bin/bash\n"
	out, changed := ensureShellRegistered(base, "/usr/bin/zsh")
	if !changed || out != base+"/usr/bin/zsh\n" {
		t.Fatalf("missing shell must append it, got %q changed=%v", out, changed)
	}
	if out2, changed2 := ensureShellRegistered(out, "/usr/bin/zsh"); changed2 || out2 != out {
		t.Fatalf("registered shell must be a no-op, got %q changed=%v", out2, changed2)
	}
	out3, changed3 := ensureShellRegistered("/bin/sh", "/usr/bin/zsh")
	if !changed3 || out3 != "/bin/sh\n/usr/bin/zsh\n" {
		t.Fatalf("no trailing newline must not glue lines, got %q changed=%v", out3, changed3)
	}
	if out4, changed4 := ensureShellRegistered("", "/usr/bin/zsh"); !changed4 || out4 != "/usr/bin/zsh\n" {
		t.Fatalf("empty/missing /etc/shells must become the single entry, got %q changed=%v", out4, changed4)
	}
}

func TestCopyTreeSelfCopySkip(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(src, "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "x86_64", "kodos-test-fixture.apk"), []byte("apk"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &executor{s: &system{chroot: root}}

	if err := e.copyTree(map[string]any{
		"op": "copy_tree", "name": "kodos", "src": src, "dst": "/repo",
	}); err != nil {
		t.Fatalf("src == mapped dst must skip, got: %v", err)
	}

	if err := e.copyTree(map[string]any{
		"op": "copy_tree", "name": "kodos", "src": src, "dst": "/kod/repo",
	}); err != nil {
		t.Fatalf("copy to a different dst: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "kod/repo/x86_64/kodos-test-fixture.apk"))
	if err != nil || string(b) != "apk" {
		t.Fatalf("copied content missing/wrong: %q %v", string(b), err)
	}
}

// paste round 2 (2026-11-14): a REAL installed root ships top-level dirs as
// chroot-rooted symlinks into /kod/generation/... (e.g. <chroot>/var ->
// /kod/generation/current/var, meaningful only under the chroot). copy_tree
// must resolve such links (like every other target-root-touching op does via
// s.chrootResolve) — a raw Join dies at MkdirAll with "file exists".
func TestCopyTreeChrootRootedSymlinkDst(t *testing.T) {
	root := t.TempDir()
	realVar := filepath.Join(root, "kod/generation/current/var")
	if err := os.MkdirAll(realVar, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/kod/generation/current/var", filepath.Join(root, "var")); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "hostrepo")
	if err := os.MkdirAll(filepath.Join(src, "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "x86_64", "kodos-test-fixture.apk"), []byte("apk"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &executor{s: &system{chroot: root}}
	if err := e.copyTree(map[string]any{
		"op": "copy_tree", "name": "kodos", "src": src, "dst": "/var/repo",
	}); err != nil {
		t.Fatalf("copy under a symlinked top dir: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(realVar, "repo/x86_64/kodos-test-fixture.apk"))
	if err != nil || string(b) != "apk" {
		t.Fatalf("content missing at the link's real target: %q %v", string(b), err)
	}
	if fi, err := os.Lstat(filepath.Join(root, "var")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("<chroot>/var must still be the symlink, not a materialized dir: %v %v", fi, err)
	}
}

// the config `files` mode must reach the file even when the file already
// exists with another mode (os.WriteFile alone would keep the old one)
func TestWriteFileExplicitMode(t *testing.T) {
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}}
	p := filepath.Join(root, "etc/kodos/secrets.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.writeFile(map[string]any{
		"op": "write_file", "path": "/etc/kodos/secrets.json",
		"content": "{}", "mode": "0600",
	}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", fi.Mode().Perm())
	}
	if err := e.writeFile(map[string]any{
		"op": "write_file", "path": "/etc/kodos/secrets.json",
		"content": "{}", "mode": "rwxr",
	}); err == nil {
		t.Fatal("non-octal mode must be a hard error, not a silent default")
	}
}

// config `files` entries may carry src = <file>; the generator ships the
// bytes base64-encoded (the IR JSON transport is text-only: Go's JSON
// decoder replaces invalid UTF-8 with U+FFFD). The executor must decode
// before writing, and refuse malformed base64 loudly.
func TestWriteFileBase64(t *testing.T) {
	root := t.TempDir()
	e := &executor{s: &system{chroot: root}}
	if err := e.writeFile(map[string]any{
		"op": "write_file", "path": "/usr/share/blob",
		"content": "AQL/", "encoding": "base64",
	}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "usr/share/blob"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "\x01\x02\xff" {
		t.Fatalf("content = %q, want bytes 01 02 ff", b)
	}
	if err := e.writeFile(map[string]any{
		"op": "write_file", "path": "/usr/share/bad",
		"content": "!!!", "encoding": "base64",
	}); err == nil {
		t.Fatal("invalid base64 must be a hard error, not a silent write")
	}
}

// Real bare-metal round (2026-11-16): a disk with a STALE SWAP signature on
// the partition config wants as ext4 (left by a crashed/partial run or an
// accidental mkswap) made format "succeed" via repairFS(no-op for swap), and
// the later mount died on "unknown filesystem type 'swap'". A swap signature
// is not user data: formatting must self-heal it. A REAL filesystem — even a
// foreign one — stays protected. Mirror rule for swap: mkswap must refuse to
// silently destroy a real fs sitting on the swap-designated partition.
func TestStaleSwapVsRealFS(t *testing.T) {
	if existingBlocksFormat("swap", "ext4") || existingBlocksFormat("swap", "vfat") {
		t.Fatal("stale swap signature must not block mkfs on an fs-designated partition")
	}
	if !existingBlocksFormat("ext4", "ext4") || !existingBlocksFormat("ntfs", "ext4") {
		t.Fatal("real filesystems must be protected (repair/reuse), foreign ones too")
	}
	if existingBlocksFormat("", "ext4") {
		t.Fatal("empty partition formats normally")
	}
	if !mkswapDestroysRealFS("ext4") || !mkswapDestroysRealFS("ntfs") {
		t.Fatal("mkswap must refuse partitions carrying a real fs")
	}
	if mkswapDestroysRealFS("swap") || mkswapDestroysRealFS("") {
		t.Fatal("swap-or-empty swap partitions are fine")
	}
}

// runPostInstalls replays arch .INSTALL scriptlets. An arch .INSTALL is a
// FUNCTION LIBRARY: sourcing it runs nothing, so archInstallDispatch appends a
// pacman-style trailer that calls pre_install/post_install with the full
// pkgver-rel as $1. The composed script is plain POSIX sh — the host /bin/sh
// runs it, no chroot needed for these.
func TestArchInstallDispatchRunsPostInstall(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	content := []byte("post_install() { echo \"$1\" > \"" + marker + "\"; }\n")
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, archInstallDispatch(content, "1:3.24.52-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", script).CombinedOutput(); err != nil {
		t.Fatalf("composed .INSTALL failed: %v: %s", err, out)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("post_install never ran: %v", err)
	}
	if strings.TrimSpace(string(got)) != "1:3.24.52-2" {
		t.Fatalf("$1 = %q, want the full pkgver-rel 1:3.24.52-2", got)
	}
}

// Only pre_install defined: the command -v guard runs it and the missing
// post_install is skipped without an error.
func TestArchInstallDispatchRunsPreInstallOnly(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	content := []byte("pre_install() { echo \"$1\" > \"" + marker + "\"; }\n")
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, archInstallDispatch(content, "2.4.0-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", script).CombinedOutput(); err != nil {
		t.Fatalf("pre_install-only .INSTALL failed: %v: %s", err, out)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("pre_install never ran: %v", err)
	}
	if strings.TrimSpace(string(got)) != "2.4.0-1" {
		t.Fatalf("$1 = %q, want 2.4.0-1", got)
	}
}

// Neither install function (e.g. only post_upgrade): the guards hold, the
// script exits 0 and writes nothing — a library that has nothing to do at
// create time must not fail the apply.
func TestArchInstallDispatchNoInstallFunctions(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	content := []byte("post_upgrade() { echo upgrade > \"" + marker + "\"; }\n")
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, archInstallDispatch(content, "1.0-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", script).CombinedOutput(); err != nil {
		t.Fatalf("no-op .INSTALL must exit 0, got: %v: %s", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("post_upgrade must not run at create time (marker err=%v)", err)
	}
}

// A real .INSTALL may start with a #!/bin/sh shebang (it stays executable in
// the store entry) and chrootExecScript execs it directly — so the original
// bytes must come through verbatim, byte for byte, shebang still line 1.
func TestArchInstallDispatchKeepsOriginalBytes(t *testing.T) {
	content := []byte("#!/bin/sh\n# real .INSTALL body\npost_install() { :; }\n")
	if out := archInstallDispatch(content, "9-9"); !bytes.HasPrefix(out, content) {
		t.Fatalf("composed script must start with the original bytes, got %q", out)
	}
}
