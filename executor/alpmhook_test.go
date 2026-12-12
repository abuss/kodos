package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Verbatim hook texts as shipped by the Arch packages they come from.

const glibSchemasHook = `[Trigger]
Type = Path
Operation = Install
Operation = Upgrade
Operation = Remove
Target = usr/share/glib-2.0/schemas/*.xml

[Action]
Description = Compiling GSettings XML schema files...
When = PostTransaction
Exec = /usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas
`

// The destructive twin: Remove-only trigger, so the cache rebuilder above
// must not re-create the file this one deletes.
const glibRemoveSchemasHook = `[Trigger]
Type = Package
Operation = Remove
Target = glib2

[Action]
Description = Removing compiled GSettings XML schema files...
When = PostTransaction
Exec = /usr/bin/rm --force /usr/share/glib-2.0/schemas/gschemas.compiled
`

const systemdModulesLoadHook = `[Trigger]
Type = Path
Operation = Install
Operation = Upgrade
Target = usr/lib/modules-load.d/
Target = etc/modules-load.d/

[Action]
Description = Reloading system loader configuration...
When = PostTransaction
Exec = /usr/bin/systemctl --system restart systemd-modules-load.service
`

const systemdSysusersHook = `[Trigger]
Type = File
Operation = Install
Operation = Upgrade
Target = usr/lib/sysusers.d/*.conf
Target = etc/sysusers.d/*.conf

[Action]
Description = Applying user database configuration...
When = PostTransaction
Exec = /usr/share/libalpm/scripts/systemd-hook sysusers
`

const systemdTmpfilesHook = `[Trigger]
Type = File
Operation = Install
Operation = Upgrade
Operation = Remove
Target = usr/lib/tmpfiles.d/*.conf
Target = etc/tmpfiles.d/*.conf

[Action]
Description = Applying tmpfiles.d configuration...
When = PostTransaction
Exec = /usr/share/libalpm/scripts/systemd-hook tmpfiles
`

// Two [Trigger] blocks: the first alone would not trigger, the second does.
const mkinitcpioInstallHook = `[Trigger]
Type = Path
Operation = Remove
Target = usr/lib/modules/

[Trigger]
Type = Package
Operation = Install
Operation = Upgrade
Target = linux

[Action]
Description = Updating linux initcpios...
When = PostTransaction
Exec = /usr/share/libalpm/scripts/mkinitcpio install
NeedsTargets
`

func TestParseAlpmHook(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		wantExecs []string
		wantTrig  bool
	}{
		{
			name:      "glib2 schema rebuilder: Install+Upgrade+Remove triggers",
			content:   glibSchemasHook,
			wantExecs: []string{"/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas"},
			wantTrig:  true,
		},
		{
			name:      "glib2 remove hook: Remove only, never runs",
			content:   glibRemoveSchemasHook,
			wantExecs: []string{"/usr/bin/rm --force /usr/share/glib-2.0/schemas/gschemas.compiled"},
			wantTrig:  false,
		},
		{
			name:      "mkinitcpio: second Trigger block triggers",
			content:   mkinitcpioInstallHook,
			wantExecs: []string{"/usr/share/libalpm/scripts/mkinitcpio install"},
			wantTrig:  true,
		},
		{
			name:      "multiple Actions accumulate in file order",
			content:   glibSchemasHook + systemdModulesLoadHook,
			wantExecs: []string{"/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas", "/usr/bin/systemctl --system restart systemd-modules-load.service"},
			wantTrig:  true,
		},
		{
			name:      "Exec value keeps its own =",
			content:   "[Action]\nExec = /usr/bin/foo --opt=x /usr/share/x\n",
			wantExecs: []string{"/usr/bin/foo --opt=x /usr/share/x"},
		},
		{
			name:      "comments, blanks and no-equals lines ignored",
			content:   "# /usr/share/libalpm/hooks/x.hook\n\n" + glibSchemasHook + "\nNeedsTargets\n\n",
			wantExecs: []string{"/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas"},
			wantTrig:  true,
		},
		{
			name:      "keys outside their section ignored",
			content:   "[Trigger]\nExec = /usr/bin/nope\n[Action]\nOperation = Install\n",
			wantExecs: nil,
			wantTrig:  false,
		},
		{
			name:      "unknown section ignored",
			content:   "[Relation]\nType = Package\nTarget = glib2\n" + glibSchemasHook,
			wantExecs: []string{"/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas"},
			wantTrig:  true,
		},
		{
			name:      "section headers and Operation values are case-insensitive",
			content:   "[trigger]\nOperation = INSTALL\n[ACTION]\nExec = /usr/bin/upd-desktop-cache /usr/share\n",
			wantExecs: []string{"/usr/bin/upd-desktop-cache /usr/share"},
			wantTrig:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execs, trig := parseAlpmHook(tt.content)
			if trig != tt.wantTrig {
				t.Errorf("installTriggered = %v, want %v", trig, tt.wantTrig)
			}
			if len(execs) != len(tt.wantExecs) {
				t.Fatalf("execs = %q, want %q", execs, tt.wantExecs)
			}
			for i, got := range execs {
				if got != tt.wantExecs[i] {
					t.Errorf("execs[%d] = %q, want %q", i, got, tt.wantExecs[i])
				}
			}
		})
	}
}

func TestAlpmHookCurated(t *testing.T) {
	tests := []struct {
		exec string
		want bool
	}{
		{"/usr/bin/systemctl --system restart systemd-modules-load.service", true},
		{"/usr/share/libalpm/scripts/systemd-hook sysusers", true},
		{"/usr/share/libalpm/scripts/systemd-hook tmpfiles", true},
		{"/usr/bin/systemd-sysusers", true},
		{"/usr/bin/systemd-tmpfiles --create", true},
		{"/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas", false},
		{"/usr/bin/mkinitcpio -p linux", false},
	}
	for _, tt := range tests {
		if got := alpmHookCurated(tt.exec); got != tt.want {
			t.Errorf("alpmHookCurated(%q) = %v, want %v", tt.exec, got, tt.want)
		}
	}
}

func TestCollectAlpmHookExecs(t *testing.T) {
	dir := t.TempDir()
	writeHook := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeHook("90-second.hook", mkinitcpioInstallHook)
	writeHook("00-first.hook", glibSchemasHook)
	writeHook("remove-only.hook", glibRemoveSchemasHook)
	writeHook("curated.hook", systemdModulesLoadHook)
	writeHook("skip-me.txt", glibSchemasHook) // not a .hook

	want := []hookExec{
		{name: "00-first.hook", exec: "/usr/bin/glib-compile-schemas /usr/share/glib-2.0/schemas"},
		{name: "90-second.hook", exec: "/usr/share/libalpm/scripts/mkinitcpio install"},
	}
	assertHookExecs(t, collectAlpmHookExecs(dir), want)

	// An unreadable hook is warned about and skipped, never fatal. A
	// directory named *.hook makes os.ReadFile fail with EISDIR for any
	// uid (chmod-0 would be a no-op as root), and the warning must name
	// the hook, not just silently drop it.
	if err := os.Mkdir(filepath.Join(dir, "broken.hook"), 0o755); err != nil {
		t.Fatal(err)
	}
	var got []hookExec
	out, _ := runCaptured(t, func() error {
		got = collectAlpmHookExecs(dir)
		return nil
	})
	assertHookExecs(t, got, want)
	if !strings.Contains(out, "WARNING: hook broken.hook:") {
		t.Errorf("unreadable-hook warning not surfaced:\n%s", out)
	}
}

func assertHookExecs(t *testing.T, got, want []hookExec) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d hooks %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("hooks[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
