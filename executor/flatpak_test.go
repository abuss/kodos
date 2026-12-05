package main

import (
	"testing"
)

// Bootstrap install (chroot != "/"): flatpak ops run in a scratch root whose
// network story is unreliable (chroot-side DNS died even with the seeded
// resolv.conf, field round 2026-12-05). Remotes/apps are converging STATE,
// so any op failure must warn-and-defer (nil), never kill the stream before
// install_bootloader — the post-boot `kodos apply` converges them.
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

// Live system (chroot "/"): there is no later apply to converge against, so
// flatpak failures stay fatal. The op runs for real here and fails (no
// flatpak on this test host / no chroot permission), which is what we assert.
func TestFlatpakLiveRootFailureIsFatal(t *testing.T) {
	e := &executor{meta: &metadata{Distro: "arch"}, s: &system{chroot: "/"}}
	if err := e.configureFlatpakRemote(map[string]any{
		"name": "flathub",
		"url":  "https://dl.flathub.org/repo/flathub.flatpakrepo",
	}); err == nil {
		t.Fatal("live-root flatpak failure must stay fatal")
	}
}
