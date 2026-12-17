package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestGrubTitleDecor(t *testing.T) {
	cfg := renderGrubCfg(5, "u", nil, []grubEntry{
		{4, "linux", "/gen-4", "initramfs-linux.img", "linux-7.3.6-arch1-1", "2026-11-29 05:07"},
		{3, "linux", "", "initramfs-linux", "", ""},
	})
	if !strings.Contains(cfg, "menuentry 'Kodos generation 4 (linux-7.3.6-arch1-1, 2026-11-29 05:07)'") {
		t.Errorf("decorated title missing:\n%s", cfg)
	}
	if !strings.Contains(cfg, "menuentry 'Kodos generation 3' {") {
		t.Errorf("undecorated title must stay bare:\n%s", cfg)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "generation.json"),
		[]byte(`{"kernel":"linux-6.1-1","timestamp":"2026-11-29T05:07:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	kern, date := genDecor(dir)
	// Local() rendering is timezone-dependent (05:07Z is the 28th in CST):
	// assert shape + hour, not the literal day.
	if kern != "linux-6.1-1" || !regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:07$`).MatchString(date) {
		t.Fatalf("genDecor = %q %q", kern, date)
	}
	if kern, date := genDecor(t.TempDir()); kern != "" || date != "" {
		t.Fatalf("missing metadata must degrade to empty, got %q %q", kern, date)
	}
}

// The #8 root-cause regression: the executor loads the lockfile JSON into
// the metadata struct and re-marshals it into generation.json. If the
// struct lacks a Kernel field, the lockfile's kernel pin is dropped and
// the GRUB title loses it. This round-trip must preserve it.
func TestMetadataPreservesKernel(t *testing.T) {
	dir := t.TempDir()
	lockfile := []byte(`{"schema_version":1,"generation":9,"distro":"arch",` +
		`"kernel":"linux-7.3.6-arch1-1","packages":{},"kernel_args":[]}`)
	lockPath := filepath.Join(dir, "lock.json")
	if err := os.WriteFile(lockPath, lockfile, 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := loadMetadata(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := stampGeneration(dir, meta, []string{}, lockfile, nil); err != nil {
		t.Fatal(err)
	}
	kern, _ := genDecor(dir)
	if kern != "linux-7.3.6-arch1-1" {
		t.Fatalf("kernel pin lost through metadata rewrite, got %q", kern)
	}
}
