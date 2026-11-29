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
		{4, "linux", "/gen-4", ".img", "linux-7.3.6-arch1-1", "2026-11-29 05:07"},
		{3, "linux", "", "", "", ""},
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
