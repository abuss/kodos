package main

import (
	"os"
	"path/filepath"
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

// --- configure_service baseline integration (#100) ---

func mergeExec(t *testing.T) (*executor, string) {
	t.Helper()
	e, root := filesExec(t, "arch")
	e.meta.Packages = map[string]pkgPin{"openssh": {Version: "9.9p1-1"}}
	return e, root
}

func seedStoreBaseline(t *testing.T, root, pkg, ver, rel, content string) {
	t.Helper()
	dir := filepath.Join(root, "kod", "store", pkg, ver, filepath.Dir(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(rel)), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sshAct() map[string]any {
	return map[string]any{
		"name":          "ssh",
		"settings_file": "/etc/ssh/sshd_config",
		"settings":      map[string]any{"permit_root_login": false, "port": float64(22)},
		"packages":      []any{"a-missing", "openssh"}, // a-missing: miss->continue pin
	}
}

func TestConfigureServiceMergesBaseline(t *testing.T) {
	e, root := mergeExec(t)
	seedStoreBaseline(t, root, "openssh", "9.9p1-1", "etc/ssh/sshd_config", sshBaseline)
	if err := e.configureService(sshAct()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc/ssh/sshd_config"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !hasLine(got, "Subsystem sftp internal-sftp") || hasLine(got, "Port 2244") {
		t.Errorf("merged sshd_config must keep Subsystem, drop active Port:\n%s", got)
	}
	if !hasLine(got, "PermitRootLogin no") || !hasLine(got, "Port 22") {
		t.Errorf("declared settings missing:\n%s", got)
	}
}

func TestConfigureServiceNoBaselineFallback(t *testing.T) {
	e, root := mergeExec(t) // no store entry seeded
	act := sshAct()
	act["packages"] = []any{"a-missing"} // package absent from resolved+meta: full miss
	if err := e.configureService(act); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc/ssh/sshd_config"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "PermitRootLogin no\nPort 22\n"; string(b) != want {
		t.Errorf("no-baseline render must be byte-identical to today: want %q got %q", want, b)
	}
}

func TestConfigureServiceBaselineOutsideEtc(t *testing.T) {
	e, root := filesExec(t, "arch")
	e.meta.Packages = map[string]pkgPin{"zsh": {Version: "1-1"}}
	seedStoreBaseline(t, root, "zsh", "1-1", "etc/home/u/.zshrc", "package-default\n")
	act := map[string]any{
		"name":          "zsh",
		"settings_file": "/home/u/.zshrc",
		"settings":      map[string]any{"EDITOR": "nano"},
		"packages":      []any{"zsh"},
	}
	if err := e.configureService(act); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "home/u/.zshrc"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == "package-default\n" || strings.Contains(string(b), "package-default") {
		t.Errorf("settings_file outside /etc must never see a baseline:\n%s", b)
	}
}
