package main

import (
	"strings"
	"testing"
)

const sshBaseline = "#Port 22\nPort 2244\n#PermitRootLogin prohibit-password\nSubsystem sftp internal-sftp\n"

func hasLine(s, want string) bool {
	for _, l := range strings.Split(s, "\n") {
		if l == want {
			return true
		}
	}
	return false
}

func TestMergeEtcFileKeepsUnrelatedReplacesDeclared(t *testing.T) {
	out := mergeEtcFile(sshBaseline, []etcSetting{
		{Key: "Port", Line: "Port 22"},
		{Key: "PermitRootLogin", Line: "PermitRootLogin no"},
	})
	if !hasLine(out, "Subsystem sftp internal-sftp") {
		t.Errorf("Subsystem line must survive, got:\n%s", out)
	}
	if !hasLine(out, "#Port 22") || !hasLine(out, "#PermitRootLogin prohibit-password") {
		t.Errorf("commented defaults must survive, got:\n%s", out)
	}
	if hasLine(out, "Port 2244") {
		t.Errorf("active Port line must be dropped, got:\n%s", out)
	}
	if !hasLine(out, "Port 22") || !hasLine(out, "PermitRootLogin no") {
		t.Errorf("declared settings must be appended, got:\n%s", out)
	}
}

func TestMergeEtcFileIndentedActiveLine(t *testing.T) {
	out := mergeEtcFile("  Port 2244\n", []etcSetting{{Key: "Port", Line: "Port 22"}})
	if hasLine(out, "  Port 2244") {
		t.Errorf("indented active line must be dropped, got:\n%s", out)
	}
	if !hasLine(out, "Port 22") {
		t.Errorf("declared setting must be appended, got:\n%s", out)
	}
}

func TestMergeEtcFileReplacesAllOccurrences(t *testing.T) {
	base := "ListenAddress 1.2.3.4\nListenAddress 5.6.7.8\n"
	out := mergeEtcFile(base, []etcSetting{{Key: "ListenAddress", Line: "ListenAddress 9.9.9.9"}})
	if strings.Contains(out, "1.2.3.4") || strings.Contains(out, "5.6.7.8") {
		t.Errorf("all occurrences must be dropped, got:\n%s", out)
	}
	if strings.Count(out, "ListenAddress 9.9.9.9") != 1 {
		t.Errorf("exactly one appended occurrence expected, got:\n%s", out)
	}
}

func TestMergeEtcFileTrailingNewline(t *testing.T) {
	if got := mergeEtcFile("# x", nil); got != "# x\n" {
		t.Errorf("want %q, got %q", "# x\n", got)
	}
}
