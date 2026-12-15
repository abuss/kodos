package main

// lockcmd.go — the #103 lockfile: persisting the resolved closure so applies
// are reproducible. The lock's EXISTENCE at <root>/kod/lock.json is the
// per-host opt-in; kodos lock record/update/unlock manage it (cmdLock below).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// lockFile is the persisted lock: the full closure (pkgPin map, badges
// included), the config's requested names (sorted — makes REMOVAL drift
// detectable without indexes), and provenance stamps. source_generation is
// set by `lock record` (the stamped generation the closure came from) and
// omitted by `lock update` (the closure has not been stamped yet).
type lockFile struct {
	SchemaVersion    int               `json:"schema_version"`
	Kind             string            `json:"kind"`
	Distro           string            `json:"distro"`
	SourceGeneration int               `json:"source_generation,omitempty"`
	RecordedAt       string            `json:"recorded_at"`
	Requested        []string          `json:"requested"`
	Packages         map[string]pkgPin `json:"packages"`
}

func lockPathFor(rootAbs string) string {
	return filepath.Join(rootAbs, "kod", "lock.json")
}

// tryLoadLock loads the lock for a target root. (nil, nil) when there is no
// lock file — that is today's live-resolve behavior, not an error.
func tryLoadLock(rootAbs string) (*lockFile, error) {
	path := lockPathFor(rootAbs)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return loadLockFile(path)
}

// loadLockFile decodes and fail-closes: unknown schema_version or kind is a
// hard error (same policy as loadMetadata, ir.go).
func loadLockFile(path string) (*lockFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lf lockFile
	if err := json.Unmarshal(b, &lf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if lf.SchemaVersion != 1 {
		return nil, fmt.Errorf("%s: unsupported schema_version %d (want 1)", path, lf.SchemaVersion)
	}
	if lf.Kind != "kodos-lock" {
		return nil, fmt.Errorf("%s: kind %q is not a kodos-lock", path, lf.Kind)
	}
	return &lf, nil
}

// writeLockFile is atomic: temp file in the same directory + rename, 0644
// (matching generation.json), two-space indent + trailing newline.
func writeLockFile(path string, lf *lockFile) error {
	b, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lock-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}
