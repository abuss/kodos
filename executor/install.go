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
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// parseInstallArgs scans by hand (like selfupdate): positional layers may
// sit anywhere, and Go's flag pkg would strand every flag after the first
// positional.
func parseInstallArgs(args []string) (config, device, root, apkBin, binary string, layers []string, yes, dryRun, wipe bool, err error) {
	root = "/mnt/kodos-target"
	apkBin = "apk"
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("install: %s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch a {
		case "--config":
			if config, err = val(); err != nil {
				return
			}
		case "--device":
			if device, err = val(); err != nil {
				return
			}
		case "--root":
			if root, err = val(); err != nil {
				return
			}
		case "--apk":
			if apkBin, err = val(); err != nil {
				return
			}
		case "--binary":
			if binary, err = val(); err != nil {
				return
			}
		case "--yes":
			yes = true
		case "--force-wipe":
			wipe = true
		case "--dry-run":
			dryRun = true
		default:
			if strings.HasPrefix(a, "-") {
				err = fmt.Errorf("install: unknown flag %s (usage: kodos install [--config DIR|FILE.lua] [layer.lua ...] [--device /dev/sdX] [--root DIR] [--binary PATH] [--yes] [--force-wipe] [--dry-run])", a)
				return
			}
			layers = append(layers, a) // positionals are config layers
		}
	}
	return config, device, root, apkBin, binary, layers, yes, dryRun, wipe, nil
}

func cmdInstall(args []string) error {
	config, device, root, apkBin, binary, layers, yes, dry, wipe, err := parseInstallArgs(args)
	if err != nil {
		return err
	}
	entry, confDir, err := resolveConfig(config)
	if err != nil {
		return err
	}
	if device == "" {
		device = configTreeDevice(entry, layers, confDir)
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
		// /proc/self/mountinfo (not the top-level /proc/mountinfo, which is
		// absent on some kernels' procfs — the live Alpine 3.24.4 media hit
		// exactly that); same content, and it is the reading process's view.
		bi, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			return fmt.Errorf("install: cannot read /proc/self/mountinfo: %w", err)
		}
		for _, d := range bootedDisks(string(bi)) {
			if d == parentDisk(device) {
				return fmt.Errorf("%s is mounted on this running system (%s in use): refusing to wipe the disk we are on", device, d)
			}
		}
		if !yes {
			if wipe {
				fmt.Printf("\nkodos install --force-wipe: the partition table AND every filesystem signature on %s are destroyed, then the config's layout is written. EVERYTHING on %s is lost.\nType the device path (%s) to continue: ", device, device, device)
				ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				if strings.TrimSpace(ans) != device {
					return fmt.Errorf("aborted")
				}
			} else {
				fmt.Printf("\nkodos install: partition/format on %s.\nAn existing kodos partition table is kept; on a foreign table other\npartitions are left alone but named ones may still be formatted. ALL data\non the partitions named by the config on %s will be destroyed.\nType yes to continue: ", device, device)
				ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				if strings.TrimSpace(ans) != "yes" {
					return fmt.Errorf("aborted")
				}
			}
		}
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := apply(applyOpts{config: config, dryRun: dry, root: root, apkBin: apkBin, layers: layers, device: device, inplace: false, wipe: wipe}); err != nil {
		return err
	}
	if dry {
		fmt.Printf("dry-run done: nothing was written to %s\n", device)
		return nil
	}
	// media installs seed the kodos binary into the new generation: no repo
	// package delivers it yet (the payload IS the package). Written BEFORE
	// unmount; the generation tree is what boots.
	if binary != "" {
		gens := generations(root)
		if len(gens) == 0 {
			return fmt.Errorf("install --binary: no generation under %s after apply??", root)
		}
		dst := filepath.Join(root, "kod", "generation", strconv.Itoa(gens[len(gens)-1]), "usr", "bin", "kodos")
		if err := seedBinary(binary, dst); err != nil {
			return err
		}
		fmt.Printf("seeded %s -> %s\n", binary, dst)
	}
	// stage the machine's own config where its future applies read it
	// (the default /etc/kodos/config.lua), exactly like the secrets sidecar
	// below. A config that already writes that path via its files section
	// wins; a DIR/layered entry is left to the config's own sibling-embed.
	if err := stageConfig(root, entry, config); err != nil {
		return err
	}
	// the secrets sidecar must live where the machine's own future applies
	// read it (next to the target's config), same as the old script did
	if secrets := filepath.Join(confDir, "secrets.json"); lexists(secrets) {
		dst := filepath.Join(root, "etc", "kodos", "secrets.json")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := copyFile(secrets, dst, 0o600); err != nil {
			return err
		}
		fmt.Printf("staged secrets -> %s (0600)\n", dst)
	}
	run("sync")
	if root != "/" {
		run("umount", "-R", root) // best effort, mirrors the old script
	}
	fmt.Printf("installed. reboot, boot the kodos generation, then self-manage:\n  kodos status; edit %s; kodos apply\n", entry)
	return nil
}

// seedBinary: copy a payload binary into a generation tree (media
// installs). Refuses same-file sources.
func seedBinary(src, dst string) error {
	sAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if sAbs == dst {
		return nil
	}
	return copyFile(sAbs, dst, 0o755)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// stageConfig seeds the installed machine's own config into the target root at
// /etc/kodos/config.lua — the exact path day-2 `kodos apply` defaults to — so
// the toolchain left on the machine can actually find its config. (odin
// reinstall 2026-12-05: the config embedded machine-id but never config.lua,
// so the binary was present but blind.) Mirrors the secrets.json staging in
// cmdInstall. A config whose files section already wrote that path during
// apply wins (skipped); a DIR/layered entry is skipped too, because only its
// base resolves to entry and copying just the base would strand sibling()
// layers that were never copied — those configs carry their own embed.
func stageConfig(root, entry, configArg string) error {
	dst := filepath.Join(root, "etc", "kodos", "config.lua")
	if lexists(dst) {
		return nil // config-declared config.lua wins
	}
	if fi, err := os.Stat(configArg); err == nil && fi.IsDir() {
		return nil // layered entry: no single self-contained config to copy
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	fmt.Printf("staged config -> %s\n", strings.TrimPrefix(dst, root))
	if err := copyFile(entry, dst, 0o644); err != nil {
		return err
	}
	// module tree (odin 2026-12-07): config.lua alone stranded
	// require("modules.users")/home.lua, dead-on-arrival for day-2 apply.
	// Mirror every sibling *.lua, relative paths kept; the config's
	// self-location preamble then resolves them under /etc/kodos.
	return copyLuaTree(filepath.Dir(entry), filepath.Join(root, "etc", "kodos"))
}

// copyLuaTree mirrors every *.lua under src into dst (relative paths
// preserved), skipping hidden directories. Non-lua siblings are NOT carried:
// secrets.json has its own 0600 staging path in cmdInstall.
func copyLuaTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != src && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".lua") {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		t := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
			return err
		}
		return copyFile(p, t, 0o644)
	})
}

// configTreeDevice: the target disk from the FULL config tree — parsed by
// the embedded Lua (modules and layers included, comments ignored), so a
// module-layered config discovers its disk like a flat one does. Empty when
// absent, ambiguous (two distinct disks), or unparseable; the caller then
// falls back to the text grep and finally the error.
func configTreeDevice(entry string, layers []string, confDir string) string {
	args := []string{entry}
	for _, l := range layers { // runLuaScript chdirs: absolute required
		if abs, err := filepath.Abs(l); err == nil {
			l = abs
		}
		args = append(args, l)
	}
	out, err := runLuaScript("devdisco.lua", args, confDir)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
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

// bootedDisks: parent disks of every /dev/... source in the mountinfo table
// (read as /proc/self/mountinfo by the install guard). The "in use here" set.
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
