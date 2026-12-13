package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Bootstrap gap (NanoVM field round 2026-11-16): the action stream's
// write_file ops land in the LIVE root's /etc before any generation
// exists, but seedEtc only recognized "local edits" via a previous
// generation's etc_store. Result: package-shipped conffiles were seeded
// verbatim, silently dropping e.g. the /etc/mkinitfs/mkinitfs.conf
// feature trim — gen0's chrooted mkinitfs then saw Alpine's stock `kms`
// feature and built a 180MB initramfs minimal UEFI firmwares refuse.
func TestSeedEtcBootstrapKeepsStreamEdits(t *testing.T) {
	root := t.TempDir()
	pkgEtc := filepath.Join(root, "kod/store/base/1.0/etc/mkinitfs")
	if err := os.MkdirAll(pkgEtc, 0o755); err != nil {
		t.Fatal(err)
	}
	pristine := "features=\"ata base kms\"\n"
	edited := "features=\"ata base\"\n"
	if err := os.WriteFile(filepath.Join(pkgEtc, "mkinitfs.conf"), []byte(pristine), 0o644); err != nil {
		t.Fatal(err)
	}
	liveEtc := filepath.Join(root, "etc/mkinitfs")
	if err := os.MkdirAll(liveEtc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveEtc, "mkinitfs.conf"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &system{chroot: root}
	gen := filepath.Join(root, "kod/generation/0")
	if err := s.seedEtc(gen, map[string]string{"base": "1.0"}, ""); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"etc_store/mkinitfs/mkinitfs.conf", "etc/mkinitfs/mkinitfs.conf"} {
		b, err := os.ReadFile(filepath.Join(gen, p))
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if string(b) != edited {
			t.Errorf("%s = %q, want the stream edit %q", p, string(b), edited)
		}
	}
	b, err := os.ReadFile(filepath.Join(gen, "etc_default/mkinitfs/mkinitfs.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != pristine {
		t.Errorf("etc_default = %q, want pristine %q", string(b), pristine)
	}
}

// #100: seed-time conf conflicts must use the distro's naming: arch gets
// <base>.pacnew-N, not the hardcoded .apknew-N.
func TestSeedEtcArchConflictPacnew(t *testing.T) {
	root := t.TempDir()
	pkgEtc := filepath.Join(root, "kod/store/pkg/2-1/etc")
	if err := os.MkdirAll(pkgEtc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgEtc, "foo"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := filepath.Join(root, "kod/generation/0")
	for _, d := range []string{"etc_default", "etc_store"} {
		if err := os.MkdirAll(filepath.Join(prev, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(prev, "etc_default/foo"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prev, "etc_store/foo"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &system{chroot: root, Distro: "arch"}
	gen := filepath.Join(root, "kod/generation/1")
	if err := s.seedEtc(gen, map[string]string{"pkg": "2-1"}, prev); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(gen, "etc_default/foo.pacnew-1")); err != nil || string(b) != "new\n" {
		t.Errorf("arch conflict file etc_default/foo.pacnew-1: %v %q", err, b)
	}
	if lexists(filepath.Join(gen, "etc_default/foo.apknew-1")) {
		t.Error("arch must not produce .apknew conflict files")
	}
	if b, err := os.ReadFile(filepath.Join(gen, "etc_store/foo")); err != nil || string(b) != "edited\n" {
		t.Errorf("local edit must survive seeding: %v %q", err, b)
	}
}
