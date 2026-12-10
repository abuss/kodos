package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallFlags(t *testing.T) {
	cfg, dev, _, _, bin, layers, yes, dry, wipe, err := parseInstallArgs([]string{
		"--config", "c.lua", "l1.lua", "--device", "/dev/vdb", "--force-wipe", "--binary", "/payload/kodos", "--yes"})
	if err != nil || cfg != "c.lua" || dev != "/dev/vdb" || !wipe || !yes || dry ||
		bin != "/payload/kodos" || len(layers) != 1 || layers[0] != "l1.lua" {
		t.Fatalf("install flags: cfg=%q dev=%q bin=%q layers=%v yes=%v wipe=%v dry=%v err=%v", cfg, dev, bin, layers, yes, wipe, dry, err)
	}
}

func TestParentDisk(t *testing.T) {
	for dev, want := range map[string]string{
		"/dev/sda2":       "/dev/sda",
		"/dev/sda10":      "/dev/sda",
		"/dev/sda":        "/dev/sda",
		"/dev/nvme0n1p3":  "/dev/nvme0n1",
		"/dev/mmcblk0p1":  "/dev/mmcblk0",
		"/dev/disk/by-x/1": "/dev/disk/by-x/1",
	} {
		if got := parentDisk(dev); got != want {
			t.Errorf("parentDisk(%s) = %s, want %s", dev, got, want)
		}
	}
}

func TestBootedDisks(t *testing.T) {
	mountinfo := `22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
23 1 8:1 /boot rw,relatime shared:1 - vfat /dev/sda1 rw
30 1 259:2 /home rw - btrfs /dev/nvme0n1p2 rw
40 1 7:0 /squash ro - squashfs /dev/loop0 ro
`
	got := bootedDisks(mountinfo)
	want := []string{"/dev/sda", "/dev/nvme0n1", "/dev/loop"} // loop0 is genuinely mounted: it belongs
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("bootedDisks = %v, want %v", got, want)
	}
}

func TestReplaceDevice(t *testing.T) {
	for in, want := range map[string]string{
		"/dev/sda":               "/dev/vda",     // exact
		"/dev/sda2":              "/dev/vda2",    // sd-style partition
		"/dev/sda10":             "/dev/vda10",   // multi-digit
		"/dev/sdab":              "/dev/sdab",    // longer name: NOT this disk
		"/dev/sda /dev/sda3":     "/dev/vda /dev/vda3",
		"root=UUID=x /dev/sda3,": "root=UUID=x /dev/vda3,", // boundary punctuation
		"sda2":                   "sda2",       // unanchored fragment untouched
	} {
		if got := replaceDevice(in, "/dev/sda", "/dev/vda"); got != want {
			t.Errorf("replaceDevice(%q) = %q, want %q", in, got, want)
		}
	}
	if got := replaceDevice("/dev/mmcblk0p1", "/dev/mmcblk0", "/dev/sdb"); got != "/dev/sdb1" {
		t.Errorf("p+digits: got %q", got)
	}
}

func TestRewriteDevices(t *testing.T) {
	stream := `{"schema_version":1,"distro":"arch","actions":[
		{"op":"partition_disk","device":"/dev/sda","table":"gpt"},
		{"op":"format","partition":"/dev/sda2","filesystem":"ext4"},
		{"op":"mount","partition":"/dev/sda2","point":"/"},
		{"op":"write_file","path":"/etc/fstab","content":"UUID=x / ext4 defaults 0 1 # was /dev/sda2"}]}`
	out, err := rewriteDevices(stream, "/dev/sda", "/dev/vda")
	if err != nil {
		t.Fatal(err)
	}
	var af actionsFile
	if err := json.Unmarshal([]byte(out), &af); err != nil {
		t.Fatalf("rewritten stream unparsable: %v\n%s", err, out)
	}
	if strings.Contains(out, "/dev/sda") {
		t.Errorf("stale device left:\n%s", out)
	}
	for _, want := range []string{"/dev/vda", "/dev/vda2"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

// stageConfig seeds the installed machine's own config at /etc/kodos/config.lua
// so day-2 `kodos apply` (which defaults to exactly that path) can find it.
// The odin reinstall broke this: its config embedded machine-id but never
// config.lua, so the toolchain was on disk but blind (2026-12-05). A config
// whose files section already wrote that path wins (no overwrite); a DIR
// entry (config.lua + sibling layers) is left to the config's own embed, so
// stageConfig must NOT copy just the base and strand the layers.
func TestStageConfig(t *testing.T) {
	// (a) single FILE entry, target absent -> copied verbatim
	root := t.TempDir()
	entry := filepath.Join(t.TempDir(), "odin.lua")
	if err := os.WriteFile(entry, []byte("return {x=1}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stageConfig(root, entry, entry); err != nil {
		t.Fatal(err)
	}
	got := filepath.Join(root, "etc", "kodos", "config.lua")
	if b, err := os.ReadFile(got); err != nil || string(b) != "return {x=1}" {
		t.Fatalf("single-file entry: staged content %q err %v", b, err)
	}

	// (b) config already wrote it during apply -> untouched (config wins)
	root2 := t.TempDir()
	dst2 := filepath.Join(root2, "etc", "kodos", "config.lua")
	if err := os.MkdirAll(filepath.Dir(dst2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst2, []byte("CONFIG-DECLARED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stageConfig(root2, entry, entry); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst2); string(b) != "CONFIG-DECLARED" {
		t.Fatalf("config-declared config.lua overwritten: %q", b)
	}

	// (c) DIR entry (base + sibling layers) -> skipped, base not stranded
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.lua"), []byte("sibling layer base"), 0o644); err != nil {
		t.Fatal(err)
	}
	root3 := t.TempDir()
	if err := stageConfig(root3, filepath.Join(dir, "config.lua"), dir); err != nil {
		t.Fatal(err)
	}
	if lexists(filepath.Join(root3, "etc", "kodos", "config.lua")) {
		t.Fatal("DIR entry must not auto-stage just the base config.lua")
	}

	// (d) FILE entry with a module tree (odin 2026-12-07: only config.lua
	// was staged, so day-2 apply died on require("modules.users")). Every
	// sibling *.lua must land under /etc/kodos with relative paths kept;
	// hidden dirs (VCS state) never do.
	root4 := t.TempDir()
	cdir := t.TempDir()
	wf := func(rel, content string) {
		p := filepath.Join(cdir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wf("odin.lua", "return {x=1}")
	wf("home.lua", "return {}")
	wf("modules/x.lua", "return {from='module'}")
	wf(".git/hook.lua", "not config")
	if err := stageConfig(root4, filepath.Join(cdir, "odin.lua"), filepath.Join(cdir, "odin.lua")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ rel, content string }{
		{"config.lua", "return {x=1}"},
		{"home.lua", "return {}"},
		{"modules/x.lua", "return {from='module'}"},
	} {
		got := filepath.Join(root4, "etc", "kodos", filepath.FromSlash(want.rel))
		if b, err := os.ReadFile(got); err != nil || string(b) != want.content {
			t.Errorf("staged %s: content %q err %v", want.rel, b, err)
		}
	}
	if lexists(filepath.Join(root4, "etc", "kodos", ".git", "hook.lua")) {
		t.Fatal("hidden dir must not be staged into /etc/kodos")
	}
}

// #93: target-disk discovery must see the FULL config tree (entry +
// required modules + layers), not just the top-level file's text.
func TestConfigTreeDevice(t *testing.T) {
	dir := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// module-layered entry: the device lives in a required module
	mk("modules/filesystems.lua",
		`return { disk0 = { device = "/dev/sda", type = "gpt" } }`)
	mk("layered-entry.lua",
		`local fs = require("modules.filesystems")
return { storage = { devices = fs } }`)
	if got := configTreeDevice(filepath.Join(dir, "layered-entry.lua"),
		nil, dir); got != "/dev/sda" {
		t.Errorf("layered config: got %q, want /dev/sda", got)
	}
	// a device declared in a LAYER (entry itself has no storage)
	mk("bare-entry.lua", `return { system = { host_name = "x" } }`)
	mk("storage-layer.lua",
		`return { storage = { devices = { disk0 = { device = "/dev/vdb" } } } }`)
	if got := configTreeDevice(filepath.Join(dir, "bare-entry.lua"),
		[]string{filepath.Join(dir, "storage-layer.lua")}, dir); got != "/dev/vdb" {
		t.Errorf("layer: got %q, want /dev/vdb", got)
	}
	// ambiguous: two distinct disks -> nothing (the --device flag disambiguates)
	mk("two-disks.lua",
		`return { storage = { devices = {
			disk0 = { device = "/dev/sda" }, disk1 = { device = "/dev/sdb" } } } }`)
	if got := configTreeDevice(filepath.Join(dir, "two-disks.lua"),
		nil, dir); got != "" {
		t.Errorf("ambiguous: got %q, want empty", got)
	}
	// no storage at all
	mk("no-storage.lua", `return { system = { host_name = "x" } }`)
	if got := configTreeDevice(filepath.Join(dir, "no-storage.lua"),
		nil, dir); got != "" {
		t.Errorf("no storage: got %q, want empty", got)
	}
	// broken config: discovery must degrade gracefully, not crash install
	mk("broken.lua", `return { syntax error !!!`)
	if got := configTreeDevice(filepath.Join(dir, "broken.lua"),
		nil, dir); got != "" {
		t.Errorf("broken config: got %q, want empty", got)
	}
}
