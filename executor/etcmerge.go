package main

import "strings"

// etcmerge.go — #100: merge declared settings onto a package's pristine
// /etc file (the store copy) instead of replacing it whole, so baseline
// lines the settings map does not name (openssh's "Subsystem sftp
// internal-sftp") survive into the generation.
// ponytail: Include directives are not followed — Arch's shipped
// sshd_config has none; descent would turn this merge into a parser.

// etcSetting is one declared setting: Key is the canonical (settingsKey
// CamelCase) token whose active occurrences get replaced; Line is the
// full rendered line appended.
type etcSetting struct{ Key, Line string }

// mergeEtcFile drops baseline lines whose first token (leading whitespace
// ignored) equals a declared Key — comment lines always survive — and
// appends the declared lines, always ending in exactly one newline.
func mergeEtcFile(baseline string, settings []etcSetting) string {
	declared := make(map[string]bool, len(settings))
	for _, s := range settings {
		declared[s.Key] = true
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(baseline, "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "#") {
			if declared[strings.Fields(t)[0]] {
				continue
			}
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	for _, s := range settings {
		b.WriteString(s.Line)
		b.WriteString("\n")
	}
	return b.String()
}
