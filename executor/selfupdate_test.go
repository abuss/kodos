package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindRepoRoot(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"build", "executor"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sh := filepath.Join(root, "build", "mkarchrepo.sh")
	if err := os.WriteFile(sh, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "executor", "lua")
	if got := findRepoRoot(deep); got != root {
		t.Fatalf("found %q, want %q", got, root)
	}
	if got := findRepoRoot(t.TempDir()); got != "" {
		t.Fatalf("bare tmpdir must not match, got %q", got)
	}
	// executor/ without the script: not a repo
	bare := t.TempDir()
	os.MkdirAll(filepath.Join(bare, "executor"), 0o755)
	if got := findRepoRoot(bare); got != "" {
		t.Fatalf("partial tree must not match, got %q", got)
	}
}
