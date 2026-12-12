package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// alpmhook.go — Arch's /usr/share/libalpm/hooks/*.hook files. pacman runs
// them after every transaction; kodos installs packages itself and never
// invokes pacman, so nothing else would ever run them. This file parses,
// filters, and replays them.
//
// Two filters, both load-bearing:
//   - Operation filter: run a hook iff SOME Operation in its [Trigger]
//     sections is Install or Upgrade. Cache rebuilders (e.g. glib2's
//     90-glib-schemas) declare Install, Upgrade AND Remove in one [Trigger]
//     block, while the destructive *-remove-* hooks (the same package's
//     99-glib-remove-schemas runs /usr/bin/rm on that same gschemas.compiled)
//     declare Remove ONLY. Requiring "all Operations" would drop every
//     rebuilder; ignoring the mix would re-create what the remove hook just
//     deleted.
//   - Curated filter: systemd-sysusers/systemd-tmpfiles/systemctl (and the
//     systemd-hook wrappers) drive the running system and kodos already
//     manages those state paths itself, so their Exec lines are skipped.
//
// Facts about the Exec values as shipped: they are absolute paths with plain
// argv (no shell quoting), so they run under `sh -c` where globs expand;
// NeedsTargets feeds targets on stdin, which kodos does not provide.

type hookExec struct {
	name string // hook file's base name, for messages
	exec string // the Exec value, verbatim
}

// parseAlpmHook scans one hook file: an INI-ish list of [Section] headers and
// key = value lines, split on the FIRST '=' so Exec values keep their own.
// Everything that does not affect what we run (Type, Target, Path, Depends,
// Description, When, NeedsTargets, unknown sections) is ignored.
func parseAlpmHook(content string) (execs []string, installTriggered bool) {
	section := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(line[1 : len(line)-1])
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch section {
		case "trigger":
			if strings.TrimSpace(key) == "Operation" {
				v := strings.ToLower(val)
				installTriggered = installTriggered || v == "install" || v == "upgrade"
			}
		case "action":
			if strings.TrimSpace(key) == "Exec" && val != "" {
				execs = append(execs, val)
			}
		}
	}
	return execs, installTriggered
}

// alpmHookCurated reports whether an Exec is handled by kodos itself rather
// than replayed. Substring match: the systemd-hook wrappers are called by
// absolute path, and systemctl appears with flags.
func alpmHookCurated(exec string) bool {
	for _, s := range []string{"systemd-sysusers", "systemd-tmpfiles", "systemctl",
		"systemd-hook sysusers", "systemd-hook tmpfiles"} {
		if strings.Contains(exec, s) {
			return true
		}
	}
	return false
}

// collectAlpmHookExecs reads hooksDir and returns the Exec lines that must be
// replayed, as {hook file, exec}. filepath.Glob sorts by file name, which is
// the order alpm itself uses. Unreadable hooks are warned about and skipped:
// a hook that cannot be read must not abort an install.
func collectAlpmHookExecs(hooksDir string) []hookExec {
	var out []hookExec
	paths, err := filepath.Glob(filepath.Join(hooksDir, "*.hook"))
	if err != nil {
		fmt.Printf("WARNING: hook %s: %v (skipping)\n", hooksDir, err)
		return nil
	}
	for _, path := range paths {
		base := filepath.Base(path)
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("WARNING: hook %s: %v (skipping)\n", base, err)
			continue
		}
		execs, installTriggered := parseAlpmHook(string(data))
		if !installTriggered {
			continue
		}
		for _, exec := range execs {
			if !alpmHookCurated(exec) {
				out = append(out, hookExec{name: base, exec: exec})
			}
		}
	}
	return out
}

// runAlpmHookSweep replays the collected Execs, each via chrootSh into dir.
// At activation it runs against the live root, whose /usr bind points at the
// new generation tree, so the hooks see exactly what the transaction just
// shipped. A hook error can never fail an apply: warn and continue with the
// next Exec (same discipline as collectAlpmHookExecs' read warnings).
func (e *executor) runAlpmHookSweep(dir string) {
	for _, h := range collectAlpmHookExecs(filepath.Join(dir, "usr/share/libalpm/hooks")) {
		if err := e.chrootSh(dir, h.exec); err != nil {
			fmt.Printf("WARNING: hook %s: %v (continuing)\n", h.name, err)
		}
	}
}
