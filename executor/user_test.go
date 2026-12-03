package main

import (
	"os"
	"path/filepath"
	"testing"
)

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
