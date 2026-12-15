package main

// lockcmd_test.go — the #103 lockfile type: round-trip, fail-closed gates,
// atomic write. Plain testing style, mirroring ir_test.go.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func seedLock(t *testing.T) *lockFile {
	t.Helper()
	return &lockFile{
		SchemaVersion:    1,
		Kind:             "kodos-lock",
		Distro:           "arch",
		SourceGeneration: 12,
		RecordedAt:       "2026-12-15T00:00:00Z",
		Requested:        []string{"bash", "linux"},
		Packages: map[string]pkgPin{
			"bash":  {Version: "5.3-p3", Checksum: "aaa", Repo: "core", Arch: "x86_64"},
			"glibc": {Version: "2.43-r0", Checksum: "bbb"},
		},
	}
}

func TestLockRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	in := seedLock(t)
	if err := writeLockFile(path, in); err != nil {
		t.Fatalf("writeLockFile: %v", err)
	}
	got, err := loadLockFile(path)
	if err != nil {
		t.Fatalf("loadLockFile: %v", err)
	}
	if !reflect.DeepEqual(in, got) {
		t.Errorf("round-trip mismatch:\n in %#v\n got %#v", in, got)
	}
}

func TestLockRejectsWrongKind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	b, _ := json.Marshal(map[string]any{"schema_version": 1, "kind": "kodos-generation"})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := loadLockFile(path)
	if err == nil || !strings.Contains(err.Error(), "kodos-lock") {
		t.Fatalf("want error naming kodos-lock, got %v", err)
	}
}

func TestLockRejectsBadSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	b, _ := json.Marshal(map[string]any{"schema_version": 2, "kind": "kodos-lock"})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := loadLockFile(path)
	if err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("want error naming schema_version, got %v", err)
	}
}

func TestLockMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLockFile(path); err == nil {
		t.Fatal("want error on malformed JSON")
	}
}

func TestTryLoadLockMissingIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	lf, err := tryLoadLock(dir)
	if lf != nil || err != nil {
		t.Fatalf("want (nil, nil) for missing lock, got (%v, %v)", lf, err)
	}
}

func TestWriteLockFileModeAndReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock.json")
	if err := writeLockFile(path, seedLock(t)); err != nil {
		t.Fatalf("writeLockFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", fi.Mode().Perm())
	}
	if _, err := loadLockFile(path); err != nil {
		t.Errorf("re-load: %v", err)
	}
}
