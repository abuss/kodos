package main

import (
	"os"
	"path/filepath"
	"testing"
)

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
