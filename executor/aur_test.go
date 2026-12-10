package main

import (
	"path/filepath"
	"testing"
)

func TestAurPkgInfo(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "visual-studio-code-bin-1.105.0-1-x86_64.pkg.tar.zst")
	writeTzstArtifact(t, art, tzstMember{".PKGINFO", 0o644,
		"pkgname = visual-studio-code-bin\npkgver = 1.105.0-1\narch = x86_64\npackager = kodos\n"})
	name, ver, arch, err := aurPkgInfo(art)
	if err != nil {
		t.Fatal(err)
	}
	if name != "visual-studio-code-bin" || ver != "1.105.0-1" || arch != "x86_64" {
		t.Fatalf("got %q %q %q", name, ver, arch)
	}
}

// Bootstrap install: a scratch root without /bin/sh must defer (warn + nil),
// not fail the stream — user AUR builds on the first user apply.
func TestAurBootstrapDefer(t *testing.T) {
	e := &executor{meta: &metadata{Distro: "arch"}, s: &system{chroot: t.TempDir()}}
	act := map[string]any{
		"names":  []any{"quickemu"},
		"users":  map[string]any{"quickemu": "abuss"},
		"helper": "yay",
	}
	if err := e.installAurPackages(act); err != nil {
		t.Fatalf("bootstrap defer must warn-and-continue, got: %v", err)
	}
}

func TestAurNeedsBuild(t *testing.T) {
	static := "pkgver=1.105.0\npkgrel=1\n"
	if aurNeedsBuild(static, "1.105.0-1") {
		t.Fatal("static PKGBUILD at stored version must skip the rebuild")
	}
	if !aurNeedsBuild(static, "1.104.2-1") {
		t.Fatal("version bump must rebuild")
	}
	if !aurNeedsBuild(static, "") {
		t.Fatal("nothing stored must build")
	}
	dynamic := "pkgver() { git describe ... }\npkgver=x\npkgrel=1\n"
	if !aurNeedsBuild(dynamic, "x-1") {
		t.Fatal("pkgver() (VCS) functions defeat the grep: must always rebuild")
	}
}
