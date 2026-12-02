package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	got := shellBinDirs("/kod/store", []string{"b", "a"},
		map[string]string{"a": "1-1", "b": "2-2"})
	want := "/kod/store/b/2-2/usr/bin:/kod/store/a/1-1/usr/bin"
	if s := strings.Join(got, ":"); s != want {
		t.Errorf("shellBinDirs = %s; want %s", s, want)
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
