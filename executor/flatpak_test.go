package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Bootstrap install: the scratch root has no /etc/resolv.conf until the
// target is a live system, so chroot-side flatpak DNS is dead and both ops
// must defer (warn + nil) instead of failing the stream — the post-boot
// `kodos apply` converges remotes and apps.
func TestFlatpakBootstrapDefer(t *testing.T) {
	e := &executor{meta: &metadata{Distro: "arch"}, s: &system{chroot: t.TempDir()}}
	if err := e.configureFlatpakRemote(map[string]any{
		"name": "flathub",
		"url":  "https://dl.flathub.org/repo/flathub.flatpakrepo",
	}); err != nil {
		t.Fatalf("bootstrap defer must warn-and-continue, got: %v", err)
	}
	if err := e.installFlatpak(map[string]any{
		"ids": []any{"io.freetubeapp.FreeTube"},
	}); err != nil {
		t.Fatalf("bootstrap defer must warn-and-continue, got: %v", err)
	}
}

// With a resolv.conf (live system / in-place apply) the guard must NOT
// swallow the op: the chroot attempt runs and fails (no flatpak in a temp
// root), which is what we assert — deferral stays bootstrap-only.
func TestFlatpakNoDeferWithResolv(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "resolv.conf"), []byte("nameserver 127.0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &executor{meta: &metadata{Distro: "arch"}, s: &system{chroot: root}}
	if err := e.configureFlatpakRemote(map[string]any{
		"name": "flathub",
		"url":  "https://dl.flathub.org/repo/flathub.flatpakrepo",
	}); err == nil {
		t.Fatal("resolv.conf present must not defer: chroot op must run and fail")
	}
}
