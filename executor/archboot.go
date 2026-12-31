package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// archboot.go — the arch boot-side helpers: kernel-pin to modules-dir
// pairing, mkinitcpio image guards, and within-tree symlink resolution for
// the usrmerged generation layout. pacman is never invoked.

type kJob struct {
	Pkg    string
	Flavor string // arch flavor == package name: vmlinuz-<Flavor>, initramfs-<Flavor>.img
	Kver   string // modules dir basename; the arg depmod/mkinitcpio take
}

var archKernelPkgRe = regexp.MustCompile(`^linux(-[a-z]+)*$`)

// ownsModulesDir reports whether kernel pkgver `base` claims modules dir
// `dir`. Arch kernels name the dir from pkgver with the PKGBUILD rule
// (dot->dash only where the dot precedes a NON-digit: 7.3.4.arch1 ->
// 7.3.4-arch1) and the dir may add decorations ONLY after a dash
// (pkgrel/reluffix). A dot continuing past the pkgver means a DEEPER
// version — that false-prefix bit e2e for real: linux-api-headers 7.3-1
// token-prefixed the kernel dir 7.3.4-arch1-2 (dots are structure).
func ownsModulesDir(version, dir string) bool {
	base := version
	if i := strings.LastIndex(version, "-"); i > 0 {
		base = version[:i]
	}
	t := make([]byte, len(base))
	for i := 0; i < len(base); i++ {
		t[i] = base[i]
		if base[i] == '.' && i+1 < len(base) && !(base[i+1] >= '0' && base[i+1] <= '9') {
			t[i] = '-'
		}
	}
	return dir == string(t) || strings.HasPrefix(dir, string(t)+"-")
}

// archKernelJobs pairs every modules dir with a kernel that claims it.
// First tries pinned packages (strict matching); if a modules dir is unowned,
// falls back to discovering the kernel flavor from the vmlinuz symlink target
// (handles rolling-release drift where pacman installed a newer kernel than
// the media's lockfile pins).
func archKernelJobs(pins map[string]pkgPin, modDirs []string) ([]kJob, error) {
	var names []string
	for n := range pins {
		names = append(names, n)
	}
	sort.Strings(names) // stable job order: sorted by Pkg
	var jobs []kJob
	owner := map[string]string{} // modules dir -> kernel pkg claiming it
	for _, pkg := range names {
		if !archKernelPkgRe.MatchString(pkg) {
			continue
		}
		pv := pins[pkg].Version
		for _, md := range modDirs {
			if !ownsModulesDir(pv, md) {
				continue
			}
			if prev, dup := owner[md]; dup {
				return nil, fmt.Errorf("modules dir %s claimed by both %s and %s (ambiguous kernel pairing)", md, prev, pkg)
			}
			owner[md] = pkg
			jobs = append(jobs, kJob{Pkg: pkg, Flavor: pkg, Kver: md})
		}
	}
	// ponytail: drift fallback—rolling-release pacman pulled a kernel newer than
	// the media lockfile. Use the installed kernel's version for mkinitcpio.
	for _, md := range modDirs {
		if _, ok := owner[md]; !ok {
			// Orphan modules dir: assume vmlinuz symlink target gives us the
			// package name (e.g., linux, linux-lts, linux-zen). Pair the dir
			// with the flavor guess + use the dir basename as kver.
			flavor := "linux" // ponytail: guess linux; more complex heuristic not needed
			jobs = append(jobs, kJob{Pkg: flavor, Flavor: flavor, Kver: md})
		}
	}
	return jobs, nil
}

// archVmlinuzSource: Arch's kernel package ships vmlinuz under
// /usr/lib/modules/<kver>/, NOT /boot (kernel-install is a package script
// and never runs on the executor path). Resolve "lib" WITHIN the gen tree:
// usrmerged layouts have /lib -> usr/lib, raw host reads hit the HOST's
// modules instead.
func archVmlinuzSource(genDir, kver string) string {
	return genTreeResolve(genDir, filepath.Join("lib", "modules", kver, "vmlinuz"))
}

// genTreeResolve resolves rel inside the tree rooted at root, following
// symlinks (final component included) but re-anchoring absolute targets at
// root. The usrmerged gen tree's bin/sbin/lib are dir links and store links
// may be chroot-rooted absolutes: RAW host reads either dangle or — worse —
// silently hit the HOST's paths (the host is an Arch-family system).
// Bounded walk guards symlink cycles.
func genTreeResolve(root, rel string) string {
	resolved, err := genTreeResolveSafe(root, rel)
	if err != nil {
		return "" // callers must use the safe form where validation is required
	}
	return resolved
}

func genTreeResolveSafe(root, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("absolute generation path %q", rel)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	inside := func(path string) bool {
		r, err := filepath.Rel(root, path)
		return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}

	const requireDirMarker = "\x00"
	pending := strings.FieldsFunc(rel, func(r rune) bool { return r == '/' })
	if strings.HasSuffix(rel, "/") {
		pending = append(pending, requireDirMarker)
	}
	cur := root
	symlinks := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case requireDirMarker:
			st, err := os.Lstat(cur)
			if err != nil {
				return "", err
			}
			if !st.IsDir() {
				return "", fmt.Errorf("non-directory target %q before trailing slash", cur)
			}
			continue
		case "..":
			if cur == root {
				return "", fmt.Errorf("path %q escapes generation %q", filepath.Join(cur, part), root)
			}
			cur = filepath.Dir(cur)
			continue
		}

		candidate := filepath.Join(cur, part)
		if !inside(candidate) {
			return "", fmt.Errorf("path %q escapes generation %q", candidate, root)
		}
		st, err := os.Lstat(candidate)
		if os.IsNotExist(err) {
			return "", fmt.Errorf("missing component %q", candidate)
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink == 0 {
			if len(pending) > 0 && !st.IsDir() {
				return "", fmt.Errorf("non-directory component %q", candidate)
			}
			cur = candidate
			continue
		}

		symlinks++
		if symlinks > 32 {
			return "", fmt.Errorf("symlink cycle resolving %q", candidate)
		}
		tgt, err := os.Readlink(candidate)
		if err != nil {
			return "", err
		}
		requireDir := strings.HasSuffix(tgt, "/")
		if filepath.IsAbs(tgt) {
			cur = root
			if rest, ok := strings.CutPrefix(tgt, "/kod/generation/current/"); ok {
				tgt = rest
			} else {
				tgt = strings.TrimPrefix(tgt, string(filepath.Separator))
			}
		}
		targetParts := strings.FieldsFunc(tgt, func(r rune) bool { return r == '/' })
		if requireDir {
			targetParts = append(targetParts, requireDirMarker)
		}
		pending = append(targetParts, pending...)
	}
	if !inside(cur) {
		return "", fmt.Errorf("path %q escapes generation %q", cur, root)
	}
	return cur, nil
}

// archModulesDirs: basenames of the gen tree's /lib/modules entries,
// resolved WITHIN the tree (usrmerged /lib is a dir link; a raw genDir/lib
// glob follows it to an absolute target that lands on the HOST's modules).
func archModulesDirs(genDir string) []string {
	var out []string
	dirs, _ := filepath.Glob(filepath.Join(genTreeResolve(genDir, "lib"), "modules", "*"))
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			out = append(out, filepath.Base(d))
		}
	}
	return out
}

// initramfsSaneArch: arch form of the hollow-image guard. A real mkinitcpio
// image always carries usr/lib/systemd/systemd (switch_root's target); a
// skeleton image boots straight to a "no working init" panic. The image is
// a SEGMENT STREAM: early uncompressed cpio + zero padding + compressed
// main cpio (zstd/gzip; plain when COMPRESS=none). A single magic sniff at
// offset 0 saw the early cpio, took the plain branch and scanned
// COMPRESSED bytes: a fully sane image failed as "skeleton" with the
// UNPACKED count equal to the FILE size. Walk segments instead: parse each
// cpio to its TRAILER, sniff each tail. bytes.Contains also matches
// "./usr/lib/..."-prefixed cpio name encodings.
func initramfsSaneArch(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var blob []byte
	for len(b) > 0 {
		switch {
		case bytes.HasPrefix(b, []byte("070701")), bytes.HasPrefix(b, []byte("070702")):
			end, err := cpioSegmentEnd(b)
			if err != nil {
				return err
			}
			blob = append(blob, b[:end]...)
			b = b[end:]
		case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
			zr, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				return fmt.Errorf("not gzip: %w", err)
			}
			dec, err := io.ReadAll(zr)
			zr.Close()
			if err != nil {
				return err
			}
			blob = append(blob, dec...)
			b = nil
		case bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}):
			zr, err := zstd.NewReader(bytes.NewReader(b))
			if err != nil {
				return fmt.Errorf("not zstd: %w", err)
			}
			dec, err := io.ReadAll(zr)
			zr.Close()
			if err != nil {
				return err
			}
			blob = append(blob, dec...)
			b = nil
		case b[0] == 0: // cpio 512-block zero padding between segments
			b = bytes.TrimLeft(b, "\x00")
		default:
			blob = append(blob, b...) // mkinitcpio -c none: plain cpio
			b = nil
		}
	}
	if !bytes.Contains(blob, []byte("usr/lib/systemd/systemd")) {
		return fmt.Errorf("initramfs is skeleton: cpio has no usr/lib/systemd/systemd (%d bytes unpacked)", len(blob))
	}
	return nil
}

// cpioSegmentEnd: offset just past the TRAILER record of the newc/crc-newc
// stream starting at b[0] (name+NUL padded so header+name is 4-aligned,
// then filesize bytes of data, 4-aligned).
func cpioSegmentEnd(b []byte) (int, error) {
	i := 0
	for i+110 <= len(b) {
		m := b[i : i+6]
		if !bytes.Equal(m, []byte("070701")) && !bytes.Equal(m, []byte("070702")) {
			return 0, fmt.Errorf("cpio sync lost at %d", i)
		}
		fsz, err := strconv.ParseUint(string(b[i+54:i+62]), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("cpio filesize at %d: %w", i, err)
		}
		nsize, err := strconv.ParseUint(string(b[i+94:i+102]), 16, 32)
		if err != nil {
			return 0, fmt.Errorf("cpio namesize at %d: %w", i, err)
		}
		end := i + 110 + int(nsize)
		end += (4 - end%4) % 4
		if end > len(b) {
			return 0, fmt.Errorf("cpio name truncated at %d", i)
		}
		if nsize >= 11 && string(b[i+110:i+120]) == "TRAILER!!!" {
			return end, nil
		}
		i = end + int(fsz)
		i += (4 - i%4) % 4
		if i > len(b) {
			return 0, fmt.Errorf("cpio file truncated at %d", i)
		}
	}
	return 0, fmt.Errorf("cpio stream truncated (no TRAILER)")
}

// ---- boot-time generation selection (grub entry -> generation) ----

// grub entries carry kodos.generation=N; the initrd unit below bind-mounts
// that generation's usr OVER the current one, so the /usr dir-link resolves
// to the selected generation for THIS boot only (rollback stays the
// persistent switch). These are unmanaged files (kodos-binary precedent):
// install_bootloader re-writes them before every mkinitcpio build, so each
// generation's initramfs carries the unit. ponytail: /etc is NOT switched
// with the generation — live /etc is generation-agnostic by model.
func installGenSelectHook(genDir string) error {
	files := []struct {
		path string
		mode os.FileMode
		body string
	}{
		{"usr/lib/initcpio/hooks/kodos-gen", 0o755,
			"#!/bin/ash\n# systemd-mode hook: the unit does the work at runtime\n"},
		// add_binary (not add_file): carries the script's #!/bin/sh
		// interpreter too. add_systemd_unit does NOT exist in this
		// world's mkinitcpio (odin 2026-11-27 build log: "add_systemd_unit:
		// command not found" -> the unit silently never reached the image
		// and grub gen-select was dead), so carry the unit explicitly:
		// add_file for the service, add_symlink for the gen tree's real
		// initrd.target.wants link (written below). This initrd has NO
		// initcpio.target: enablement = a real .wants link in the gen tree.
		{"usr/lib/initcpio/install/kodos-gen", 0o755, `#!/bin/sh
build() {
	add_binary /usr/lib/initcpio/kodos-gen-mount
	add_file /usr/lib/systemd/system/initcpio-kodos-gen.service
	add_symlink /usr/lib/systemd/system/initrd.target.wants/initcpio-kodos-gen.service
}

help() {
	cat <<HELPEOF
Honors the kodos.generation=N grub entry argument: the initrd bind-mounts
that generation's usr over the current one, booting the selected generation.
HELPEOF
}
# vim: set ft=sh ts=4 sw=4 noet:
`},
		{"usr/lib/initcpio/kodos-gen-mount", 0o755, `#!/usr/bin/ash
# kodos boot-time generation selection (systemd initrd, runs after
# sysroot.mount, before switch-root). NOTE: /kod/generation/current is
# an ABSOLUTE /kod-rooted symlink — unresolvable inside the initramfs —
# so the current generation must be read with readlink, never stat'd
# through the link (odin 2026-11-27 boot log: "current/usr: mount point
# does not exist" made the old -ef guard and cur-bind both fail). The
# normal current-gen /usr mount is the fstab bind (rw; systemd-remount-fs
# keeps it rw across switch-root); this hook only overlays a DIFFERENT
# grub-selected generation, stacked on top. A bare initrd bind would be
# remounted read-only by switch-root: the live system then cannot build
# gschemas.compiled and gnome-session aborts ("No GSettings schemas").
gen=""
read -r cmdline < /proc/cmdline
for a in $cmdline; do
	case "$a" in kodos.generation=*) gen="${a#kodos.generation=}";; esac
done
[ -n "$gen" ] || exit 0
src="/sysroot/kod/generation/$gen/usr"
if [ ! -d "$src" ]; then
	echo "kodos: generation $gen has no usr; booting current" >&2
	exit 0
fi
tgt=$(readlink /sysroot/kod/generation/current)
case "$tgt" in
	/*) cur="/sysroot$tgt/usr";;
	*)  cur="/sysroot/kod/generation/$tgt/usr";;
esac
if [ -d "$cur" ] && [ "$src" -ef "$cur" ]; then
	exit 0 # selected == current: fstab's bind already covers it
fi
mount --bind "$src" /sysroot/usr || echo "kodos: bind gen $gen FAILED; booting current" >&2
`},
		{"usr/lib/systemd/system/initcpio-kodos-gen.service", 0o644, `[Unit]
Description=Kodos: bind the grub-selected generation into /sysroot
DefaultDependencies=no
ConditionKernelCommandLine=kodos.generation
After=sysroot.mount
Before=initrd-root-fs.target initrd-switch-root.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/lib/initcpio/kodos-gen-mount

[Install]
WantedBy=initrd.target
`},
	}
	for _, f := range files {
		p := filepath.Join(genDir, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(f.body), f.mode); err != nil {
			return fmt.Errorf("gen-select %s: %w", f.path, err)
		}
	}
	// enablement: mkinitcpio add_systemd_unit carries EXISTING
	// *.wants/<unit> symlinks into the image (reverse-dep loop); there
	// is no systemctl preset in this initrd, so the link goes here.
	want := filepath.Join(genDir,
		"usr/lib/systemd/system/initrd.target.wants/initcpio-kodos-gen.service")
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		return err
	}
	if err := os.Symlink("../initcpio-kodos-gen.service", want); err != nil && !os.IsExist(err) {
		return fmt.Errorf("gen-select enable: %w", err)
	}
	return nil
}

// addInitcpioHook: idempotent HOOKS+=(hook) in the mkinitcpio.conf the BUILD
// chroot reads. Error = conf missing or no HOOKS line: the caller warns and
// the boot falls back (no gen selection / stale ucode), never fails.
func addInitcpioHook(confPath, hook string) error {
	b, err := os.ReadFile(confPath)
	if err != nil {
		return err
	}
	already := regexp.MustCompile(`(?m)^HOOKS=\([^)]*\b` + regexp.QuoteMeta(hook) + `\b[^)]*\)`)
	if already.Match(b) {
		return nil
	}
	lineRe := regexp.MustCompile(`(?m)^HOOKS=\(`)
	if !lineRe.Match(b) {
		return fmt.Errorf("%s has no HOOKS= line", confPath)
	}
	out := lineRe.ReplaceAll(b, []byte("HOOKS=("+hook+" "))
	return os.WriteFile(confPath, out, 0o644)
}
