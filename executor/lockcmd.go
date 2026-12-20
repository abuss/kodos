package main

// lockcmd.go — the #103 lockfile: persisting the resolved closure so applies
// are reproducible. The lock's EXISTENCE at <root>/kod/lock.json is the
// per-host opt-in; kodos lock record/update/unlock manage it (cmdLock below).

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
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
	ArchiveDate      string            `json:"archive_date,omitempty"` // PR 2: YYYY-MM-DD (UTC) the closure came from — enables dated ALA replay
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

// replayDateForRoot: the lock's replay date for a target root — "" when
// there is no lock, the load error when malformed (fail closed, same
// policy as apply/status).
func replayDateForRoot(rootAbs string) (string, error) {
	lf, err := tryLoadLock(rootAbs)
	if err != nil {
		return "", err
	}
	if lf == nil {
		return "", nil
	}
	return lf.replayDate(), nil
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
	if lf.ArchiveDate != "" {
		if _, err := time.Parse("2006-01-02", lf.ArchiveDate); err != nil {
			return nil, fmt.Errorf("%s: malformed archive_date %q", path, lf.ArchiveDate)
		}
	}
	return &lf, nil
}

// datePart: the YYYY-MM-DD part of an RFC3339 stamp; "" when unparseable.
func datePart(stamp string) string {
	if len(stamp) < 10 {
		return ""
	}
	if _, err := time.Parse("2006-01-02", stamp[:10]); err != nil {
		return ""
	}
	return stamp[:10]
}

// replayDate: the UTC date the closure came from (PR 2 dated replay):
// archive_date if set, else recorded_at's date part when it parses, else ""
// (dated rungs stay inert — never fabricate a date from garbage).
func (lf *lockFile) replayDate() string {
	if lf.ArchiveDate != "" {
		return lf.ArchiveDate
	}
	return datePart(lf.RecordedAt)
}

// writeLockFile is atomic: temp file in the same directory + rename, 0644
// (matching generation.json), two-space indent + trailing newline.
func writeLockFile(path string, lf *lockFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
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

// ---- cmdLock: record / update / unlock ----

// cmdLock manages <root>/kod/lock.json. The file's existence is the opt-in
// (no config key): record captures, update re-resolves deliberately, unlock
// removes.
func cmdLock(args []string) error {
	if len(args) == 0 {
		lockUsage(os.Stderr)
		os.Exit(2)
	}
	switch args[0] {
	case "record":
		return lockRecord(args[1:])
	case "update":
		return lockUpdate(args[1:])
	case "unlock":
		return lockUnlock(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "lock: unknown subcommand %q\n", args[0])
		lockUsage(os.Stderr)
		os.Exit(2)
	}
	return nil // unreachable: every case above returns or exits
}

func lockUsage(w *os.File) {
	fmt.Fprintln(w, "usage: kodos lock record [-root DIR] CONFIG.lua [layer.lua ...]")
	fmt.Fprintln(w, "       kodos lock update [-root DIR] CONFIG.lua [layer.lua ...]")
	fmt.Fprintln(w, "       kodos lock unlock [-root DIR]")
}

func absLayers(layers []string) ([]string, error) {
	out := make([]string, len(layers))
	for i, l := range layers {
		abs, err := filepath.Abs(l) // runLuaScript chdirs
		if err != nil {
			return nil, err
		}
		out[i] = abs
	}
	return out, nil
}

// lockRecord captures the current generation's closure into the lock: the
// config's requested names come from lockfile.lua --install-set (config
// only, arch+deb gate), the pins from the stamped generation.json.
func lockRecord(args []string) error {
	fset := flag.NewFlagSet("lock record", flag.ContinueOnError)
	fset.Usage = func() { lockUsage(fset.Output().(*os.File)) }
	root := fset.String("root", "/", "target root filesystem")
	if err := fset.Parse(args); err != nil {
		return err
	}
	pos := fset.Args()
	if len(pos) < 1 {
		fset.Usage()
		return fmt.Errorf("lock record: config required")
	}
	entry, confDir, err := resolveConfig(pos[0])
	if err != nil {
		return err
	}
	layers, err := absLayers(pos[1:])
	if err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}

	out, err := runLuaScript("lockfile.lua",
		append([]string{"--install-set", "--", entry}, layers...), confDir)
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	var inst struct {
		Requested []string `json:"requested"`
	}
	if err := json.Unmarshal([]byte(out), &inst); err != nil {
		return fmt.Errorf("lock: parse install-set output: %w", err)
	}

	genDir := filepath.Join(rootAbs, "kod", "generation")
	n, why := currentGeneration(rootAbs, genDir)
	if n < 0 {
		if why == "" {
			why = "no current alias"
		}
		return fmt.Errorf("lock record: no current generation under %s (%s)", genDir, why)
	}
	var gen struct {
		Distro    string            `json:"distro"`
		Timestamp string            `json:"timestamp"`
		Packages  map[string]pkgPin `json:"packages"`
	}
	b, err := os.ReadFile(filepath.Join(genDir, strconv.Itoa(n), "generation.json"))
	if err != nil {
		return fmt.Errorf("lock record: read generation %d: %w", n, err)
	}
	if err := json.Unmarshal(b, &gen); err != nil {
		return fmt.Errorf("lock record: parse generation %d: %w", n, err)
	}

	lf := &lockFile{
		SchemaVersion:    1,
		Kind:             "kodos-lock",
		Distro:           gen.Distro,
		SourceGeneration: n,
		RecordedAt:       time.Now().UTC().Format(time.RFC3339),
		ArchiveDate:      datePart(gen.Timestamp), // "" -> replayDate falls back to recorded_at
		Requested:        inst.Requested,
		Packages:         gen.Packages,
	}
	if err := writeLockFile(lockPathFor(rootAbs), lf); err != nil {
		return err
	}
	fmt.Printf("lock: recorded gen %d, %d pins\n", n, len(gen.Packages))
	return nil
}

// lockUpdate is a deliberate full re-resolve: fresh index fetch, new closure,
// diff against the old lock if there is one, NO installs. Compact mirror of
// apply's steps 1–3 — the ~25-line overlap with apply.go is intentional
// (plan ruling): refactoring apply() would touch its staging/exec path for no
// behavioral gain. The generated stream only supplies repo coordinates here,
// so plain generate.lua suffices and the actions are discarded.
func lockUpdate(args []string) error {
	fset := flag.NewFlagSet("lock update", flag.ContinueOnError)
	fset.Usage = func() { lockUsage(fset.Output().(*os.File)) }
	root := fset.String("root", "/", "target root filesystem")
	if err := fset.Parse(args); err != nil {
		return err
	}
	pos := fset.Args()
	if len(pos) < 1 {
		fset.Usage()
		return fmt.Errorf("lock update: config required")
	}
	entry, confDir, err := resolveConfig(pos[0])
	if err != nil {
		return err
	}
	layers, err := absLayers(pos[1:])
	if err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}

	actionsOut, err := runLuaScript("generate.lua",
		append([]string{entry}, layers...), confDir)
	if err != nil {
		return fmt.Errorf("lock update: generate: %w", err)
	}
	var af actionsFile
	if err := json.Unmarshal([]byte(actionsOut), &af); err != nil {
		return fmt.Errorf("lock update: parse generate output: %w", err)
	}
	rs, err := reposFromStream(af)
	if err != nil {
		return fmt.Errorf("lock update: %w", err)
	}
	tmp, err := os.MkdirTemp("", "kodos-lockupdate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	indexes, err := streamIndexes(rs, tmp)
	if err != nil {
		return err
	}

	// generation 0 is a placeholder: the output's generation field is
	// discarded, and the lock never carries it (SourceGeneration stays 0/
	// omitted — an update's closure has not been stamped).
	lockArgs := append([]string{"0"}, indexes...)
	lockArgs = append(lockArgs, "--", entry)
	lockArgs = append(lockArgs, layers...)
	// no KODOS_APK here: the distro gate below rejects alpine (its closure
	// needs the apk binary this command deliberately doesn't wire); the
	// arch and deb closure branches are pure parsing (no external binary).
	out, err := runLuaScript("lockfile.lua", lockArgs, confDir)
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	var res struct {
		Distro    string            `json:"distro"`
		Requested []string          `json:"requested"`
		Packages  map[string]pkgPin `json:"packages"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return fmt.Errorf("lock: parse resolve output: %w", err)
	}
	if res.Distro != "arch" && res.Distro != "deb" {
		return fmt.Errorf("lock update: distro %s — lock lifecycle supports arch and deb only", res.Distro)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	old, err := tryLoadLock(rootAbs)
	if err != nil {
		return err
	}
	lf := &lockFile{
		SchemaVersion: 1,
		Kind:          "kodos-lock",
		Distro:        res.Distro,
		RecordedAt:    now,
		ArchiveDate:   datePart(now),
		Requested:     res.Requested,
		Packages:      res.Packages,
	}
	if old != nil {
		added, removed, changed := lockDiff(old, lf)
		fmt.Print(formatLockDiff(added, removed, changed, len(lf.Packages)))
	} else {
		fmt.Printf("lock: recorded %s, %d pins (no previous lock)\n", now, len(lf.Packages))
	}
	if err := writeLockFile(lockPathFor(rootAbs), lf); err != nil {
		return err
	}
	return nil
}

func lockUnlock(args []string) error {
	fset := flag.NewFlagSet("lock unlock", flag.ContinueOnError)
	fset.Usage = func() { lockUsage(fset.Output().(*os.File)) }
	root := fset.String("root", "/", "target root filesystem")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if fset.NArg() != 0 {
		return fmt.Errorf("lock unlock: unexpected argument: %s", fset.Arg(0))
	}
	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	path := lockPathFor(rootAbs)
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Println("lock: none to remove")
			return nil
		}
		return err
	}
	fmt.Printf("lock: removed %s\n", path)
	return nil
}

// lockDiff compares two locks' package sets by name. pkgPin is a comparable
// struct (string fields only), so a changed pin is struct inequality.
func lockDiff(old, new *lockFile) (added, removed, changed []string) {
	for n, np := range new.Packages {
		op, ok := old.Packages[n]
		switch {
		case !ok:
			added = append(added, n)
		case op != np:
			changed = append(changed, n)
		}
	}
	for n := range old.Packages {
		if _, ok := new.Packages[n]; !ok {
			removed = append(removed, n)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return
}

// formatLockDiff renders the update summary: counts line, then first 20
// names per category with a "... and N more" note when truncated.
func formatLockDiff(added, removed, changed []string, total int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "lock: +%d added, -%d removed, ~%d changed (%d pins)\n",
		len(added), len(removed), len(changed), total)
	writeCat := func(label string, names []string) {
		if len(names) == 0 {
			return
		}
		fmt.Fprintf(&b, "  %s:", label)
		for i, n := range names {
			if i == 20 {
				fmt.Fprintf(&b, "\n  ... and %d more", len(names)-20)
				break
			}
			b.WriteString(" " + n)
		}
		b.WriteString("\n")
	}
	writeCat("added", added)
	writeCat("removed", removed)
	writeCat("changed", changed)
	return b.String()
}
