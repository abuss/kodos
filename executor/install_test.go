package main

import (
	"encoding/json"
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
