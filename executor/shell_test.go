package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecWithBinDirs re-runs the test binary as a child: the happy path
// ends in syscall.Exec, which replaces the process, so it can only be
// observed from outside. The child calls execWithBinDirs with a fake store
// dir on PATH and a fake binary inside it; the script's own output proves
// both the PATH prefix and that LookPath resolved into the store dir.
func TestExecWithBinDirs(t *testing.T) {
	if os.Getenv("KODOS_EXEC_CHILD") != "" {
		if err := execWithBinDirs([]string{os.Getenv("KODOS_EXEC_BINDIR")}, []string{"fakebin"}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return // unreachable: exec replaces the process
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "fakebin")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hit:$PATH\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecWithBinDirs$")
	cmd.Env = append(os.Environ(), "KODOS_EXEC_CHILD=1", "KODOS_EXEC_BINDIR="+dir, "PATH=/usr/bin")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if want := "hit:" + dir + ":/usr/bin"; strings.TrimSpace(string(out)) != want {
		t.Errorf("child output = %q; want %q", strings.TrimSpace(string(out)), want)
	}

	// in-process: a command LookPath cannot find must return an error
	// instead of exec'ing (t.Setenv restores PATH afterwards)
	t.Setenv("PATH", dir)
	if err := execWithBinDirs(nil, []string{"no-such-command-xyz"}); err == nil {
		t.Error("unknown command must return an error")
	}
}

func TestParsePkgSpec(t *testing.T) {
	for _, tc := range []struct{ in, name, ver string }{
		{"ripgrep", "ripgrep", ""},
		{"linux@7.3.6-arch1-1", "linux", "7.3.6-arch1-1"},
		{"dummy@1.0-r0", "dummy", "1.0-r0"},
	} {
		n, v, err := parsePkgSpec(tc.in)
		if err != nil || n != tc.name || v != tc.ver {
			t.Errorf("parsePkgSpec(%q) = %q, %q, %v; want %q, %q, nil",
				tc.in, n, v, err, tc.name, tc.ver)
		}
	}
	for _, bad := range []string{"", "@", "pkg@"} {
		if _, _, err := parsePkgSpec(bad); err == nil {
			t.Errorf("parsePkgSpec(%q) must fail", bad)
		}
	}
}

func TestShellBinDirs(t *testing.T) {
	// both absent: fetch targets are the user store
	got := shellBinDirs("/kod/store", "/home/u/.cache/kodos/store",
		[]string{"b", "a"}, map[string]string{"a": "1-1", "b": "2-2"})
	want := "/home/u/.cache/kodos/store/b/2-2/usr/bin:/home/u/.cache/kodos/store/a/1-1/usr/bin"
	if s := strings.Join(got, ":"); s != want {
		t.Errorf("shellBinDirs = %s; want %s", s, want)
	}
	// b present in the system store (world-readable): reused in place,
	// a still targets the user store
	sys := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sys, "b", "2-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	got = shellBinDirs(sys, "/home/u/.cache/kodos/store",
		[]string{"b", "a"}, map[string]string{"a": "1-1", "b": "2-2"})
	want = filepath.Join(sys, "b", "2-2", "usr", "bin") +
		":/home/u/.cache/kodos/store/a/1-1/usr/bin"
	if s := strings.Join(got, ":"); s != want {
		t.Errorf("shellBinDirs (system hit) = %s; want %s", s, want)
	}
}

func TestShellStorePath(t *testing.T) {
	// root stays on the system store
	if got := shellStorePath(0, "", "", "/root"); got != "/kod/store" {
		t.Errorf("root store = %s; want /kod/store", got)
	}
	// plain user: XDG cache wins when set
	if got := shellStorePath(1000, "", "/data/cache", "/home/u"); got != "/data/cache/kodos/store" {
		t.Errorf("XDG store = %s", got)
	}
	// ...else ~/.cache
	if got := shellStorePath(1000, "", "", "/home/u"); got != "/home/u/.cache/kodos/store" {
		t.Errorf("fallback store = %s", got)
	}
	// -store flag overrides everything
	if got := shellStorePath(0, "/tmp/s", "", "/home/u"); got != "/tmp/s" {
		t.Errorf("flag store = %s", got)
	}
}

func TestCurrentManifest(t *testing.T) {
	root := t.TempDir()
	// fresh machine: no alias, no manifest, no error
	man, err := currentManifest(root)
	if err != nil || man != nil {
		t.Fatalf("no generations yet: got %v, %v; want nil, nil", man, err)
	}
	// generation 7 stamped, current alias in create_generation's form
	gd := filepath.Join(root, "kod", "generation", "7")
	if err := os.MkdirAll(gd, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"schema_version":1,"generation":7,"distro":"alpine",` +
		`"packages":{"ripgrep":{"version":"14.1.0-r0","checksum":"x"}},"kernel_args":[]}`
	if err := os.WriteFile(filepath.Join(gd, "generation.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/kod/generation/7", filepath.Join(root, "kod", "generation", "current")); err != nil {
		t.Fatal(err)
	}
	man, err = currentManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if man.Packages["ripgrep"].Version != "14.1.0-r0" {
		t.Errorf("manifest pin = %q; want 14.1.0-r0", man.Packages["ripgrep"].Version)
	}
	if man.Packages["nope"].Version != "" {
		t.Error("floating name must stay absent from the manifest map")
	}
}
