package main

// ops.go — the ops the spike previously refused: storage (partition/format/
// swap/mount), chroot infrastructure (pseudo-fs mounts, chroot sh,
// .post-install scripts), per-distro file rendering (locale/keyboard/
// timezone/modules/service settings), users, services, bootloader.
// All of these need root on a real target; the pure logic (partition
// planning, grub.cfg rendering, settings keys) is unit-checked in selftest.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "),
			err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runOut(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// parseMounts parses /proc/mounts text and returns mountpoint→device map.
// Handles octal-escaped spaces (\040) in fields.
// All entries are kept (tmpfs/bind mounts with non-/ source are valid mountpoints;
// extra refusals are always safe — a false refusal is better than a missed one).
func parseMounts(text string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		m[unescapeMount(f[1])] = unescapeMount(f[0])
	}
	return m
}

// isMounted returns true if device itself or any partition of it (the whole
// disk case: /dev/nbd0 → /dev/nbd0p2, /dev/sda3) appears as a mounted device.
// ponytail: path-based matching only; dm/LVM targets show as /dev/dm-N and
// are not resolved to their underlying disks. Upgrade: compare st_dev of the
// device node against mounted devices' st_dev if dm/LVM support is needed.
func isMounted(device string, mounts map[string]string) bool {
	for _, dev := range mounts {
		if coversDevice(dev, device) {
			return true
		}
	}
	return false
}

// coversDevice: is dev the device itself or one of its kernel partitions?
// Partition naming is the kernel's, not a constant: sd* disks number straight
// onto the disk name (/dev/sda3), while names already ending in a digit take a
// "p" separator (/dev/nvme0n1p2, /dev/nbd0p1, /dev/loop0p1) — the same rule
// generate.lua applies when it emits the format/mount partition paths.
func coversDevice(dev, device string) bool {
	if !strings.HasPrefix(dev, device) {
		return false
	}
	rest := dev[len(device):]
	if rest == "" {
		return true
	}
	if rest[0] == 'p' {
		rest = rest[1:]
	}
	if rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func liveMounts() (map[string]string, error) {
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil, err
	}
	return parseMounts(string(b)), nil
}

// mountedAt / diskBusy read /proc/mounts: the executor must never carve up
// a disk the HOST is using (the config carries the real machine's device
// names; a wrong layer or typo must not nuke the running system).
func mountedTargetAt(target string, mounts map[string]string) (string, bool) {
	dev, ok := mounts[target]
	return dev, ok
}

func unescapeMount(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

func diskBusy(device string, mounts map[string]string) bool {
	return isMounted(device, mounts)
}

// liveSwaps: devices with active swap (/proc/swaps). A partition that IS the
// running system's swap is as live as a mounted one, and /proc/mounts never
// shows it — the bare-metal live stick had the target disk's old swap on.
func liveSwaps() []string {
	b, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return nil
	}
	return parseSwaps(string(b))
}

func parseSwaps(text string) []string {
	var devs []string
	for i, line := range strings.Split(text, "\n") {
		if i == 0 {
			continue // header: Filename Type Size Used Priority
		}
		if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "/dev/") {
			devs = append(devs, f[0])
		}
	}
	return devs
}

// diskInUse: mounted OR active swap on the device itself or any partition of
// it. This is the guard partition_disk runs, so an installer pointed at the
// live stick's own disk cannot get past it.
func diskInUse(device string, mounts map[string]string, swaps []string) bool {
	if isMounted(device, mounts) {
		return true
	}
	for _, sw := range swaps {
		if coversDevice(sw, device) {
			return true
		}
	}
	return false
}

// isMountpoint: different st_dev than the parent (no external tools).
func isMountpoint(path string) bool {
	// dev-compare is blind to same-filesystem bind mounts (the /usr bind
	// of a gen tree lives on the root fs): consult mountinfo instead.
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		var a, p syscall.Stat_t
		if syscall.Lstat(path, &a) != nil || syscall.Lstat(filepath.Dir(path), &p) != nil {
			return false
		}
		return a.Dev != p.Dev
	}
	target := filepath.Clean(path)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		mp := strings.ReplaceAll(f[4], "\\040", " ")
		if mp == target {
			return true
		}
	}
	return false
}

// ---- partition planning (pure, selftested) ----

type partSpec struct {
	Index int
	Name  string
	Size  string // "512MB" | "64GB" | "34GB" | "100%"
	Type  string // esp | linux | linux-swap
}

type partRange struct {
	Index   int
	Name    string
	Start   int64  // MiB
	End     int64  // MiB, inclusive
	PartedF string // semantic type (esp|linux|linux-swap)
	Hint    string // parted fs-type token for mkpart (type-GUID hint)
}

func sizeMiB(size string) (int64, bool) {
	// ponytail: binary rounding (MB==MiB, GB==GiB); GPT tolerates the
	// few-percent slack and no consumer cares about exact byte counts.
	num := strings.TrimRight(size, "ABGMB%")
	isPct := strings.HasSuffix(size, "%")
	n, err := strconv.ParseInt(strings.TrimRight(num, "GMB"), 10, 64)
	if err != nil {
		return 0, false
	}
	switch {
	case isPct:
		return n, true // percent, caller resolves
	case strings.HasSuffix(size, "GB"):
		return n * 1024, true
	default: // MB
		return n, true
	}
}

// planPartitions lays out MiB ranges; "100%" = rest of the disk MINUS the
// explicit sizes that come AFTER it (the latent eszkoz bug: home 100%
// before swap 34G would otherwise leave swap no room and fail parted).
func planPartitions(diskMiB int64, specs []partSpec) ([]partRange, error) {
	var out []partRange
	start := int64(1) // 1MiB alignment
	for i, sp := range specs {
		size, ok := sizeMiB(sp.Size)
		if !ok {
			return nil, fmt.Errorf("partition %s: bad size %q", sp.Name, sp.Size)
		}
		isPct := strings.HasSuffix(sp.Size, "%")
		var end int64
		if isPct {
			if size != 100 {
				return nil, fmt.Errorf("partition %s: only 100%% supported", sp.Name)
			}
			end = diskMiB - 1
			for _, later := range specs[i+1:] {
				lsz, lok := sizeMiB(later.Size)
				if !lok {
					return nil, fmt.Errorf("partition %s: bad size %q", later.Name, later.Size)
				}
				if strings.HasSuffix(later.Size, "%") {
					return nil, fmt.Errorf("partition %s: only one 100%% partition allowed", later.Name)
				}
				end -= lsz
			}
		} else {
			end = start + size - 1
		}
		if end <= start {
			return nil, fmt.Errorf("partition %s: no room on a %dMiB disk (start %d, end %d)",
				sp.Name, diskMiB, start, end)
		}
		pfs := map[string]string{"esp": "esp", "linux": "linux", "linux-swap": "linux-swap"}[sp.Type]
		if pfs == "" {
			pfs = "linux"
		}
		// NOTE: these are semantic types; parted's mkpart wants an actual
		// fs-type as the type-GUID hint (esp=fat32+flag, linux=ext4-ish
		// data, linux-swap is itself a parted token). Real filesystems are
		// made by the format ops; the hint only sets the right GPT type.
		hint := map[string]string{"esp": "fat32", "linux": "ext4",
			"linux-swap": "linux-swap"}[pfs]
		if hint == "" {
			hint = "ext4"
		}
		out = append(out, partRange{Index: sp.Index, Name: sp.Name, Start: start, End: end, PartedF: pfs, Hint: hint})
		start = end + 1
	}
	return out, nil
}

func specsFromAction(act map[string]any) ([]partSpec, error) {
	raw, _ := act["partitions"].([]any)
	if len(raw) == 0 {
		return nil, fmt.Errorf("partition_disk: no partitions[] in action (schema_version too old?)")
	}
	var specs []partSpec
	for _, r := range raw {
		m, _ := r.(map[string]any)
		idx, _ := m["index"].(float64)
		sp := partSpec{Index: int(idx), Name: field(m, "name"),
			Size: field(m, "size"), Type: field(m, "type")}
		if sp.Name == "" || sp.Size == "" {
			return nil, fmt.Errorf("partition_disk: incomplete partition entry")
		}
		specs = append(specs, sp)
	}
	return specs, nil
}

// grubEntry: one boot menu entry per generation; dir is the ESP-relative
// directory holding that generation's kernel+initramfs ("" = ESP root).
// initName is the initrd file name in that dir: Alpine images are
// initramfs-<kver>, arch images initramfs-<flavor>.img, deb ships the
// kernel's prebuilt initrd.img-<abi>. kern+date (#8) only decorate the
// menu title: picking a rollback entry by number alone is guesswork.
type grubEntry struct {
	gen      int
	kver     string
	dir      string
	initName string
	kern     string
	date     string
}

// bootCmdline is the one kernel command line both boot managers render:
// root by UUID (grub reads it natively, systemd-boot passes options
// verbatim), plus the stashed kernel arguments.
func bootCmdline(uuid string, args []string) string {
	cmdline := fmt.Sprintf("root=UUID=%s ro", uuid)
	if len(args) > 0 {
		cmdline += " " + strings.Join(args, " ")
	}
	return cmdline
}

// entryTitle decorates a generation entry identically for both managers.
func entryTitle(en grubEntry) string {
	title := fmt.Sprintf("Kodos generation %d", en.gen)
	if en.kern != "" || en.date != "" {
		title += " (" + strings.Join(nonEmpty(en.kern, en.date), ", ") + ")"
	}
	return title
}

// renderLoaderConf and renderLoaderEntry are the systemd-boot (#78) twin
// of renderGrubCfg, pure and selftested. Entry files sort lexically
// (g10 before g9), so loader.conf pins the CURRENT generation by name as
// default. No bootctl, no NVRAM variables: the op places the loader EFI
// binary on the ESP instead (placeSystemdBoot).
func renderLoaderConf(timeout, curGen int) string {
	return fmt.Sprintf("default=kodos-g%d.conf\ntimeout=%d\n", curGen, timeout)
}

func renderLoaderEntry(en grubEntry, cmdline string) string {
	return fmt.Sprintf("title %s\nlinux %s/vmlinuz-%s\ninitrd %s/%s\noptions %s kodos.generation=%d\n",
		entryTitle(en), en.dir, en.kver, en.dir, en.initName, cmdline, en.gen)
}

// bootloaderType decides which boot manager the op maintains. generate.lua
// emits the config's type; the rollback stream (bootloaderAction) carries
// none, so fall back to what the ESP actually holds — systemd-boot iff its
// EFI binary was placed there, grub otherwise (kodos's historical default).
func bootloaderType(act map[string]any, espDir string) string {
	if t, ok := act["type"].(string); ok && t != "" {
		return t
	}
	if _, err := os.Stat(filepath.Join(espDir, "EFI", "systemd", "systemd-bootx64.efi")); err == nil {
		return "systemd-boot"
	}
	return "grub"
}

// renderGrubCfg is pure (selftested): ESP-relative kernel paths (vfat,
// grub reads it natively), root by UUID, serialized terminals so the
// qemu -nographic console shows the boot. Current generation first
// (set default=0), every other surviving generation after it.
func renderGrubCfg(timeout int, uuid string, args []string, entries []grubEntry) string {
	cmdline := bootCmdline(uuid, args)
	// GRUB accepts the physical console keyboard ALWAYS: serial-only input
	// left bare-metal users unable to select or edit generation entries
	// (odin 2026-11-26). Output to serial too so qemu -nographic still works.
	var b strings.Builder
	fmt.Fprintf(&b, `set default=0
set timeout=%d
serial --unit=0 --speed=115200
terminal_input serial console
terminal_output serial console
`, timeout)
	for _, en := range entries {
		// the entry names its generation: the kodos-gen initcpio hook (arch)
		// binds that generation's usr, making the grub menu a real
		// generation chooser instead of a kernel chooser
		title := entryTitle(en)
		fmt.Fprintf(&b, `menuentry '%s' {
	linux %s/vmlinuz-%s %s kodos.generation=%d
	initrd %s/%s
}
`, title, en.dir, en.kver, cmdline, en.gen, en.dir, en.initName)
	}
	return b.String()
}

func nonEmpty(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// genDecor decorates a GRUB menu title (#8) from the generation's own
// metadata: kernel pin ("linux-7.3.6-arch1-1") and creation timestamp,
// shortened to minute precision. Empty strings when the metadata cannot
// be read: an unadorned "Kodos generation N" still boots.
func genDecor(genDir string) (kern, date string) {
	p := filepath.Join(genDir, "generation.json")
	if b, err := os.ReadFile(p); err == nil {
		var m struct {
			Kernel    string `json:"kernel"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal(b, &m) == nil {
			kern, date = m.Kernel, m.Timestamp
		}
	}
	if date == "" {
		if st, err := os.Stat(p); err == nil {
			date = st.ModTime().Format("2006-01-02 15:04")
		}
	} else if t, err := time.Parse(time.RFC3339, date); err == nil {
		date = t.Local().Format("2006-01-02 15:04")
	}
	return kern, date
}

// settingsKey: neutral snake_case -> sshd-style CamelCase keys (pure,
// selftested). Honest limit: per-service key dialects beyond CamelCase
// need backend settings knowledge (same known limit as the schema).
// uuidToken matches {UUID:<device>} placeholders in write_file content
// (fstab: Lua cannot know UUIDs — the executor formats/mounts the devices
// BEFORE write_file runs, so it resolves them here; guests then mount by
// stable UUID instead of install-time device names like /dev/nbd6p1).
var uuidToken = regexp.MustCompile(`\{UUID:([^}]+)\}`)

// expandUUIDTokens is pure (selftested): uuidOf resolves a device to its
// UUID; any failure aborts (a half-substituted fstab would fail at boot).
func expandUUIDTokens(content string, uuidOf func(string) (string, error)) (string, error) {
	var firstErr error
	out := uuidToken.ReplaceAllStringFunc(content, func(tok string) string {
		if firstErr != nil {
			return tok
		}
		uuid, err := uuidOf(uuidToken.FindStringSubmatch(tok)[1])
		if err != nil {
			firstErr = fmt.Errorf("token %s: %w", tok, err)
			return tok
		}
		return "UUID=" + uuid
	})
	return out, firstErr
}

// machineIdToken is the {MACHINE_ID} placeholder in write_file content. A
// generation tree makes /etc read-only at runtime, so PID1 cannot seed
// /etc/machine-id on first boot; without it dbus-broker's broker child
// ENOENTs on its machine-id read and the whole desktop chain dies (odin
// 2026-12-05). The Arch backend emits the token; the executor resolves it at
// apply time — it is per-host identity, not declarable config, so Lua cannot
// know it (same reason as {UUID:}).
var machineIdToken = regexp.MustCompile(`\{MACHINE_ID\}`)
var machineIdValid = regexp.MustCompile(`^[0-9a-f]{32}$`)

// expandMachineIdTokens is pure (selftested): machineId resolves the host's
// machine id; any failure aborts (a half-written machine-id would fail boot).
// There is no argument to substitute, so a single resolve covers every token.
func expandMachineIdTokens(content string, machineId func() (string, error)) (string, error) {
	if !machineIdToken.MatchString(content) {
		return content, nil
	}
	id, err := machineId()
	if err != nil {
		return content, fmt.Errorf("token {MACHINE_ID}: %w", err)
	}
	if !machineIdValid.MatchString(id) {
		return content, fmt.Errorf("token {MACHINE_ID}: %q is not 32 lowercase hex", id)
	}
	return machineIdToken.ReplaceAllString(content, id), nil
}

// resolveMachineId is pure (selftested): keep an existing valid machine-id
// byte-for-byte (identity must be stable across applies), else mint a new
// one from newId(). Only an absent/corrupt id is regenerated.
func resolveMachineId(existing string, newId func() (string, error)) (string, error) {
	id := strings.TrimSpace(existing)
	if machineIdValid.MatchString(id) {
		return id, nil
	}
	return newId()
}

func settingsKey(k string) string {
	var b strings.Builder
	up := true
	for _, r := range k {
		if r == '_' {
			up = true
			continue
		}
		if up {
			b.WriteString(strings.ToUpper(string(r)))
			up = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// copyTree copies the host directory src into chroot-mapped dst.
// Dirs: 0755; regular files: 0644; symlinks: verbatim (Readlink→Symlink).
// Idempotent: existing files are overwritten, existing links recreated.
func (e *executor) copyTree(act map[string]any) error {
	src := field(act, "src")
	dst := field(act, "dst")
	name := field(act, "name")
	if src == "" || dst == "" {
		return fmt.Errorf("copy_tree: missing src or dst")
	}
	// map dst (target-rooted) into the actual host path under chroot
	hostDst := filepath.Join(e.s.chroot, dst)
	if filepath.Clean(src) == filepath.Clean(hostDst) {
		fmt.Printf("copy_tree %s: src and dst are the same directory, skipping\n", name)
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		// resolve chroot-rooted managed links first (same rule as writeFileTo):
		// a real installed root ships top-level dirs as symlinks into
		// /kod/generation/... whose targets are meaningful ONLY rooted at the
		// chroot — a raw Join MkdirAlls onto the symlink ("file exists") and
		// file writes would dangle to the host's /kod. Scratch tmpfs roots
		// never carry such links; that masked this until ordering put copy
		// after a populated-root mount (paste round 2, 2026-11-14).
		target := e.s.chrootResolve(filepath.Join(hostDst, rel))
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("replace symlink %s: %w", target, err)
			}
			return os.Symlink(link, target)
		default:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(target, b, 0o644)
		}
	})
}

// ---- op handlers ----

// ---- existing-table inspection (pure, tested) ----

// existingPartitions: the partition device nodes sfdisk -d reports for device.
// Read from the dump, never constructed: sd* disks number /dev/sda1 while
// nvme/nbd/loop number /dev/nvme0n1p1, and a guard that assumes one form
// refuses the other forever (bare-metal field round 2026-11-20).
func existingPartitions(dump, device string) []string {
	var found []string
	for _, line := range strings.Split(dump, "\n") {
		name := strings.TrimSpace(strings.SplitN(line, ":", 2)[0])
		if name == "" || name == device || !coversDevice(name, device) {
			continue
		}
		found = append(found, name)
	}
	return found
}

// existingPartitionNames: the GPT names in an sfdisk -d dump. The flow sets
// them (parted mkpart <name>), so they tell an existing kodos layout apart
// from somebody else's disk that happens to have the right partition count.
func existingPartitionNames(dump string) []string {
	const marker = `name="`
	var names []string
	for _, line := range strings.Split(dump, "\n") {
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		rest := line[i+len(marker):]
		if j := strings.Index(rest, `"`); j >= 0 {
			names = append(names, rest[:j])
		}
	}
	return names
}

// layoutDecision: an existing table is kept ONLY when it IS the config's
// layout — the same partitions and every planned name. Anything else (foreign
// disk, half-done table) is refused, with why naming what was found.
func layoutDecision(dump, device string, specs []partSpec) (keep bool, why string) {
	found := existingPartitions(dump, device)
	if len(found) != len(specs) {
		return false, fmt.Sprintf("%d partitions [%s], config lays out %d",
			len(found), strings.Join(found, " "), len(specs))
	}
	names := existingPartitionNames(dump)
	for _, sp := range specs {
		if !nameListHas(names, sp.Name) {
			return false, fmt.Sprintf("no partition named %q among [%s]",
				sp.Name, strings.Join(names, " "))
		}
	}
	return true, ""
}

func nameListHas(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// wipeDisk: destroy the partition table and every signature on the disk, so
// mklabel starts from bare metal. Reached only through the wipe field the
// installers inject; kodos apply streams never carry it.
func (e *executor) wipeDisk(device string) error {
	// Stale partition superblocks sit far from the disk head: wiping only the
	// whole-disk signatures + the first MiBs leaves them, and a new layout
	// reusing the same offsets inherits a foreign fs (bare-metal round
	// 2026-11-26: format hit old fs + old backup GPT after --force-wipe).
	// Wipe every existing partition first, while its node still exists.
	// sfdisk reads the on-disk table, not the kernel's possibly stale view.
	if dump, err := runOut("sfdisk", "-d", device); err == nil {
		for _, p := range existingPartitions(dump, device) {
			if out, err := runOut("wipefs", "-a", p); err != nil {
				return fmt.Errorf("wipefs -a %s: %w: %s", p, err, out)
			}
		}
	} else {
		// A corrupt table is exactly when sfdisk refuses to dump — but the
		// kernel's partition nodes still address real disk regions, so
		// best-effort clear those signatures too before wiping the table.
		for _, pat := range []string{device + "[0-9]*", device + "p[0-9]*"} {
			parts, _ := filepath.Glob(pat)
			for _, p := range parts {
				_ = run("wipefs", "-a", p)
			}
		}
	}
	if out, err := runOut("wipefs", "-a", device); err != nil {
		return fmt.Errorf("wipefs -a %s: %w: %s", device, err, out)
	}
	// Zero the head AND the tail: a surviving backup GPT at end-of-disk lures
	// parted/fdisk into "primary corrupt, backup OK" recovery over a layout
	// that was supposed to be gone.
	if err := run("dd", "if=/dev/zero", "of="+device, "bs=1M", "count=8", "conv=notrunc,sync"); err != nil {
		return err
	}
	if sz, err := runOut("blockdev", "--getsz", device); err == nil {
		if sectors, aerr := strconv.ParseInt(strings.TrimSpace(sz), 10, 64); aerr == nil {
			if seek, ok := tailZeroSeekSectors(sectors); ok {
				if err := run("dd", "if=/dev/zero", "of="+device, "bs=512",
					"count=16384", "seek="+strconv.FormatInt(seek, 10), "conv=notrunc,sync"); err != nil {
					return err
				}
			}
		}
	}
	// The kernel must forget the old table or later ops format stale /dev/sdaN
	// nodes at stale offsets: blockdev ships with util-linux (the installer
	// already requires it); partprobe stays best-effort for older sticks.
	_ = run("blockdev", "--rereadpt", device)
	_ = run("partprobe", device)
	fmt.Printf("%s: partition table + signatures wiped\n", device)
	return nil
}

// tailZeroSeekSectors: dd seek (bs=512) covering the last 8MiB of a disk of
// sz 512-byte sectors, false when the disk is too small for a separate tail.
func tailZeroSeekSectors(sz int64) (int64, bool) {
	const window = 16384 // 8 MiB in 512-byte sectors
	if sz <= window {
		return 0, false
	}
	return sz - window, true
}

func (e *executor) partitionDisk(act map[string]any) error {
	device := field(act, "device")
	if !strings.HasPrefix(device, "/dev/") {
		return fmt.Errorf("partition_disk: %q is not a device path", device)
	}
	mounts, err := liveMounts()
	if err != nil {
		return fmt.Errorf("cannot read /proc/mounts, refusing to partition disk %s: %w", device, err)
	}
	if diskInUse(device, mounts, liveSwaps()) {
		return fmt.Errorf("refusing to partition in-use disk %s (mounted or active swap)", device)
	}
	specs, err := specsFromAction(act)
	if err != nil {
		return err
	}
	if act["wipe"] == true {
		// Only the installers inject this field; generate.lua never emits it, so
		// a kodos apply stream can never destroy a partition table.
		if err := e.wipeDisk(device); err != nil {
			return err
		}
	} else if out, err := runOut("sfdisk", "-d", device); err == nil && strings.Contains(out, "label:") {
		// idempotent ONLY when the table already IS the config's layout; a
		// foreign or half-done table is never auto-replaced.
		keep, why := layoutDecision(out, device, specs)
		if keep {
			fmt.Printf("%s already partitioned: leaving alone\n", device)
			return nil
		}
		return fmt.Errorf("%s has a partition table that is not the config's layout: %s — clear it (wipefs -a %s) or install with --force-wipe",
			device, why, device)
	}
	if err := run("parted", "-s", device, "mklabel", field(act, "table")); err != nil {
		return err
	}
	out, err := runOut("parted", "-sm", device, "unit", "MiB", "print")
	if err != nil {
		return err
	}
	var diskMiB int64
	for _, line := range strings.Split(out, "\n") {
		// machine format (-sm): the disk line is "<device>:<size>MiB:..."
		if rest, ok := strings.CutPrefix(line, device+":"); ok {
			sizeField := strings.Split(rest, ":")[0]
			f, err := strconv.ParseFloat(strings.TrimSuffix(sizeField, "MiB"), 64)
			if err != nil {
				return fmt.Errorf("cannot parse disk size: %q", line)
			}
			diskMiB = int64(f)
		}
	}
	if diskMiB == 0 {
		return fmt.Errorf("disk size not found for %s", device)
	}
	ranges, err := planPartitions(diskMiB, specs)
	if err != nil {
		return err
	}
	for _, r := range ranges {
		if err := run("parted", "-s", device, "mkpart", r.Name, r.Hint,
			fmt.Sprintf("%dMiB", r.Start), fmt.Sprintf("%dMiB", r.End)); err != nil {
			return err
		}
		if r.PartedF == "esp" {
			if err := run("parted", "-s", device, "set", strconv.Itoa(r.Index), "esp", "on"); err != nil {
				return err
			}
		}
		fmt.Printf("%s: %s %s %dMiB-%dMiB\n", device, r.Name, r.PartedF, r.Start, r.End)
	}
	return nil
}

func (e *executor) formatPartition(act map[string]any) error {
	part := field(act, "partition")
	mounts, err := liveMounts()
	if err != nil {
		return fmt.Errorf("cannot read /proc/mounts, refusing to format %s: %w", part, err)
	}
	if isMounted(part, mounts) {
		return fmt.Errorf("refusing to format mounted target %s", part)
	}
	fs := field(act, "filesystem")
	if out, _ := runOut("blkid", "-o", "value", "-s", "TYPE", part); existingBlocksFormat(out, fs) {
		// never re-mkfs a live partition — but a fs torn by an earlier
		// crashed run would poison later ops with mysterious I/O errors,
		// so repair the fs we are about to reuse
		return repairFS(out, part)
	}
	switch fs {
	case "ext4":
		return run("mkfs.ext4", "-q", part)
	case "vfat":
		return run("mkfs.vfat", "-F", "32", part)
	case "btrfs":
		if err := run("mkfs.btrfs", "-f", "-q", part); err != nil {
			return err
		}
		return createSubvolumes(part, act)
	default:
		return fmt.Errorf("format: unsupported filesystem %q", fs)
	}
}

// createSubvolumes materializes config-declared btrfs subvolumes on a
// freshly formatted partition (an existing btrfs skips the whole op via the
// blkid guard above). default_subvol makes root=UUID at boot mount the "/"
// subvolume without any rootflags kopt.
// ponytail: subvols appear only at fresh mkfs; adding one to an existing
// btrfs fs needs a mount+create diff pass before that use-case matters.
func createSubvolumes(part string, act map[string]any) error {
	raw, _ := act["subvols"].([]any)
	if len(raw) == 0 {
		return nil
	}
	dir, err := os.MkdirTemp("", "kodos-subvol")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	if err := run("mount", part, dir); err != nil {
		return err
	}
	defer run("umount", dir)
	for _, v := range raw {
		name, _ := v.(string)
		if err := run("btrfs", "subvolume", "create", filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if dflt, _ := act["default_subvol"].(string); dflt != "" {
		return run("btrfs", "subvolume", "set-default", filepath.Join(dir, dflt))
	}
	return nil
}

// existingBlocksFormat: does the filesystem blkid found on the partition
// protect it from re-formatting? A stale SWAP signature (crashed-run
// leftover, stray mkswap) is not user data: the config says this partition
// is a real fs, so format over it (self-heal; real bare-metal round
// 2026-11-16). Anything that is an actual filesystem — incl. foreign types —
// stays protected.
func existingBlocksFormat(existing, want string) bool {
	if existing == "" {
		return false
	}
	if existing == "swap" && (want == "ext4" || want == "vfat") {
		return false
	}
	return true
}

// mkswapDestroysRealFS: the swap-designated partition carries data a
// silent mkswap would erase; refuse and let the operator decide.
func mkswapDestroysRealFS(existing string) bool {
	return existing != "" && existing != "swap"
}

// repairFS: preen-check an existing filesystem before reusing it. fsck
// exit 0=clean 1=repaired 2=repaired,reboot — all fine. >=4 uncorrected:
// hard error, do NOT build a generation on a broken fs. Unknown host:
// if the fsck tool is not installed, proceed as before.
func repairFS(fstype, part string) error {
	var tool string
	switch fstype {
	case "vfat":
		tool = "fsck.vfat"
	case "ext2", "ext3", "ext4":
		tool = "e2fsck"
	default:
		return nil // swap etc: nothing to check
	}
	if _, err := exec.LookPath(tool); err != nil {
		return nil
	}
	// dosfsck -a is timid: it SKIPS the fixes that matter (broken LFN
	// fragments stay, and every later op hitting that dir gets EIO).
	// -y answers yes to every repair.
	args := []string{"-y", part}
	if tool == "e2fsck" {
		args = []string{"-p", part} // preen
	}
	out, err := exec.Command(tool, args...).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		// fsck exits are bitmasks: 1/2/3 (repaired) pass; 4 uncorrected,
		// 8 operational, 16 usage = cannot trust this fs, hard error
		if bad := ee.ExitCode() & (4 | 8 | 16); bad != 0 {
			return fmt.Errorf("format: %s cannot repair %s (exit %d):\n%s\nthe on-disk fs is too damaged to reuse: run vm/run.sh fresh",
				tool, part, ee.ExitCode(), strings.TrimSpace(string(out)))
		}
	} else if err != nil {
		return err
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		fmt.Printf("format: %s repaired %s (%s)\n", tool, part, strings.ReplaceAll(s, "\n", "; "))
	}
	return nil
}

func (e *executor) createSwap(act map[string]any) error {
	part := field(act, "partition")
	mounts, err := liveMounts()
	if err != nil {
		return fmt.Errorf("cannot read /proc/mounts, refusing to create swap %s: %w", part, err)
	}
	if isMounted(part, mounts) {
		return fmt.Errorf("refusing to format mounted target %s (swap)", part)
	}
	if out, _ := runOut("blkid", "-o", "value", "-s", "TYPE", part); out == "swap" {
		return nil
	} else if mkswapDestroysRealFS(out) {
		return fmt.Errorf("create_swap: %s carries a %s filesystem; refusing to mkswap over data", part, out)
	}
	return run("mkswap", part)
}

func (e *executor) mount(act map[string]any) error {
	part, point := field(act, "partition"), field(act, "point")
	target := filepath.Join(e.s.chroot, point)
	mounts, err := liveMounts()
	if err != nil {
		return fmt.Errorf("cannot read /proc/mounts, refusing to mount %s: %w", target, err)
	}
	if dev, ok := mountedTargetAt(target, mounts); ok {
		fmt.Printf("mount %s: already mounted, skipping\n", target)
		if point == "/" {
			// R2: rootPart must be set even on skip (bootloader UUID path);
			// use the LIVE device from /proc/mounts, not the config's name:
			// stale config device names are not blkid-resolvable.
			if dev != part {
				fmt.Printf("mount /: config names %s but live device is %s — using the live one\n", part, dev)
			}
			e.rootPart = dev
		}
		return nil
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	// live/installer kernels do not always autoload the fs driver at mount
	// time (busybox mount then fails EINVAL); ask kmod first, best effort.
	if fsType, _ := runOut("blkid", "-o", "value", "-s", "TYPE", part); fsType != "" {
		run("modprobe", fsType)
	}
	mountArgs := []string{}
	// Pseudo filesystems (tmpfs /tmp) have no device for blkid to type;
	// name their type explicitly instead of relying on fstab lookup.
	if fs := field(act, "filesystem"); fs != "" {
		mountArgs = append(mountArgs, "-t", fs)
	}
	mountArgs = append(mountArgs, "-o", field(act, "options"), part, target)
	if err := run("mount", mountArgs...); err != nil {
		return err
	}
	if point == "/" {
		e.rootPart = part
	}
	return nil
}

// ---- chroot infrastructure (root only) ----

func (e *executor) ensureChrootMounts() error {
	if e.chrootMounted {
		return nil
	}
	for _, name := range []string{"proc", "sys", "dev", "run"} {
		mp := filepath.Join(e.s.chroot, name)
		if _, err := os.Readlink(mp); err == nil && !dirExists(mp) {
			os.Remove(mp) // dangling generation link: mountpoints must be real dirs
		}
		if err := os.MkdirAll(mp, 0o755); err != nil {
			return err
		}
	}
	if !isMountpoint(filepath.Join(e.s.chroot, "proc")) {
		if err := run("mount", "-t", "proc", "proc", filepath.Join(e.s.chroot, "proc")); err != nil {
			return err
		}
	}
	for _, src := range []string{"/sys", "/dev"} {
		target := filepath.Join(e.s.chroot, strings.TrimPrefix(src, "/"))
		if !isMountpoint(target) {
			if err := mountRetry("--rbind", src, target); err != nil {
				return err
			}
			run("mount", "--make-rslave", target)
		}
	}
	runTarget := filepath.Join(e.s.chroot, "run")
	if !isMountpoint(runTarget) {
		if err := run("mount", "-t", "tmpfs", "tmpfs", runTarget); err != nil {
			return err
		}
	}
	resolv := filepath.Join(e.s.chroot, "etc/resolv.conf")
	if !lexists(resolv) {
		b, err := os.ReadFile("/etc/resolv.conf")
		if err == nil {
			os.WriteFile(resolv, b, 0o644)
		}
	}
	e.chrootMounted = true
	return nil
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// mountRetry: rbind mounts intermittently fail here with
// "move_mount() failed: No space left on device" (#29) while the mount
// table is nearly empty and the identical manual command succeeds seconds
// later: util-linux's new-mount-API path (or transient kernel vfsmount
// accounting) wedges briefly. Bounded retry with backoff, then the
// original error.
func mountRetry(args ...string) error {
	return retryAttempts(func() error { return run("mount", args...) })
}

// retryAttempts: 5 tries, 200ms doubling backoff (0.2+0.4+0.8+1.6s max
// stall). Split out so the policy is unit-testable without a mount.
func retryAttempts(attempt func() error) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = attempt(); err == nil {
			return nil
		}
		time.Sleep(time.Duration(200*(1<<i)) * time.Millisecond)
	}
	return err
}

func (e *executor) umountChroot() {
	if e.s.chroot == "/" {
		return // on-machine run: ensureChrootMounts created no new mounts (all four already mountpoints), so unmount nothing
	}
	for _, name := range []string{"run", "dev", "sys", "proc"} {
		mp := filepath.Join(e.s.chroot, name)
		// NEVER propagate unmounts outward: systemd shares /, and an rbind
		// copy of /dev that stays shared will take the HOST's /dev/pts down
		// with umount -R (killed every pty on the machine once).
		run("mount", "--make-rprivate", mp)
		exec.Command("umount", "-R", mp).Run() // best-effort
	}
}

// ensureGenChrootMounts binds the kernel API filesystems into a raw generation
// tree for the duration of the hook sweep. The gen tree may not have all
// target dirs (baselayout creates /dev etc via its own hook), so we SKIP any
// that are not yet real directories. We also skip any that are already
// mountpoints (live-machine apply where the gen may be the previous gen with
// live mounts already in place). On partial failure, already-established
// mounts are torn down before returning (umountGenChroot is idempotent via its
// isMountpoint guard), so the caller's defer is only needed for the success path.
func ensureGenChrootMounts(genDir string) error {
	// proc: mount first, then demote (mirror ensureChrootMounts' order)
	if isRealDir(filepath.Join(genDir, "proc")) && !isMountpoint(filepath.Join(genDir, "proc")) {
		if err := run("mount", "-t", "proc", "proc", filepath.Join(genDir, "proc")); err != nil {
			umountGenChroot(genDir) // roll back any earlier mounts
			return fmt.Errorf("gen-chroot mount proc: %w", err)
		}
		run("mount", "--make-rprivate", filepath.Join(genDir, "proc"))
	}
	// sys + dev: rbind, then make-rslave
	for _, src := range []string{"/sys", "/dev"} {
		target := filepath.Join(genDir, strings.TrimPrefix(src, "/"))
		if !isRealDir(target) || isMountpoint(target) {
			continue
		}
		if err := mountRetry("--rbind", src, target); err != nil {
			umountGenChroot(genDir)
			return fmt.Errorf("gen-chroot rbind %s: %w", src, err)
		}
		run("mount", "--make-rslave", target)
	}
	// run: fresh tmpfs (private by default — no --make-rprivate needed)
	if isRealDir(filepath.Join(genDir, "run")) && !isMountpoint(filepath.Join(genDir, "run")) {
		if err := run("mount", "-t", "tmpfs", "tmpfs", filepath.Join(genDir, "run")); err != nil {
			umountGenChroot(genDir)
			return fmt.Errorf("gen-chroot mount run: %w", err)
		}
	}
	return nil
}

// umountGenChroot tears down the API mounts ensureGenChrootMounts created.
// Called unconditionally (defer) after the hook sweep — same rprivate-first,
// -R-after discipline as umountChroot to avoid propagating unmounts outward.
func umountGenChroot(genDir string) {
	for _, name := range []string{"run", "dev", "sys", "proc"} {
		mp := filepath.Join(genDir, name)
		if !isMountpoint(mp) {
			continue // not mounted by us (dir absent or already-live mount)
		}
		run("mount", "--make-rprivate", mp)
		exec.Command("umount", "-R", mp).Run() // best-effort
	}
}

// chrootSh / chrootExecScript run in an EXPLICIT root dir. When dir is the
// live chroot, the kernel API filesystems are mirrored first via
// ensureChrootMounts. When dir is a raw generation tree, the caller
// (runPostInstalls) has already called ensureGenChrootMounts + deferred
// umountGenChroot: hooks get a proper chroot with /proc,/dev,/sys,/run so
// that boot-critical post-install steps (busybox --install creates /sbin/init
// + all applets; openrc rc-update links; kernel depmod) have the kernel
// interfaces they need.
func (e *executor) chrootSh(dir, script string) error {
	if dir == e.s.chroot {
		if err := e.ensureChrootMounts(); err != nil {
			return err
		}
	}
	cmd := exec.Command("chroot", dir, "/bin/sh", "-l", "-c", script)
	cmd.Dir = dir // the inode becomes "/" after chroot(2)
	// NOT the host's PATH: it lacks /bin,/sbin,/usr/sbin (Arch host) and
	// points at host-only dirs — chrooted scripts must resolve against the
	// target's own layout (busybox applets live in /bin,/sbin).
	cmd.Env = []string{"PATH=/sbin:/bin:/usr/sbin:/usr/bin", "HOME=/", "TERM=dumb"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// chrootShOut runs a chrooted command capturing combined output (for
// idempotence checks like rc-update's "already been added").
func (e *executor) chrootShOut(script string) (string, error) {
	if err := e.ensureChrootMounts(); err != nil {
		return "", err
	}
	cmd := exec.Command("chroot", e.s.chroot, "/bin/sh", "-l", "-c", script)
	cmd.Dir = e.s.chroot
	cmd.Env = []string{"PATH=/sbin:/bin:/usr/sbin:/usr/bin", "HOME=/", "TERM=dumb"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// genChrootSh runs a script chrooted into the ACTIVE generation tree.
// The live root is a bag of top-level symlinks (/usr -> current/usr),
// which breaks realpath-following tools: mkinitfs' lddtree staged the
// hardlinked real files under /kod/... and left relative SONAME links
// (/usr/lib/libblkid.so.1 -> libblkid.so.1.1.0) DANGLING inside the
// initramfs -> "Error loading shared library" panic path. Inside the
// generation tree every dir is real and files are hardlinks, so paths
// resolve like a vanilla root. Its /etc entries hardlink into the gen's
// etc_store; the kod bind keeps /kod-rooted paths (current aliases, cpio
// staging) resolvable inside the tree.
func (e *executor) genChrootSh(script string) error {
	// NOT ".../current": that symlink targets /kod/generation/N which is
	// chroot-rooted and would resolve against the HOST from out here.
	gen := filepath.Join(e.s.chroot, "kod/generation", strconv.Itoa(e.meta.Generation))
	if !dirExists(gen) {
		return fmt.Errorf("genChrootSh: no activated generation at %s", gen)
	}
	if err := e.ensureChrootMounts(); err != nil { // live-root mounts to mirror in
		return err
	}
	var binds []string
	bind := func(name string) error {
		src := filepath.Join(e.s.chroot, name)
		dst := filepath.Join(gen, name)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		if err := mountRetry("--rbind", src, dst); err != nil {
			return err
		}
		run("mount", "--make-rprivate", dst) // never propagate umounts outward
		binds = append(binds, dst)
		return nil
	}
	for _, n := range []string{"kod", "proc", "sys", "dev", "run"} {
		if err := bind(n); err != nil {
			for _, b := range binds {
				run("mount", "--make-rprivate", b)
				exec.Command("umount", "-R", b).Run()
			}
			return err
		}
	}
	defer func() {
		for _, b := range binds {
			run("mount", "--make-rprivate", b)
			exec.Command("umount", "-R", b).Run() // best-effort
		}
	}()
	cmd := exec.Command("chroot", gen, "/bin/sh", "-l", "-c", script)
	cmd.Dir = gen
	cmd.Env = []string{"PATH=/sbin:/bin:/usr/sbin:/usr/bin", "HOME=/", "TERM=dumb"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// runPostInstalls executes package scriptlets chrooted into the generation
// tree, at CREATE time (main.go): Alpine's .pre-install/.post-install files
// AND arch's .INSTALL function libraries (archInstallDispatch). Scriptlets run
// with CWD = the install root (`/` inside the chroot: chrootSh/chrootExecScript
// set cmd.Dir), because they use root-relative paths — archlinux-keyring's
// post_install touches usr/bin/pacman-key.
// The gen tree gets proper API filesystem mounts (/proc,/dev,/sys,/run) for the
// duration of the hook sweep: busybox's post-install calls
// `/bin/busybox --install -s` which creates all applet symlinks including
// /sbin/init, /bin/sh, etc.; openrc's post-install uses /bin/sh; kernel
// hooks use depmod. Without these mounts some hooks silently skip steps,
// leaving an unrunnable generation. Mounts are torn down unconditionally
// after the sweep (rprivate-first, umount -R, same discipline as
// umountChroot). The scripts live in the store (outside the gen tree),
// so each is staged at <genDir>/tmp/.kodos-hook-<pkg>-<kind>.sh (0755) —
// the arch .INSTALL dispatch at <genDir>/tmp/.kodos-install-<pkg>.sh —
// executed, then removed.
func (e *executor) runPostInstalls(genDir string, toInstall map[string]string) error {
	names := make([]string, 0, len(toInstall))
	for p := range toInstall {
		names = append(names, p)
	}
	slices.Sort(names)
	if i := slices.Index(names, "busybox"); i > 0 { // provides /bin/sh for the rest
		names = append([]string{"busybox"}, append(names[:i:i], names[i+1:]...)...)
	}
	if err := os.MkdirAll(filepath.Join(genDir, "tmp"), 0o755); err != nil {
		return err
	}
	// merged-usr aliases (bin/sbin/lib -> /kod/generation/current/usr/*, the
	// shape createGeneration writes for merged-usr packages) are kod-rooted
	// absolutes; inside this tree-only chroot nothing makes /kod resolvable
	// and every hook dies on the /bin/sh interpreter (odin 2026-12-13:
	// ENOENT twice — shebang exec + chrootSh fallback). Shadow it in-tree
	// for the sweep: current -> THIS generation, so aliases resolve to the
	// new tree's own tools — first install (no live current to point at)
	// included. Removed after the sweep; activateGeneration skips a kod
	// entry, so even crash residue can never merge into the live /kod.
	shadow := filepath.Join(genDir, "kod", "generation", "current")
	shadowCreated := false
	if !lexists(shadow) {
		if err := os.MkdirAll(filepath.Dir(shadow), 0o755); err != nil {
			return err
		}
		if err := os.Symlink("../..", shadow); err != nil {
			return err
		}
		shadowCreated = true
	}
	defer func() {
		if shadowCreated {
			os.Remove(shadow)
			os.Remove(filepath.Dir(shadow))
			os.Remove(filepath.Join(genDir, "kod")) // rmdir: only when empty
		}
	}()
	if err := ensureGenChrootMounts(genDir); err != nil {
		return fmt.Errorf("gen-chroot mounts: %w", err)
	}
	defer umountGenChroot(genDir) // success path: tear down after the full sweep

	before := e.snapshotRunlevels(genDir) // hooks may rc-update add: protect those entries
	for _, p := range names {
		// apk runs .pre-install before a package's files land and
		// .post-install after; Alpine's pre-install hooks only need
		// busybox adduser/addgroup (landed first), so running both in
		// one sweep is fine — and system users like dbus's messagebus
		// are created ONLY there, nothing else in the package metadata
		// declares them.
		for _, kind := range []string{".pre-install", ".post-install"} {
			script := filepath.Join(e.s.store(), p, toInstall[p], kind)
			if !lexists(script) {
				continue
			}
			content, err := os.ReadFile(script)
			if err != nil {
				return err
			}
			name := ".kodos-hook-" + p + "-" + strings.TrimPrefix(kind, ".") + ".sh"
			if err := e.stageAndRunScript(genDir, name, kind[1:]+": "+p, content); err != nil {
				return fmt.Errorf("%s %s: %w", kind[1:], p, err)
			}
		}
		// arch: .INSTALL sits at the store-entry root (flat tar: .PKGINFO,
		// .INSTALL, payload all together, see unpackArchStream) and is a
		// FUNCTION LIBRARY — sourcing it runs nothing — so replay it through
		// the pacman-style dispatch trailer. Their scriptlets need only
		// /bin/sh, which the busybox-first sweep already provides (and the
		// chrootSh fallback covers it), so the existing order stands.
		if script := filepath.Join(e.s.store(), p, toInstall[p], ".INSTALL"); lexists(script) {
			content, err := os.ReadFile(script)
			if err != nil {
				return err
			}
			name := ".kodos-install-" + p + ".sh"
			if err := e.stageAndRunScript(genDir, name, ".install: "+p,
				archInstallDispatch(content, toInstall[p])); err != nil {
				return fmt.Errorf(".install %s: %w", p, err) // hard-fail: Alpine parity
			}
		}
	}
	hooked := e.snapshotRunlevels(genDir)
	if e.hookRunlevels == nil {
		e.hookRunlevels = map[string]bool{}
	}
	for k := range hooked {
		if !before[k] {
			e.hookRunlevels[k] = true
		}
	}
	// Post-install hooks (busybox addgroup, openrc, pam...) and machine ops
	// (shadow groupadd/useradd) rewrite /etc files INSIDE the gen tree:
	// rename-over tools detach the seeded store link, leaving a standalone
	// real file whose content would drift out of the generation's store.
	// Copy such mutated files back into the generation's mutable etc_store
	// and re-seed the link, so /etc stays store-backed before activation.
	if err := e.syncMutatedEtc(filepath.Join(genDir, "etc"),
		filepath.Join(genDir, "etc")); err != nil {
		return err
	}
	if err := ensureSystemHomeDirs(genDir); err != nil {
		return fmt.Errorf("system home dirs: %w", err)
	}
	return nil
}

// stageAndRunScript is the one stage→exec→fallback body shared by the apk
// scriptlet loop and the arch .INSTALL branch: write content 0755 at
// <genDir>/tmp/<name>, print the progress line, exec it in the gen chroot
// (shebang path), and on failure retry it through chrootSh — the fallback for
// shebang-less or non-exec scripts (/bin/sh exists by now if busybox ran). The
// staged file is removed on every path; a script that fails BOTH paths returns
// the original exec error, so the caller wraps it with its own context.
func (e *executor) stageAndRunScript(genDir, name, progress string, content []byte) error {
	staged := filepath.Join(genDir, "tmp", name)
	if err := os.WriteFile(staged, content, 0o755); err != nil {
		return err
	}
	fmt.Println(progress)
	err := e.chrootExecScript(genDir, "/tmp/"+name)
	if err != nil {
		if err2 := e.chrootSh(genDir, "/tmp/"+name); err2 != nil {
			os.Remove(staged)
			return err
		}
	}
	os.Remove(staged)
	return nil
}

// archInstallDispatch composes an arch .INSTALL store-entry scriptlet into a
// runnable script. pacman never executes an .INSTALL: it sources it (defining
// pre_install/post_install/post_upgrade...) and calls the functions itself with
// the full pkgver-rel as $1. So kodos appends that dispatch trailer, keeping
// the original bytes first and verbatim — a leading #!/bin/sh shebang still
// resolves when chrootExecScript execs the staged file.
func archInstallDispatch(content []byte, version string) []byte {
	trailer := fmt.Sprintf(`
# kodos: an arch .INSTALL is a function library; pacman sources it and calls
# the functions with the full pkgver-rel as $1. kodos rebuilds a fresh
# generation every apply, so the install functions are always the right
# ones — there is no upgrade in this model.
for kodos_fn in pre_install post_install; do
	if command -v "$kodos_fn" >/dev/null 2>&1; then "$kodos_fn" '%s'; fi
done
`, version)
	return append(content, []byte(trailer)...)
}

// checkGenRunnable asserts the generation tree has the minimum boot-critical
// entries: /sbin/init and /bin/sh. Missing either means a package post-install
// hook silently failed to create it (busybox's --install -s creates both).
// Hard-error here — before activation can ever expose the incomplete tree.
// arch/deb (usrmerge): bin/sbin are dir links and init is itself a symlink —
// RAW Lstat merely sees a link's existence even when it points OUT of the
// tree (an absolute /kod-rooted or host-path target); resolve within the
// tree before judging.
func checkGenRunnable(genDir string, n int, distro string) error {
	for _, p := range []string{"sbin/init", "bin/sh"} {
		target := filepath.Join(genDir, p)
		if distro == "arch" || distro == "deb" {
			var err error
			target, err = genTreeResolveSafe(genDir, p)
			if err != nil {
				return fmt.Errorf("generation %d incomplete: /%s invalid symlink: %w", n, p, err)
			}
		}
		if _, err := os.Lstat(target); err != nil {
			return fmt.Errorf("generation %d incomplete: /%s missing after hooks"+
				" (package post-install failure?)", n, p)
		}
	}
	return nil
}

// store. walkEtc is the generation's etc tree to scan; srcEtc is the
// MUTATION-SOURCE side: the LIVE root's etc (hooks used to run there) or —
// create-time contract — walkEtc itself (hooks now run chrooted into the raw
// gen tree, so detached seeded links show up as real files inside it).
func (e *executor) syncMutatedEtc(walkEtc, srcEtc string) error {
	gen := e.s.genDir(e.meta.Generation)
	genSide := walkEtc == srcEtc
	var paths []string
	filepath.WalkDir(walkEtc, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, p)
		}
		return nil
	})
	for _, src := range paths {
		rel, _ := filepath.Rel(walkEtc, src)
		live := filepath.Join(srcEtc, rel)
		st, err := os.Lstat(live)
		if err != nil {
			continue
		}
		if genSide {
			if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
				continue // seeded link intact (writes through it land in the store)
			}
			// A real file at a seeded path = the rename-over detached the
			// store hardlink: cow-copy its content into the store copy and
			// re-hardlink. Hook-created etc files with no store candidate
			// stay unmanaged (activation materializes them).
			cand := ""
			for _, base := range []string{"etc_store", "etc_default"} {
				if c := filepath.Join(gen, base, rel); lexists(c) {
					cand = c
					break
				}
			}
			if cand == "" || sameInode(live, cand) {
				continue
			}
			if !sameContent(cand, live) {
				b, err := os.ReadFile(live)
				if err != nil {
					return fmt.Errorf("etc read %s: %w", rel, err)
				}
				if err := os.WriteFile(cand, b, st.Mode().Perm()); err != nil {
					return fmt.Errorf("etc write store %s: %w", rel, err)
				}
				fmt.Printf("etc re-managed after hooks: %s\n", rel)
			}
			os.Remove(live)
			if err := e.s.hardlink(cand, live); err != nil {
				return fmt.Errorf("etc re-hardlink %s (cand=%s): %w", rel, cand, err)
			}
			continue
		}
		tgt := e.s.storeEntry(src) // the store entry behind the gen link
		if tgt == "" {
			continue // hook-created unmanaged entry
		}
		if ss, err := os.Lstat(tgt); err != nil || ss.Mode()&os.ModeSymlink != 0 {
			continue // verbatim alias link (e.g. ssl1.1/certs): never mutates
		}
		if st.Mode()&os.ModeSymlink != 0 {
			t, _ := os.Readlink(live)
			if !strings.HasPrefix(t, "/kod/") {
				continue // local symlink: not ours to touch
			}
			// legacy symlink shape: migrate to a hardlink; shadow 4.18
			// rejects symlinks under /etc outright.
			os.Remove(live)
			if err := e.s.hardlink(tgt, live); err != nil {
				return err
			}
			fmt.Printf("etc re-managed after hooks: %s\n", rel)
			continue
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if sameInode(live, tgt) {
			continue // still hardlinked: writes landed in the store directly
		}
		if sameContent(tgt, live) {
			os.Remove(live)
			if err := e.s.hardlink(tgt, live); err != nil {
				return fmt.Errorf("etc re-hardlink %s (tgt=%s live=%s): %w", rel, tgt, live, err)
			}
			continue
		}
		b, err := os.ReadFile(live)
		if err != nil {
			return fmt.Errorf("etc read %s: %w", rel, err)
		}
		if err := os.WriteFile(tgt, b, st.Mode().Perm()); err != nil {
			return fmt.Errorf("etc write store %s: %w", rel, err)
		}
		if err := os.Remove(live); err != nil {
			return fmt.Errorf("etc remove %s: %w", rel, err)
		}
		if err := e.s.hardlink(tgt, live); err != nil {
			return fmt.Errorf("etc re-hardlink %s (tgt=%s live=%s): %w", rel, tgt, live, err)
		}
		fmt.Printf("etc re-managed after hooks: %s\n", rel)
	}
	return nil
}

func (e *executor) chrootExecScript(dir, relPath string) error {
	if dir == e.s.chroot {
		if err := e.ensureChrootMounts(); err != nil {
			return err
		}
	}
	cmd := exec.Command("chroot", dir, relPath)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/sbin:/bin:/usr/sbin:/usr/bin", "HOME=/", "TERM=dumb"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// ---- per-distro file rendering (Alpine/OpenRC facts; the Go mirror of
// backends/alpine.lua) ----

func (e *executor) configureLocale(act map[string]any) error {
	def := ""
	if m, ok := act["default"].(map[string]any); ok {
		def = field(m, "locale")
	}
	if s, ok := act["default"].(string); ok {
		def = s
	}
	if def == "" {
		return fmt.Errorf("configure_locale: no default")
	}
	if e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb") {
		// glibc convention: enable the locale in /etc/locale.gen, expose
		// LANG in /etc/locale.conf; locale-gen runs at activation (the
		// live /etc only exists then — see the activate_generation hook).
		if err := e.writeFileTo("/etc/locale.gen", def+" UTF-8\n", 0o644); err != nil {
			return err
		}
		e.needLocaleGen = true
		return e.writeFileTo("/etc/locale.conf", fmt.Sprintf("LANG=%q\n", def), 0o644)
	}
	return e.writeFileTo("/etc/env.d/02locale", fmt.Sprintf("LANG=%q\n", def), 0o644)
}

func (e *executor) configureKeyboard(act map[string]any) error {
	layout := field(act, "layout")
	keymap := field(act, "console_keymap")
	if keymap == "" {
		keymap = layout
	}
	if e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb") {
		return e.writeFileTo("/etc/vconsole.conf", fmt.Sprintf("KEYMAP=%s\n", keymap), 0o644)
	}
	return e.writeFileTo("/etc/conf.d/keymaps",
		fmt.Sprintf("KEYMAP=%q\nSETUNICODE=%q\n", keymap, "yes"), 0o644)
}

func (e *executor) configureTimezone(act map[string]any) error {
	tz := field(act, "timezone")
	if tz == "" {
		return fmt.Errorf("configure_timezone: no timezone")
	}
	if e.meta == nil || e.meta.Distro != "arch" {
		// arch: localtime only — modern Arch dropped /etc/timezone
		// (RTC convention lives in /etc/adjtime, untouched here)
		if err := e.writeFileTo("/etc/timezone", tz+"\n", 0o644); err != nil {
			return err
		}
	}
	link := filepath.Join(e.s.chroot, "etc/localtime")
	os.MkdirAll(filepath.Dir(link), 0o755) // fresh roots: etc/ may not exist yet
	os.Remove(link)
	return os.Symlink("/usr/share/zoneinfo/"+tz, link) // resolves once /usr is activated
}

func (e *executor) loadKernelModules(act map[string]any) error {
	mods := strList(act, "modules")
	systemd := e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb")
	// systemd-modules-load reads /etc/modules-load.d/*.conf at boot
	// (Alpine's /etc/modules is an OpenRC-only file).
	// AUTHORITATIVE list, not append: kodos owns this file, and an
	// append-only op means removing a module from the config can never
	// remove it from the machine (jetKVM sr_mod boot stall, 2026-11-26:
	// ~40s of coldplug waiting for a phantom CD drive).
	rel := filepath.Join(e.s.chroot, "etc/modules")
	if systemd {
		rel = filepath.Join(e.s.chroot, "etc/modules-load.d/kodos.conf")
	}
	// chrootResolve: live /etc entries may be chroot-rooted managed links;
	// their targets only resolve rooted at the chroot (see writeFileTo).
	p := e.s.chrootResolve(rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	out := ""
	if len(mods) > 0 {
		out = strings.Join(mods, "\n") + "\n"
	}
	if b, err := os.ReadFile(p); err == nil && string(b) == out {
		return nil // idempotent
	}
	return os.WriteFile(p, []byte(out), 0o644)
}

func (e *executor) configureService(act map[string]any) error {
	file := field(act, "settings_file")
	if file == "" {
		return fmt.Errorf("configure_service %s: no backend settings_file for this service",
			field(act, "name"))
	}
	settings, _ := act["settings"].(map[string]any)
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var set []etcSetting
	for _, k := range keys {
		var v string
		switch x := settings[k].(type) {
		case bool:
			v = map[bool]string{true: "yes", false: "no"}[x]
		case float64:
			v = strconv.FormatInt(int64(x), 10)
		case string:
			v = x
		default:
			return fmt.Errorf("configure_service %s: unsupported setting value for %q", field(act, "name"), k)
		}
		set = append(set, etcSetting{Key: settingsKey(k), Line: fmt.Sprintf("%s %s", settingsKey(k), v)})
	}
	// #100: merge onto the owning package's pristine etc file from the store
	// when one exists, so baseline lines the settings map does not name
	// (openssh's Subsystem sftp) survive. No baseline -> byte-identical
	// whole-file render as before.
	if base := e.etcBaseline(file, strList(act, "packages")); base != "" {
		return e.writeFileTo(file, mergeEtcFile(base, set), 0o644)
	}
	var b strings.Builder
	for _, s := range set {
		b.WriteString(s.Line)
		b.WriteString("\n")
	}
	return e.writeFileTo(file, b.String(), 0o644)
}

// etcBaseline: the pristine etc copy of settings_file from the store entry
// of one of the service's own packages (sorted names, first hit). Any miss
// — non-/etc file, unpinned package, store entry lacking the file — means
// no baseline; it never errors (#100 spec: never fail an apply here).
func (e *executor) etcBaseline(file string, names []string) string {
	if !strings.HasPrefix(file, "/etc/") {
		return ""
	}
	rel := strings.TrimPrefix(file, "/etc/")
	sorted := append([]string(nil), names...)
	slices.Sort(sorted)
	for _, name := range sorted {
		ver := e.resolved[name]
		if ver == "" {
			ver = e.meta.Packages[name].Version
		}
		if ver == "" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(e.s.store(), name, ver, "etc", rel)); err == nil {
			return string(b)
		}
	}
	return ""
}

// ---- post-activation ops (run inside the chroot) ----

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// groupNameValid: standard POSIX group name shape (also makes the grep
// pattern injection-safe)
func groupNameValid(g string) bool {
	if g == "" {
		return false
	}
	for i, r := range g {
		ok := r == '_' || r == '-' || r == '$' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(i > 0 && r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// passwdNeedsName: does an /etc/passwd entry's comment field (GECOS, col 5,
// what login screens show as the display name) differ from want? Missing or
// short entries are not our business.
func passwdNeedsName(entry, want string) bool {
	f := strings.Split(entry, ":")
	if len(f) < 5 {
		return false
	}
	return f[4] != want
}

// passwdNeedsShell: does an /etc/passwd entry's shell field (col 7, the
// login shell) differ from want? Missing or short entries are not our
// business.
func passwdNeedsShell(entry, want string) bool {
	f := strings.Split(entry, ":")
	if len(f) < 7 {
		return false
	}
	return f[6] != want
}

// ensureShellRegistered: pam_shells (in /etc/pam.d/system-login, enforced
// by greeters) rejects logins whose shell is absent from /etc/shells.
// kodos executes no ALPM scriptlets, so zsh's own post_install hook never
// registers it: converge the entry here (#88).
func ensureShellRegistered(content, shell string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		if line == shell {
			return content, false
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + shell + "\n", true
}

// registerShell makes the config-declared login shell a valid one in the
// target root (#88). The rewrite is copy-on-write (temp+rename): gen-tree
// etc entries are hardlinks into the package store, and an in-place
// append would mutate the store for every generation.
func (e *executor) registerShell(sh string) error {
	path := e.s.chrootResolve(filepath.Join(e.s.chroot, "etc/shells"))
	var cur string
	if b, err := os.ReadFile(path); err == nil {
		cur = string(b)
	} else if !os.IsNotExist(err) {
		return err
	}
	content, changed := ensureShellRegistered(cur, sh)
	if !changed {
		return nil
	}
	tmp := path + ".kodos-new"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	fmt.Printf("create_user: %s registered in /etc/shells\n", sh)
	return nil
}

func (e *executor) createUser(act map[string]any) error {
	login := field(act, "user")
	if login == "" {
		return fmt.Errorf("create_user: no user")
	}
	b, err := os.ReadFile(e.s.chrootResolve(filepath.Join(e.s.chroot, "etc/passwd")))
	// ^ chrootResolve: live etc entries are links into /kod/..., which are
	// dangling from the host side but real inside the target root.
	if err != nil {
		return fmt.Errorf("create_user: cannot read target passwd: %w", err)
	}
	exists := false
	entry := ""
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, login+":") {
			exists = true
			entry = line
		}
	}
	if !exists {
		flags := ""
		if act["create_home"] == true {
			flags = "-m "
		}
		// supplementary groups (docker, kvm...) belong to packages the user
		// may install LATER: create any that don't exist yet. grep on
		// /etc/group, NOT getent: the busybox getent applet is not
		// guaranteed on a fresh Alpine.
		var mkgroups strings.Builder
		for _, g := range append(strList(act, "supplementary_groups"), field(act, "group")) {
			if !groupNameValid(g) {
				return fmt.Errorf("create_user %s: suspicious group name %q", login, g)
			}
			fmt.Fprintf(&mkgroups, "grep -q '^%s:' /etc/group || groupadd %s; ", g, g)
		}
		// -G only when there ARE supplementary groups: shadow's useradd
		// (arch) reads `-G ''` as asking for default-group membership and
		// warns/falls back to /etc/default/useradd's GROUP=users, which
		// Arch's /etc/group does not define. Busybox (alpine) tolerated it.
		supFlag := ""
		if sup := strList(act, "supplementary_groups"); len(sup) > 0 {
			supFlag = " -G " + shellQuote(strings.Join(sup, ","))
		}
		script := fmt.Sprintf(
			"%suseradd %s-d %s -s %s -g %s%s -c %s %s",
			mkgroups.String(),
			flags, shellQuote(field(act, "home_directory")), shellQuote(field(act, "shell")),
			shellQuote(field(act, "group")), supFlag,
			shellQuote(field(act, "name")), shellQuote(login))
		if err := e.chrootSh(e.s.chroot, script); err != nil {
			return fmt.Errorf("create_user %s: %w", login, err)
		}
	} else {
		// Existing account: the config is authoritative for the display
		// name (a placeholder GECOS set at first creation, the install
		// media's "Install user", never fixes itself otherwise) and for
		// the login shell (useradd -s only applies at creation; ai8g
		// 2026-12-08: config moved to zsh, passwd stayed bash, greeter
		// and PATH bootstrap both follow passwd, #88).
		var mods []string
		if want := field(act, "name"); want != "" && passwdNeedsName(entry, want) {
			mods = append(mods, "-c", shellQuote(want))
		}
		if want := field(act, "shell"); want != "" && passwdNeedsShell(entry, want) {
			mods = append(mods, "-s", shellQuote(want))
		}
		if len(mods) > 0 {
			script := fmt.Sprintf("usermod %s %s", strings.Join(mods, " "), shellQuote(login))
			if err := e.chrootSh(e.s.chroot, script); err != nil {
				return fmt.Errorf("create_user %s: sync: %w", login, err)
			}
			fmt.Printf("create_user %s: synced %s\n", login, strings.Join(mods, " "))
		}
	}
	if sh := field(act, "shell"); sh != "" {
		if err := e.registerShell(sh); err != nil {
			return fmt.Errorf("create_user %s: shells: %w", login, err)
		}
	}
	if hash := e.secrets["users."+login+".hashed_password"]; hash != "" {
		script := fmt.Sprintf("echo %s | chpasswd -e",
			shellQuote(login+":"+hash))
		if err := e.chrootSh(e.s.chroot, script); err != nil {
			return fmt.Errorf("create_user %s: password: %w", login, err)
		}
		fmt.Printf("password set for %s (from secrets)\n", login)
	}
	return nil
}

func (e *executor) enableService(act map[string]any) error {
	unit, runlevel := field(act, "unit"), field(act, "runlevel")
	if e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb") {
		return e.enableServiceSystemd(act, unit, runlevel)
	}
	os.MkdirAll(filepath.Join(e.s.chroot, "etc/runlevels", runlevel), 0o755)
	out, err := e.chrootShOut(fmt.Sprintf("rc-update add %s %s", shellQuote(unit), shellQuote(runlevel)))
	if err != nil && !strings.Contains(out, "already been added") {
		return fmt.Errorf("enable_service %s: %w", field(act, "name"), err)
	}
	if e.declaredRunlevels == nil {
		e.declaredRunlevels = map[string]bool{}
	}
	e.declaredRunlevels[runlevel+"/"+unit] = true
	return nil
}

// enableServiceSystemd: systemd "enable" is just a wants-symlink under
// /etc/systemd/system — offline-safe, no systemctl in the chroot. Review
// Focus 1: the unit file MUST exist in the activated generation tree before
// linking: systemd silently skips dangling wants links, so a typo'd unit
// would ship a service that never starts. runlevel maps to target:
// boot/default -> multi-user.target, getty -> getty.target.
func (e *executor) enableServiceSystemd(act map[string]any, unit, runlevel string) error {
	var target string
	switch runlevel {
	case "boot", "default":
		target = "multi-user.target"
	case "getty":
		target = "getty.target"
	default:
		return fmt.Errorf("arch enable_service: runlevel %q unsupported", runlevel)
	}
	unitFile := unit
	if !strings.Contains(unitFile, ".") {
		unitFile += ".service"
	}
	hdrFile := unitFile // link NAME is the instance; its TARGET may be the template
	genDir := e.s.genDir(e.meta.Generation)
	lookup := func(rel string) bool {
		return lexists(e.s.chrootResolve(filepath.Join(genDir, "usr/lib/systemd/system", rel)))
	}
	if !lookup(unitFile) {
		// templated instance: serial-getty@ttyS0.service <- serial-getty@.service
		if i := strings.Index(unitFile, "@"); i >= 0 {
			if dot := strings.Index(unitFile[i:], "."); dot >= 0 {
				hdrFile = unitFile[:i+1] + unitFile[i+dot:]
				if !lookup(hdrFile) {
					return fmt.Errorf("enable_service %s: unit %s not shipped by any package", field(act, "name"), unitFile)
				}
			} else {
				return fmt.Errorf("enable_service %s: unit %s not shipped by any package", field(act, "name"), unitFile)
			}
		} else {
			return fmt.Errorf("enable_service %s: unit %s not shipped by any package", field(act, "name"), unitFile)
		}
	}
	wants := filepath.Join(e.s.chroot, "etc/systemd/system", target+".wants")
	if err := os.MkdirAll(wants, 0o755); err != nil {
		return err
	}
	link := filepath.Join(wants, unitFile)
	hdr := "/usr/lib/systemd/system/" + hdrFile
	if st, err := os.Lstat(link); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("enable_service %s: %s is not a symlink", field(act, "name"), link)
		}
		if cur, _ := os.Readlink(link); cur != hdr {
			os.Remove(link)
			if err := os.Symlink(hdr, link); err != nil {
				return fmt.Errorf("enable_service %s: %w", field(act, "name"), err)
			}
		} // else: idempotent rerun
	} else if err := os.Symlink(hdr, link); err != nil {
		return fmt.Errorf("enable_service %s: %w", field(act, "name"), err)
	}
	if e.declaredRunlevels == nil {
		e.declaredRunlevels = map[string]bool{}
	}
	e.declaredRunlevels[target+".wants/"+unitFile] = true
	return nil
}

// snapshotRunlevels indexes <root>/etc/runlevels entries as "runlevel/unit"
// (rootDir = where the hooks/ops write: the raw gen tree at create time, the
// live chroot everywhere else).
func (e *executor) snapshotRunlevels(rootDir string) map[string]bool {
	set := map[string]bool{}
	if e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb") {
		// same key space as declaredRunlevels: "<target>.wants/<unitFile>"
		sysDir := filepath.Join(rootDir, "etc/systemd/system")
		sysDirs, err := os.ReadDir(sysDir)
		if err != nil {
			return set
		}
		for _, d := range sysDirs {
			if !d.IsDir() || !strings.HasSuffix(d.Name(), ".wants") {
				continue
			}
			units, err := os.ReadDir(filepath.Join(sysDir, d.Name()))
			if err != nil {
				continue
			}
			for _, u := range units {
				set[d.Name()+"/"+u.Name()] = true
			}
		}
		return set
	}
	roots, err := os.ReadDir(filepath.Join(rootDir, "etc/runlevels"))
	if err != nil {
		return set
	}
	for _, rl := range roots {
		if !rl.IsDir() {
			continue
		}
		units, err := os.ReadDir(filepath.Join(rootDir, "etc/runlevels", rl.Name()))
		if err != nil {
			continue
		}
		for _, u := range units {
			set[rl.Name()+"/"+u.Name()] = true
		}
	}
	return set
}

// reconcileRunlevels makes runlevels declarative: after the whole stream
// ran, any live runlevel symlink NOT declared by this stream's
// enable_service actions and NOT added by this run's package hooks is a
// stale leftover of an older plan (the mdev@boot that outlived its
// backend, the bluetooth a flipped config left behind) -> remove it.
// Boundary: the model owns runlevels declaratively; an admin's manual
// rc-update add is removed by the next apply (declare it in config).
func (e *executor) reconcileRunlevels() error {
	if len(e.declaredRunlevels) == 0 {
		return nil // this stream does not manage services: hands off
	}
	if e.meta != nil && (e.meta.Distro == "arch" || e.meta.Distro == "deb") {
		return e.reconcileWants()
	}
	rlRoot := filepath.Join(e.s.chroot, "etc/runlevels")
	roots, err := os.ReadDir(rlRoot)
	if err != nil {
		return nil
	}
	for _, rl := range roots {
		if !rl.IsDir() {
			continue
		}
		units, err := os.ReadDir(filepath.Join(rlRoot, rl.Name()))
		if err != nil {
			continue
		}
		for _, u := range units {
			key := rl.Name() + "/" + u.Name()
			if e.declaredRunlevels[key] || e.hookRunlevels[key] {
				continue
			}
			p := filepath.Join(rlRoot, rl.Name(), u.Name())
			st, err := os.Lstat(p)
			if err != nil {
				continue
			}
			isSymlink := st.Mode()&os.ModeSymlink != 0
			if !isSymlink && !st.Mode().IsRegular() {
				continue // dirs/fifos: not ours to sweep
			}
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("reconcile runlevels %s: %w", key, err)
			}
			fmt.Printf("runlevel reconcile: removed stale %s\n", key)
		}
	}
	return nil
}

// reconcileWants: arch form of the runlevel sweep — declares services
// declaratively through wants-symlinks under /etc/systemd/system. Only
// symlinks are swept (a real file there is the admin's); static package
// enables live under /usr and are never touched.
func (e *executor) reconcileWants() error {
	sysDir := filepath.Join(e.s.chroot, "etc/systemd/system")
	dirs, err := os.ReadDir(sysDir)
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		if !d.IsDir() || !strings.HasSuffix(d.Name(), ".wants") {
			continue
		}
		units, err := os.ReadDir(filepath.Join(sysDir, d.Name()))
		if err != nil {
			continue
		}
		for _, u := range units {
			key := d.Name() + "/" + u.Name()
			if e.declaredRunlevels[key] || e.hookRunlevels[key] {
				continue
			}
			p := filepath.Join(sysDir, d.Name(), u.Name())
			st, err := os.Lstat(p)
			if err != nil {
				continue
			}
			if st.Mode()&os.ModeSymlink == 0 {
				continue // not a link we manage: hands off
			}
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("reconcile wants %s: %w", key, err)
			}
			fmt.Printf("wants reconcile: removed stale %s\n", key)
		}
	}
	return nil
}

func (e *executor) enableHomeService(act map[string]any) error {
	// OpenRC has no user services; per IR.md the executor defers user-scope
	// services/flatpaks to first login (user-daemon runner TODO).
	fmt.Printf("note: home service %s for %s deferred to first login (mechanism %s)\n",
		field(act, "name"), field(act, "user"), field(act, "mechanism"))
	return nil
}

// remountUsrBind: when live /usr is a bind of /kod/generation/<N>/usr
// (the fstab entry installBootloader writes; see also kodos-gen-mount),
// the source resolved at mount time — after the current flip it still
// shows the OUTGOING generation's tree. Detach lazily (processes run
// from it) and rebind through current.
func (e *executor) remountUsrBind() error {
	mp := filepath.Join(e.s.chroot, "usr")
	if !isMountpoint(mp) {
		return nil
	}
	src, err := runOut("findmnt", "-n", "-o", "SOURCE", mp)
	if err != nil || !strings.Contains(src, "/kod/generation/") {
		return nil
	}
	// rollback streams replay the fstab bind on TOP of the live one:
	// peel every layer before rebinding (lazy: trees stay alive for
	// running processes).
	for i := 0; i < 10 && isMountpoint(mp); i++ {
		if err := run("umount", "-l", mp); err != nil {
			return err
		}
	}
	return run("mount", "-o", "bind", filepath.Join(e.s.chroot, "kod/generation/current/usr"), mp)
}

func (e *executor) installBootloader(act map[string]any) error {
	if e.rootPart == "" {
		return fmt.Errorf("install_bootloader: root partition unknown (no mount / action?)")
	}
	// Resolve the root UUID BEFORE touching anything: a stale config device
	// name (rootPart not blkid-resolvable) must fail here, not after the
	// ESP bootloader trees are wiped and current has flipped (half-boot
	// state). fstype (best-effort) feeds the modules= kopt below.
	uuid, err := runOut("blkid", "-o", "value", "-s", "UUID", e.rootPart)
	if err != nil {
		return fmt.Errorf("bootloader: UUID of %s: %w", e.rootPart, err)
	}
	// busybox blkid silently IGNORES -o value -s UUID: exit 0, empty output
	// on bogus devices (no error path) or the full "/dev/x: UUID=... TYPE=..."
	// line on real ones. We depend on util-linux's blkid (kodos apk
	// depends=util-linux) — never parse busybox formats; fail closed here.
	if uuid == "" {
		return fmt.Errorf("bootloader: UUID of %s: blkid produced no UUID (util-linux blkid required?)", e.rootPart)
	}
	// busybox blkid on a REAL device prints the whole
	// '/dev/x: UUID="..." TYPE="ext4"' line (-o value -s UUID ignored): a
	// bare UUID never contains space/tab/=/", so this fails closed on the
	// garbage line too — same placement, before any mutation.
	if strings.ContainsAny(uuid, " \t=\"") {
		return fmt.Errorf("bootloader: UUID of %s: not a bare UUID (util-linux blkid required?)", e.rootPart)
	}
	fstype, _ := runOut("blkid", "-o", "value", "-s", "TYPE", e.rootPart)
	gen := e.s.genDir(e.meta.Generation)

	// Alpine makes initramfs via apk TRIGGERS (which we bypass): for each
	// /lib/modules/<abi>, depmod + mkinitfs -o /boot/initramfs<suffix>
	// (suffix from kernel-suffix, matching the vmlinuz-<flavor> name).
	// mkinitfs runs chrooted into the generation tree, so its output
	// lands in <gen>/boot; the ESP copy below runs AFTER the build.
	// arch: the lockfile pins ARE the kernel set — pair pins with modules
	// dirs and run depmod + mkinitcpio per kernel (flavor = package name:
	// initramfs-<Flavor>.img). No cleanInitramfs pass: mkinitcpio hooks
	// copy file CONTENTS (our etc entries are hardlinks), nothing /kod-
	// rooted enters the image; the systemd-content guard below covers
	// hollowing.
	var archJobs []kJob
	if e.meta.Distro == "deb" {
		// Debian kernel debs ship modules + vmlinuz, but not the initrd.
		// The package postinst runs depmod and the initramfs-tools kernel
		// hook; reproduce that required hook explicitly (we do not execute
		// arbitrary deb maintainer scripts).
		kernels, _ := filepath.Glob(filepath.Join(gen, "boot", "vmlinuz-*"))
		for _, kernel := range kernels {
			kver := strings.TrimPrefix(filepath.Base(kernel), "vmlinuz-")
			if err := e.genChrootSh("depmod " + shellQuote(kver)); err != nil {
				return fmt.Errorf("bootloader depmod %s: %w", kver, err)
			}
			if err := e.genChrootSh("update-initramfs -c -k " + shellQuote(kver)); err != nil {
				return fmt.Errorf("bootloader update-initramfs %s: %w", kver, err)
			}
			if _, err := os.Stat(filepath.Join(gen, "boot", "initrd.img-"+kver)); err != nil {
				return fmt.Errorf("bootloader update-initramfs %s wrote no initrd.img-%s", kver, kver)
			}
			fmt.Printf("initramfs built: initrd.img-%s (kernel %s)\n", kver, kver)
		}
	} else if e.meta.Distro == "arch" {
		// genTreeResolve: <gen>/lib is an usrmerged dir link; a raw
		// genDir/lib glob would hit the HOST's /usr/lib/modules instead.
		archModDirs := archModulesDirs(gen)
		var err error
		archJobs, err = archKernelJobs(e.meta.Packages, archModDirs)
		if err != nil {
			return fmt.Errorf("bootloader: %w (kernel packages half-installed?)", err)
		}
		// grub generation entries only become real generation choices if
		// every initramfs carries the kodos-gen hook: write the hook files
		// into the gen tree and make the conf this build reads list it.
		if err := installGenSelectHook(gen); err != nil {
			return fmt.Errorf("bootloader: %w", err)
		}
		conf := e.s.chrootResolve(filepath.Join(gen, "etc", "mkinitcpio.conf"))
		if err := addInitcpioHook(conf, "kodos-gen"); err != nil {
			fmt.Printf("WARNING: bootloader: kodos-gen not added to mkinitcpio.conf (%v): "+
				"grub generation entries boot the current generation\n", err)
		}
		// Pinned CPU ucode must ride INSIDE the initramfs (early load):
		// stale microcode warned on odin's boot log. The microcode hook
		// pulls /boot/{intel,amd}-ucode.img from the gen tree at build.
		for _, ucode := range []string{"intel-ucode", "amd-ucode"} {
			if _, pinned := e.meta.Packages[ucode]; pinned {
				if err := addInitcpioHook(conf, "microcode"); err != nil {
					fmt.Printf("WARNING: bootloader: microcode hook not added (%v): "+
						"CPU microcode stays stale until next apply\n", err)
				}
				break
			}
		}
		for _, j := range archJobs {
			if err := e.genChrootSh("depmod " + shellQuote(j.Kver)); err != nil {
				return fmt.Errorf("bootloader depmod %s: %w", j.Kver, err)
			}
			// mkinitcpio 42.x CLI: -k kernel version, -g write image to
			// path (no -o option exists in this world's mkinitcpio).
			if err := e.genChrootSh("mkinitcpio -k " + shellQuote(j.Kver) +
				" -g /boot/initramfs-" + j.Flavor + ".img"); err != nil {
				return fmt.Errorf("bootloader mkinitcpio %s: %w", j.Flavor, err)
			}
			img := filepath.Join(gen, "boot", "initramfs-"+j.Flavor+".img")
			if _, err := os.Stat(img); err != nil {
				return fmt.Errorf("bootloader: mkinitcpio %s wrote no initramfs-%s.img", j.Kver, j.Flavor)
			}
			if err := initramfsSaneArch(img); err != nil {
				return fmt.Errorf("bootloader: %w (check mkinitcpio.conf HOOKS line; base+systemd needed)", err)
			}
			// Arch ships the kernel at /usr/lib/modules/<kver>/vmlinuz;
			// nothing places it in /boot (no package scripts on this path).
			// Stage it under the FLAVOR name so the shared ESP copy and
			// grub /vmlinuz-<flavor> + /initramfs-<flavor>.img paths agree.
			kbin := archVmlinuzSource(gen, j.Kver)
			kb, err := os.ReadFile(kbin)
			if err != nil {
				return fmt.Errorf("bootloader kernel %s: read %s: %w", j.Kver, kbin, err)
			}
			if err := os.WriteFile(filepath.Join(gen, "boot", "vmlinuz-"+j.Flavor), kb, 0o644); err != nil {
				return fmt.Errorf("bootloader kernel %s: stage vmlinuz-%s: %w", j.Kver, j.Flavor, err)
			}
			fmt.Printf("initramfs built: initramfs-%s.img (kernel %s)\n", j.Flavor, j.Kver)
		}
	} else if dirs, _ := filepath.Glob(filepath.Join(gen, "lib", "modules", "*")); len(dirs) > 0 {
		for _, md := range dirs {
			abi := filepath.Base(md)
			// chrootResolve: gen-tree files are chroot-rooted links that
			// only resolve rooted at the chroot (raw host reads dangle).
			sufB, err := os.ReadFile(e.s.chrootResolve(filepath.Join(md, "kernel-suffix")))
			if err != nil {
				continue // not a kernel modules dir
			}
			// kernel-suffix content already carries the dash, e.g. "-virt"
			suffix := strings.TrimSpace(string(sufB))
			if !strings.HasPrefix(suffix, "-") {
				suffix = "-" + suffix
			}
			// NO skip-if-exists guard: a file left damaged by an earlier
			// fs/IO incident (truncated by fsck) then silently boots a
			// skeleton initramfs into "No working init" panics. Rebuilding
			// costs seconds; activation is rare.
			// depmod scans /lib/modules/<abi>, which ships a vmlinuz symlink
			// to /boot/vmlinuz-lts. Live /boot is the ESP: the kernel is not
			// copied there until after this loop, so running depmod in the
			// live chroot logs "fstatat(3, vmlinuz): No such file". The gen
			// tree already has the kernel file, so chroot there instead.
			if err := e.genChrootSh("depmod " + shellQuote(abi)); err != nil {
				return fmt.Errorf("bootloader depmod %s: %w", abi, err)
			}
			if err := e.genChrootSh("mkinitfs -o /boot/initramfs" + suffix + " " + shellQuote(abi)); err != nil {
				return fmt.Errorf("bootloader mkinitfs %s: %w", abi, err)
			}
			// mkinitfs chrooted into the gen tree copies our etc symlinks
			// (-> /kod/generation/N/etc_store/...) plus their store
			// targets; dereference the links into real files, drop the
			// store copies, and require /init (hollow-image guard).
			removed, derefed, err := cleanInitramfs(filepath.Join(gen, "boot", "initramfs"+suffix))
			if err != nil {
				return fmt.Errorf("bootloader initramfs %s: %w", suffix, err)
			}
			fmt.Printf("initramfs built: initramfs%s (kernel %s, %d store entries stripped, %d etc links dereferenced)\n",
				suffix, abi, removed, derefed)
		}
	}

	// Copy the generation's whole /boot content (kernel package files +
	// the just-built initramfs) onto the ESP mount: /boot in the live
	// root is a vfat ESP mountpoint, so generation hardlinks never
	// merge into it; copy dereferenced content instead.
	if bootGen := filepath.Join(gen, "boot"); isRealDir(bootGen) {
		if err := filepath.WalkDir(bootGen, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(bootGen, p)
			src := e.s.chrootResolve(p)
			b, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			// chrootResolve the DESTINATION too: when /boot is not a real
			// mountpoint (scratch roots) it is a chroot-rooted link whose
			// raw host path dangles.
			bootDst := e.s.chrootResolve(filepath.Join(e.s.chroot, "boot"))
			if err := os.MkdirAll(bootDst, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(bootDst, rel), b, 0o644)
		}); err != nil {
			return fmt.Errorf("bootloader boot copy: %w", err)
		}
	}

	// clear stale bootloader trees first: grub-install otherwise tries to
	// backup-rename existing module files, which EIOs on an ESP with any
	// directory damage, and a clean slate makes the rerun cheap anyway.
	// Decided BEFORE the wipe: rollback streams carry no type, so the ESP
	// content (about to be wiped) is the evidence.
	blType := bootloaderType(act, filepath.Join(e.s.chroot, "boot"))
	trees := []string{"boot/grub", "boot/EFI"}
	if blType == "systemd-boot" {
		trees = append(trees, "boot/loader")
	}
	for _, old := range trees {
		if err := os.RemoveAll(filepath.Join(e.s.chroot, old)); err != nil {
			return fmt.Errorf("bootloader: clearing old %s: %w (fs damaged: run vm/run.sh fresh)", old, err)
		}
	}
	switch blType {
	case "grub":
		if err := e.chrootSh(e.s.chroot, "grub-install --removable --target=x86_64-efi "+
			"--efi-directory=/boot --boot-directory=/boot"); err != nil {
			return err
		}
	case "systemd-boot":
		if err := e.placeSystemdBoot(gen); err != nil {
			return err
		}
	default:
		return fmt.Errorf("bootloader: type %q not implemented (grub, systemd-boot)", blType)
	}
	// init's "Loading boot drivers" step modprobes modules=<kopt> BEFORE
	// mounting root; nothing in the Alpine initramfs chain guarantees the
	// root filesystem driver (e.g. ext4 is =m on linux-virt) otherwise, and
	// the mount then fails "No such file or directory".
	args := append([]string{}, e.kernelArgs...)
	hasModules := false
	for _, a := range args {
		if strings.HasPrefix(a, "modules=") {
			hasModules = true
		}
	}
	if !hasModules && fstype != "" {
		args = append(args, "modules="+fstype)
	}
	// kver + guard against the GENERATION's boot tree (what was just
	// built), not <chroot>/boot: that is the ESP mount and would let a
	// stale image from an earlier run pass the check silently.
	matches, _ := filepath.Glob(filepath.Join(gen, "boot", "vmlinuz-*"))
	if len(matches) == 0 {
		return fmt.Errorf("bootloader: no %s/boot/vmlinuz-* (kernel package missing?)", gen)
	}
	kver := strings.TrimPrefix(filepath.Base(matches[0]), "vmlinuz-")
	if e.meta.Distro == "arch" && len(archJobs) > 0 {
		// Arch image name is flavor-based (initramfs-<flavor>.img) and the
		// staged kernel uses the same flavor: renderGrubCfg uses kver for
		// BOTH paths, so it must be the flavor here, not the modules dir.
		kver = archJobs[0].Flavor
	}
	// guard the CURRENT generation's initrd (what was just built); the
	// arch per-kernel guards already ran in the build loop above.
	if e.meta.Distro == "deb" {
		// update-initramfs generated this in the loop above; re-check the
		// exact current-generation image before rendering grub.
		if _, err := os.Stat(filepath.Join(gen, "boot", "initrd.img-"+kver)); err != nil {
			return fmt.Errorf("bootloader: no initrd for kernel %s (update-initramfs failed?)", kver)
		}
	} else if e.meta.Distro != "arch" {
		if _, err := os.Stat(filepath.Join(gen, "boot", "initramfs-"+kver)); err != nil {
			return fmt.Errorf("bootloader: no initramfs for kernel %s (mkinitfs failed?)", kver)
		}
		// mkinitfs degrades SILENTLY: its file-collection stage runs through
		// shell pipelines that swallow failures (missing lddtree, empty
		// features files under /etc/mkinitfs), leaving a skeleton image with
		// no busybox//bin/sh: the kernel unpacks an almost-empty rootfs and
		// panics "No working init found" with zero console output. We saw a
		// 3.5MB hollow image pass a size guard, so check CONTENTS: a real
		// image always carries busybox in the cpio stream.
		if err := initramfsSane(filepath.Join(gen, "boot", "initramfs-"+kver)); err != nil {
			return fmt.Errorf("bootloader: initramfs-%s is skeleton (%v): "+
				"mkinitfs degraded: check etc/mkinitfs/mkinitfs.conf features line and features.d/*.files",
				kver, err)
		}
	}
	timeout := 5
	if f, ok := act["timeout"].(float64); ok {
		timeout = int(f)
	}
	// Every surviving generation gets a menu entry: boot that generation's
	// own kernel+initramfs from a per-generation ESP dir — the recovery
	// path when a kernel/mkinitfs step goes sideways in the newest
	// generation. Honest semantics: the mounted root and the activated
	// userspace are still whatever `current` points at; generation
	// SWITCHING remains kodos rollback.
	bootDst := e.s.chrootResolve(filepath.Join(e.s.chroot, "boot"))
	genIdx := e.meta.Generation
	ck, cd := genDecor(filepath.Join(e.s.root(), "generation", strconv.Itoa(genIdx)))
	// per-entry initrd name: rollback generations carry their OWN kver
	// (gkv), so the distro naming maps it, not the current kernel.
	initNameFor := func(k string) string {
		switch e.meta.Distro {
		case "arch":
			return "initramfs-" + k + ".img" // kver IS the flavor (see above)
		case "deb":
			return "initrd.img-" + k
		default:
			return "initramfs-" + k
		}
	}
	entries := []grubEntry{{genIdx, kver, "", initNameFor(kver), ck, cd}}
	genDirs, _ := filepath.Glob(filepath.Join(e.s.root(), "generation", "[0-9]*"))
	slices.SortFunc(genDirs, func(a, b string) int {
		x, _ := strconv.Atoi(filepath.Base(a))
		y, _ := strconv.Atoi(filepath.Base(b))
		return y - x
	})
	for _, gd := range genDirs {
		g, err := strconv.Atoi(filepath.Base(gd))
		if err != nil || g == genIdx {
			continue
		}
		gm, _ := filepath.Glob(filepath.Join(gd, "boot", "vmlinuz-*"))
		if len(gm) == 0 {
			continue // no kernel tree in that generation: nothing to boot
		}
		gkv := strings.TrimPrefix(filepath.Base(gm[0]), "vmlinuz-")
		gk, gdate := genDecor(gd)
		dir := filepath.Join(bootDst, fmt.Sprintf("gen-%d", g))
		if err := filepath.WalkDir(filepath.Join(gd, "boot"), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(filepath.Join(gd, "boot"), p)
			b, err := os.ReadFile(e.s.chrootResolve(p))
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
		}); err != nil {
			return fmt.Errorf("bootloader: generation %d boot copy: %w", g, err)
		}
		entries = append(entries, grubEntry{g, gkv, fmt.Sprintf("/gen-%d", g), initNameFor(gkv), gk, gdate})
	}
	// prune ESP gen-N trees whose generation was pruned away
	alive := map[string]bool{}
	for _, en := range entries {
		if en.dir != "" {
			alive[en.dir[1:]] = true
		}
	}
	if stale, _ := filepath.Glob(filepath.Join(bootDst, "gen-*")); len(stale) > 0 {
		for _, s := range stale {
			if !alive[filepath.Base(s)] {
				if err := os.RemoveAll(s); err != nil {
					return fmt.Errorf("bootloader: pruning %s: %w", s, err)
				}
			}
		}
	}
	if blType == "systemd-boot" {
		// loader/entries was wiped with the rest above: fresh, closed set —
		// no stale-entry pruning needed (unlike the ESP gen-N trees)
		loader := filepath.Join(e.s.chroot, "boot", "loader")
		if err := os.MkdirAll(filepath.Join(loader, "entries"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(loader, "loader.conf"),
			[]byte(renderLoaderConf(timeout, genIdx)), 0o444); err != nil {
			return err
		}
		for _, en := range entries {
			if err := os.WriteFile(filepath.Join(loader, "entries",
				fmt.Sprintf("kodos-g%d.conf", en.gen)),
				[]byte(renderLoaderEntry(en, bootCmdline(uuid, args))), 0o444); err != nil {
				return err
			}
		}
	} else {
		cfg := renderGrubCfg(timeout, uuid, args, entries)
		// ESP is mounted at <chroot>/boot: grub reads its config there
		if err := os.WriteFile(filepath.Join(e.s.chroot, "boot/grub/grub.cfg"),
			[]byte(cfg), 0o444); err != nil {
			return err
		}
	}
	// live /usr is the real hardlink farm of the usr-merge shape, merged
	// at activate_generation time; this op writes fresh content into the
	// gen tree afterwards (kodos-gen hook files, ucode install), invisible
	// to the live system until re-merged here. Skipped when /usr is a
	// bind of a gen tree: src and dst are then the SAME tree (activation
	// already merged the farm pre-bind, and the boot/runtime view is the
	// bind anyway).
	if !isMountpoint(filepath.Join(e.s.chroot, "usr")) {
		if err := e.s.symlinkTree(filepath.Join(gen, "usr"), filepath.Join(e.s.chroot, "usr")); err != nil {
			return fmt.Errorf("bootloader: re-merge live /usr: %w", err)
		}
	}
	// fstab-owned /usr bind: normally GENERATED by the suite (section 7,
	// arch branch of the fstab builder); this append is the safety net for
	// hand-written configs. It is rewritten by write_file every apply —
	// do not rely on it alone (odin 2026-11-27: a dead apply erased the
	// live-appended line and boot fell back to the read-only initrd bind).
	if e.meta.Distro == "arch" {
		fstab := filepath.Join(e.s.chroot, "etc", "fstab")
		if b, err := os.ReadFile(fstab); err == nil &&
			!bytes.Contains(b, []byte("/kod/generation/current/usr")) {
			b = append(b, []byte("\n# kodos: generation-owned /usr (bind of the current generation)\n/kod/generation/current/usr\t/usr\tnone\tbind\t0\t0\n")...)
			if err := os.WriteFile(fstab, b, 0o644); err != nil {
				return fmt.Errorf("bootloader: fstab /usr bind: %w", err)
			}
		}
	}
	desc := "grub EFI (removable path) + grub.cfg"
	if blType == "systemd-boot" {
		desc = "systemd-boot EFI (fallback path) + loader entries"
	}
	fmt.Printf("bootloader: %s for generation %d, kernel %s (%d menu entries)\n",
		desc, genIdx, kver, len(entries))
	return nil
}

// placeSystemdBoot installs systemd-boot by file placement: the loader EFI
// binary from the generation's own systemd package (/usr/lib/systemd/boot/
// efi/, shipped by both arch systemd and alpine openrc-less roots that
// offer systemd-boot) written to the ESP in the installed path AND the
// UEFI fallback path. Deliberately no bootctl: it only adds an NVRAM
// Boot#### entry, which is firmware roulette on bare metal — the fallback
// path is the same contract grub-install --removable has always given
// (#78).
func (e *executor) placeSystemdBoot(gen string) error {
	src := e.s.chrootResolve(filepath.Join(gen, "usr", "lib", "systemd", "boot", "efi", "systemd-bootx64.efi"))
	b, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("bootloader: systemd-bootx64.efi: %w (systemd package missing?)", err)
	}
	bootDst := e.s.chrootResolve(filepath.Join(e.s.chroot, "boot"))
	for _, rel := range []string{"EFI/systemd/systemd-bootx64.efi", "EFI/BOOT/BOOTX64.EFI"} {
		dst := filepath.Join(bootDst, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// initramfsSane gunzips (stdlib; no host tools) and greps the cpio stream
// for busybox: mkinitfs' collection stage swallows its own failures and
// otherwise hands back a hollow image silently.
func initramfsSane(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("not gzip: %w", err)
	}
	defer zr.Close()
	blob, err := io.ReadAll(zr)
	if err != nil {
		return err
	}
	if !bytes.Contains(blob, []byte("busybox")) {
		return fmt.Errorf("cpio stream has no busybox (%d bytes unpacked)", len(blob))
	}
	return nil
}

// cleanInitramfs rewrites a gzipped newc cpio in place: drops every
// top-level "kod" entry and dereferences the etc symlinks that pointed
// into it. mkinitfs chrooted into the gen tree copies our etc symlinks
// verbatim (e.g. etc/modprobe.d/aliases.conf -> /kod/generation/N/
// etc_store/modprobe.d/...) AND their store targets, so a naive drop
// dangles them (libkmod "Cannot stat directory entry" in the guest).
// While parsing it also requires an "init" entry: the hollow-image
// incident (NEXT.md) shipped a 79-entry cpio that booted to a panic;
// a corrupt/empty cpio fails HERE, before the ESP copy, not at boot.
func cleanInitramfs(path string) (removed, derefed int, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", path, err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return 0, 0, fmt.Errorf("%s is not gzip: %w", path, err)
	}
	data, err := io.ReadAll(zr)
	zr.Close()
	if err != nil {
		return 0, 0, fmt.Errorf("gunzip %s: %w", path, err)
	}
	out, hasInit, removed, derefed, err := stripCpio(data, "kod")
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", path, err)
	}
	if !hasInit {
		return removed, derefed, fmt.Errorf("%s: cpio has no /init entry (hollow image)", path)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(out); err != nil {
		return removed, derefed, err
	}
	if err := zw.Close(); err != nil {
		return removed, derefed, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return removed, derefed, err
	}
	return removed, derefed, os.WriteFile(path, buf.Bytes(), fi.Mode().Perm())
}

// stripCpio rewrites a newc cpio stream: store-path records (drop and
// everything under it) are dropped; symlinks pointing at a dropped file
// are rebuilt as regular files carrying the dropped record's CONTENT, so
// nothing dangles. Unrelated records are copied byte-for-byte (headers
// carry inode/mode/times — only the two fields we must change on a
// rebuilt record get rewritten).
func stripCpio(data []byte, drop string) (out []byte, hasInit bool, removed, derefed int, err error) {
	type rec struct {
		start, end, ds, nsize int
		name, target          string
		mode                  uint32
		fsize                 int
	}
	var recs []rec
	for off := 0; off+110 <= len(data) && string(data[off:off+6]) == "070701"; {
		hdr := data[off : off+110]
		mode, perr := strconv.ParseUint(string(hdr[14:22]), 16, 32)
		if perr != nil {
			return nil, false, 0, 0, fmt.Errorf("bad mode field at %d", off)
		}
		fsize, perr := strconv.ParseUint(string(hdr[54:62]), 16, 32)
		if perr != nil {
			return nil, false, 0, 0, fmt.Errorf("bad filesize field at %d", off)
		}
		nsize, perr := strconv.ParseUint(string(hdr[94:102]), 16, 32)
		if perr != nil || nsize == 0 {
			return nil, false, 0, 0, fmt.Errorf("bad namesize field at %d", off)
		}
		named := off + 110 + int(nsize)
		if named > len(data) || data[named-1] != 0 {
			return nil, false, 0, 0, fmt.Errorf("truncated name at %d", off)
		}
		// cpio writers (mkinitfs included) store "./"-prefixed names;
		// normalize for matching only — copied bytes stay verbatim.
		name := strings.TrimPrefix(string(data[off+110:named-1]), "./")
		if name == "TRAILER!!!" {
			recs = append(recs, rec{start: off, end: len(data), name: name})
			break
		}
		// Writer padding quirks: GNU newc aligns to 2 bytes, busybox
		// (mkinitfs' cpio) to 4; whichever candidate end actually
		// carries the next magic decides both ends and data start.
		// Pads are NUL, so a false hit needs binary data starting
		// "0707.." and would fail loudly, never silently.
		var r rec
		r = rec{start: off, nsize: int(nsize), name: name, mode: uint32(mode), fsize: int(fsize)}
		c2d, c4d := (named+1)&^1, (named+3)&^3
		c2e, c4e := (c2d+int(fsize)+1)&^1, (c4d+int(fsize)+3)&^3
		switch {
		case c2e+6 <= len(data) && string(data[c2e:c2e+6]) == "070701":
			r.end, r.ds = c2e, c2d
		case c4e+6 <= len(data) && string(data[c4e:c4e+6]) == "070701":
			r.end, r.ds = c4e, c4d
		default:
			return nil, false, 0, 0, fmt.Errorf("no header after %q at %d", name, named)
		}
		if r.mode&0o170000 == 0o120000 {
			r.target = strings.TrimPrefix(strings.TrimPrefix(string(data[r.ds:r.ds+r.fsize]), "./"), "/")
		}
		recs = append(recs, r)
		off = r.end
	}
	if len(recs) == 0 || recs[len(recs)-1].name != "TRAILER!!!" {
		return nil, false, 0, 0, fmt.Errorf("cpio stream has no TRAILER record")
	}
	// content of the store records we are about to drop: they are the
	// targets of the etc symlinks copied in front of them
	inDrop := func(name string) bool {
		return name == drop || strings.HasPrefix(name, drop+"/")
	}
	content := map[string][]byte{}
	for _, r := range recs {
		if inDrop(r.name) && r.mode&0o170000 == 0o100000 {
			content[r.name] = data[r.ds : r.ds+r.fsize]
		}
	}
	var buf bytes.Buffer
	for _, r := range recs {
		switch {
		case r.name == "TRAILER!!!":
			buf.Write(data[r.start:]) // trailer + tail padding verbatim
		case inDrop(r.name):
			removed++
		case r.mode&0o170000 == 0o120000 && inDrop(r.target):
			c, ok := content[r.target]
			if !ok {
				return nil, false, removed, derefed,
					fmt.Errorf("%s: symlink target %s missing from cpio", r.name, r.target)
			}
			hdr := append([]byte(nil), data[r.start:r.start+110]...)
			copy(hdr[14:22], fmt.Sprintf("%08X", r.mode&0o7777|0o100000))
			copy(hdr[54:62], fmt.Sprintf("%08X", len(c)))
			hdr = append(hdr, data[r.start+110:r.start+110+r.nsize]...) // name bytes
			for len(hdr)&3 != 0 {
				hdr = append(hdr, 0)
			}
			hdr = append(hdr, c...)
			for len(hdr)&3 != 0 {
				hdr = append(hdr, 0)
			}
			buf.Write(hdr)
			derefed++
		default:
			if r.name == "init" {
				hasInit = true
			}
			buf.Write(data[r.start:r.end])
		}
	}
	out = buf.Bytes()
	if pad := len(out) % 512; pad != 0 { // cpio pads the archive to a block
		out = append(out, make([]byte, 512-pad)...)
	}
	return out, hasInit, removed, derefed, nil
}
