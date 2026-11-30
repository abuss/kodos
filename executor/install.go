package main

// install.go — kodos install (#10): run-install.sh's bare-metal bootstrap
// as a first-class command. What stays on the ISO is only what is media-
// specific (installing parted/e2fsprogs on the live system, payload
// discovery); everything the script's core did — confirm before erasing,
// refuse a disk that is in use here, retarget --device, run the full
// generate->lock->exec pipeline against a scratch root, sync+unmount —
// lives here. The stream's own mount ops populate the root; install
// pre-mounts nothing.

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func parseInstallArgs(args []string) (config, device, root, apkBin string, yes, dryRun bool, err error) {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: kodos install [--config DIR|FILE.lua] [--device /dev/sdX] [--root DIR] [--yes] [--dry-run]")
	}
	fs.StringVar(&config, "config", "", "config dir or file (default /etc/kodos/config.lua)")
	fs.StringVar(&device, "device", "", "target disk; default: the /dev/... device named in the config")
	fs.StringVar(&root, "root", "/mnt/kodos-target", "scratch root the action stream mounts its partitions under")
	fs.StringVar(&apkBin, "apk", "apk", "apk binary for closure resolution")
	fs.BoolVar(&yes, "yes", false, "skip the erase confirmation")
	fs.BoolVar(&dryRun, "dry-run", false, "plan the install; write nothing to any disk")
	if err = fs.Parse(args); err != nil {
		return "", "", "", "", false, false, err
	}
	if fs.NArg() != 0 {
		return "", "", "", "", false, false, fmt.Errorf("unexpected argument: %s", fs.Arg(0))
	}
	return config, device, root, apkBin, yes, dryRun, nil
}

func cmdInstall(args []string) error {
	config, device, root, apkBin, yes, dry, err := parseInstallArgs(args)
	if err != nil {
		return err
	}
	entry, _, err := resolveConfig(config)
	if err != nil {
		return err
	}
	if device == "" {
		device = configDevice(entry)
	}
	if device == "" {
		return fmt.Errorf("no target disk: pass --device or name a /dev/... device in the config")
	}

	if !dry {
		st, err := os.Stat(device)
		if err != nil || st.Mode()&os.ModeDevice == 0 {
			return fmt.Errorf("%s is not a block device on this machine (lsblk, then fix the config or pass --device)", device)
		}
		bi, err := os.ReadFile("/proc/mountinfo")
		if err != nil {
			return fmt.Errorf("install: cannot read /proc/mountinfo: %w", err)
		}
		for _, d := range bootedDisks(string(bi)) {
			if d == parentDisk(device) {
				return fmt.Errorf("%s is mounted on this running system (%s in use): refusing to wipe the disk we are on", device, d)
			}
		}
		if !yes {
			fmt.Printf("\nkodos install: partition/format on %s.\nAn existing kodos partition table is kept; on a foreign table other\npartitions are left alone but named ones may still be formatted. ALL data\non the partitions named by the config on %s will be destroyed.\nType yes to continue: ", device, device)
			ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if strings.TrimSpace(ans) != "yes" {
				return fmt.Errorf("aborted")
			}
		}
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := apply(config, dry, root, apkBin, device, false); err != nil {
		return err
	}
	if dry {
		fmt.Printf("dry-run done: nothing was written to %s\n", device)
		return nil
	}
	run("sync")
	if root != "/" {
		run("umount", "-R", root) // best effort, mirrors the old script
	}
	fmt.Printf("installed. reboot, boot the kodos generation, then self-manage:\n  kodos status; edit %s; kodos apply\n", entry)
	return nil
}

// configDevice: first quoted "/dev/..." in the config source (what the old
// script grepped for; good enough to NAME the target disk).
func configDevice(configFile string) string {
	b, err := os.ReadFile(configFile)
	if err != nil {
		return ""
	}
	return strings.Trim(string(regexp.MustCompile(`"/dev/[a-z0-9/]+"`).Find(b)), `"`)
}

// partitionSuffix matches <disk-with-digit-suffix>p<N> (nvme/mmcblk
// zoning). The digit before the p matters: loop0 must NOT match (its p is
// part of the name).
var partitionSuffix = regexp.MustCompile(`^(.+[0-9])p([0-9]+)$`)

// parentDisk: the whole disk owning a partition node. sda2->sda,
// sda10->sda, nvme0n1p3->nvme0n1, mmcblk0p1->mmcblk0. Caveat (shared with
// the old script's basename sed): a WHOLE-DISK mount of an nvme/mmcblk
// disk (nvme0n1 itself) trims wrong; real installs partition their disks,
// so the guard matches every partition case exactly.
func parentDisk(dev string) string {
	base := filepath.Base(dev)
	if m := partitionSuffix.FindStringSubmatch(base); m != nil {
		return filepath.Join(filepath.Dir(dev), m[1])
	}
	trimmed := strings.TrimRight(base, "0123456789")
	if trimmed == base || trimmed == "" {
		return filepath.Join(filepath.Dir(dev), base) // no digit suffix: already a disk
	}
	return filepath.Join(filepath.Dir(dev), trimmed)
}

// bootedDisks: parent disks of every /dev/... source in
// /proc/mountinfo. The install guard's "in use here" set.
func bootedDisks(mountinfo string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(mountinfo, "\n") {
		for _, f := range strings.Fields(line) {
			if !strings.HasPrefix(f, "/dev/") {
				continue
			}
			if p := parentDisk(f); !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// rewriteDevices: JSON-walk the actions stream replacing every
// from-partition path with to (exact device, device+digits, device+p+
// digits). Anything longer (/dev/sdab) is left alone — the sed the script
// used was blind to that; this is not.
func rewriteDevices(actionsJSON, from, to string) (string, error) {
	if from == to {
		return actionsJSON, nil
	}
	var root any
	if err := json.Unmarshal([]byte(actionsJSON), &root); err != nil {
		return "", fmt.Errorf("rewrite devices: %w", err)
	}
	walkRewire(root, from, to)
	b, err := json.Marshal(root)
	if err != nil {
		return "", fmt.Errorf("rewrite devices: %w", err)
	}
	return string(b), nil
}

func walkRewire(v any, from, to string) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if s, ok := val.(string); ok {
				t[k] = replaceDevice(s, from, to)
				continue
			}
			walkRewire(val, from, to)
		}
	case []any:
		for i, val := range t {
			if s, ok := val.(string); ok {
				t[i] = replaceDevice(s, from, to)
				continue
			}
			walkRewire(val, from, to)
		}
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// replaceDevice: every occurrence of from that is a complete device
// reference (end, or followed by partition digits/p+digits, or a
// non-alphanumeric boundary) becomes to; longer names stay verbatim.
func replaceDevice(s, from, to string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, from)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		rest := s[i+len(from):]
		j := 0
		if strings.HasPrefix(rest, "p") && len(rest) > 1 && isDigit(rest[1]) {
			j = 1
		}
		k := j
		for k < len(rest) && isDigit(rest[k]) {
			k++
		}
		switch {
		case k > j: // partition digits belong to this device
			b.WriteString(to + rest[j:k])
			s = rest[k:]
		case k == len(rest) || (!isAlnum(rest[k]) && rest[k] != '_'):
			b.WriteString(to) // exact device at a boundary
			s = rest
		default: // /dev/sdab: not this device
			b.WriteString(from)
			s = rest
		}
	}
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || isDigit(c)
}
