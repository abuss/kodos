#!/bin/sh
# test-arch-media.sh — host-side checks for the Arch install media payload.
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
TDIR=${TMPDIR:-/tmp/opencode}
STAGE=$TDIR/arch-stage-test
PAYLOAD=$STAGE
WORK=/tmp/kodos-arch-install
DESC_DIR=${ARCH_DESC_DIR:-/tmp/opencode/arch}
export ARCH_DESC_DIR=$DESC_DIR
mkdir -p "$TDIR"

# kodos install creates its --root even for --dry-run, and this host is not
# root, so /mnt is not writable. Point the launcher at a scratch root (the
# live-stick install runs as root, where the /mnt default is correct).
export TARGET_ROOT="$TDIR/arch-target"

sh -n "$REPO/build/usb/mkinstall-usb.sh" || {
    echo "FAIL: staging script syntax"; exit 1;
}
sh -n "$REPO/build/usb/run-install.sh" || {
    echo "FAIL: installer script syntax"; exit 1;
}

if grep -Fq '$TARGET_ROOT/usr' "$REPO/build/usb/run-install.sh"; then
    echo "FAIL: installer must not write static kodos through activated /usr symlink"
    exit 1
fi
grep -Fq 'install --config "$CFG" --binary "$KODOS"' "$REPO/build/usb/run-install.sh" || {
    echo "FAIL: installer must delegate to kodos install with the payload binary seed"
    exit 1
}

grep -Fq 'sh "$PAYLOAD/live-ssh.sh"' "$REPO/build/usb/run-install.sh" || {
    echo "FAIL: installer does not use the unified live SSH script"; exit 1;
}
if grep -Fq 'arch-live-ssh.sh' "$REPO/build/usb/run-install.sh"; then
    echo "FAIL: installer references the removed Arch SSH script"; exit 1;
fi

# --config FILE: any host config name (module-based odin/eszkoz configs)
# must be accepted and passed through; the config/*-machine.lua glob is
# only the default, and the Arch gate reads the repos type, not the file
# name (odin 2026-12-07: odin.lua-style names forced renames and silently
# skipped the btrfs/live gates). Stub kodos: assert the exec receives the
# custom path instead of a globbed default.
CFGTEST=$TDIR/launcher-cfg-test
rm -rf "$CFGTEST"
mkdir -p "$CFGTEST/bin" "$CFGTEST/config"
cp "$REPO/build/usb/run-install.sh" "$CFGTEST/"
printf '#!/bin/sh\necho "KODOS-ARGS: $@"\n' > "$CFGTEST/bin/kodos"
chmod +x "$CFGTEST/bin/kodos"
printf 'return { repos = { base = { type = "arch", mirror = "x" } } }\n' \
    > "$CFGTEST/config/odin.lua"
CFGOUT=$(SKIP_SSHD=1 sh "$CFGTEST/run-install.sh" --dry-run \
    --config "$CFGTEST/config/odin.lua" 2>&1) || true
printf '%s\n' "$CFGOUT" | grep -q -- "--config $CFGTEST/config/odin.lua" || {
    echo "FAIL: --config FILE not accepted/passed to kodos install"
    printf '%s\n' "$CFGOUT" | tail -5
    exit 1
}
# --target selects the matching staged config when multiple files are present.
cp "$CFGTEST/config/odin.lua" "$CFGTEST/config/arch-machine.lua"
CFGOUT=$(SKIP_SSHD=1 sh "$CFGTEST/run-install.sh" --target arch --dry-run 2>&1) || true
printf '%s\n' "$CFGOUT" | grep -q -- "--config $CFGTEST/config/arch-machine.lua" || {
    echo "FAIL: --target arch did not pick config/arch-machine.lua"
    printf '%s\n' "$CFGOUT" | tail -5
    exit 1
}
# the prompted secrets.json must land NEXT TO THE CONFIG kodos reads, not in
# the payload config dir (odin 2026-12-07: --config /root/eszkoz/odin.lua
# prompted for passwords but wrote the sidecar into /root/kodos/config,
# where kodos install never read it: accounts ended up with no password).
mkdir -p "$CFGTEST/eszkoz"
cp "$CFGTEST/config/odin.lua" "$CFGTEST/eszkoz/odin.lua"
printf '\n\n' | SKIP_SSHD=1 sh "$CFGTEST/run-install.sh" --yes \
    --config "$CFGTEST/eszkoz/odin.lua" >/dev/null 2>&1 || true
[ -f "$CFGTEST/eszkoz/secrets.json" ] || {
    echo "FAIL: secrets.json not written next to the --config file"
    exit 1
}
if [ -f "$CFGTEST/config/secrets.json" ]; then
    echo "FAIL: secrets.json still written into the payload config dir"
    exit 1
fi

ARCH_DESC_DIR= PACMAN_BIN=/nonexistent STAGE_ONLY=1 OUT="$STAGE" \
    sh "$REPO/build/usb/mkinstall-usb.sh" arch \
    > "$TDIR/arch-stage-no-pacman.log" 2>&1 || {
    tail -20 "$TDIR/arch-stage-no-pacman.log"; echo "FAIL: staging required pacman"; exit 1;
}

ARCH_DESC_DIR=$DESC_DIR STAGE_ONLY=1 OUT="$STAGE" \
    sh "$REPO/build/usb/mkinstall-usb.sh" arch \
    > "$TDIR/arch-stage.log" 2>&1

for f in bin/kodos config/alpine-machine.lua config/arch-machine.lua \
        config/debian-machine.lua repo/x86_64/APKINDEX.tar.gz live-ssh.sh README.md; do
    [ -s "$STAGE/$f" ] || { echo "FAIL: missing staged $f"; exit 1; }
done
[ "$(find "$STAGE/config" -maxdepth 1 -name '*.lua' | wc -l)" -eq 3 ] || {
    echo "FAIL: stage must contain exactly three config files"; exit 1;
}
[ ! -e "$STAGE/arch-live-ssh.sh" ] || { echo "FAIL: stage has target-specific SSH script"; exit 1; }
[ ! -e "$STAGE/README-arch.md" ] || { echo "FAIL: stage has target-specific README"; exit 1; }
for pkg in parted util-linux e2fsprogs btrfs-progs git openssh wpa_supplicant \
        musl libcrypto3 libssl3 dbus-libs libnl3 pcsc-lite; do
    find "$STAGE/repo/x86_64" -maxdepth 1 -name "$pkg-*.apk" | grep -q . || {
        echo "FAIL: live $pkg apk is not staged"; exit 1;
    }
done
# installs fetch indexes LIVE; the payload must NOT ship stale snapshots
[ ! -e "$STAGE/indexes" ] || { echo "FAIL: staged indexes/ is vestigial"; exit 1; }

"$STAGE/bin/kodos" lua generate.lua "$STAGE/config/arch-machine.lua" \
    | grep -q '"ca-certificates"' || {
    echo "FAIL: staged Arch media IR does not request ca-certificates"; exit 1;
}

# Bare metal: with two console= kernel args the LAST one owns /dev/console, so
# the login prompt lands on the screen (field round 2026-11-20: ttyS0 last left
# a frozen VGA screen with no prompt). The ttyS0 twin stays for qemu rounds.
CONSOLE_LAST=$("$STAGE/bin/kodos" lua generate.lua "$STAGE/config/arch-machine.lua" \
    | jq -r '.actions[] | select(.op=="set_kernel_arguments")
             | .arguments[] | select(startswith("console="))' | tail -1)
if [ "$CONSOLE_LAST" != console=tty0 ]; then
    echo "FAIL: last console= kernel arg is '$CONSOLE_LAST'; bare metal needs tty0 last"
    exit 1
fi

# Separate /home and swap: the bare-metal Arch layout carries the same four
# named partitions as the Alpine example (fixed root, home = rest, fixed
# swap), and the swap partition actually gets initialized.
ARCH_GEN=$("$STAGE/bin/kodos" lua generate.lua "$STAGE/config/arch-machine.lua")

# VT login prompt: systemd 262 ships no autovt@ template, so the IR must
# enable getty@tty1 explicitly or the bare-metal screen ends boot with no
# prompt (field round 2026-11-20).
if ! printf '%s\n' "$ARCH_GEN" \
     | jq -e '.actions[] | select(.op=="enable_service" and .unit=="getty@tty1")' \
     >/dev/null; then
    echo "FAIL: Arch IR does not enable getty@tty1 (no VT login prompt)"; exit 1
fi
PNAMES=$(printf '%s\n' "$ARCH_GEN" | jq -r \
    '[.actions[] | select(.op=="partition_disk") | .partitions[].name] | join(" ")')
if [ "$PNAMES" != "boot root home swap" ]; then
    echo "FAIL: Arch layout partitions = '$PNAMES', want 'boot root home swap'"
    exit 1
fi
if ! printf '%s\n' "$ARCH_GEN" | grep -q '"op": "create_swap"'; then
    echo "FAIL: Arch IR has no create_swap op"; exit 1
fi

# Restore a real staged payload for the later tasks.
ARCH_DESC_DIR=$DESC_DIR STAGE_ONLY=1 OUT="$STAGE" \
    sh "$REPO/build/usb/mkinstall-usb.sh" arch \
    > "$TDIR/arch-stage-restore.log" 2>&1

sh -n "$REPO/build/usb/mkinstall-iso.sh"
ISO=$TDIR/kodos-install-test.iso
STAGE=$STAGE sh "$REPO/build/usb/mkinstall-iso.sh" arch "$ISO" >/dev/null
[ -s "$ISO" ] || { echo "no unified ISO"; exit 1; }
for f in alpine-machine.lua arch-machine.lua debian-machine.lua; do
    xorriso -indev "$ISO" -find "/kodos/config/$f" 2>/dev/null | grep -q "$f" \
        || { echo "ISO missing /kodos/config/$f"; exit 1; }
done
xorriso -indev "$ISO" -find /kodos -maxdepth 1 2>/dev/null | grep -q run-install.sh \
    || { echo "ISO missing /kodos payload"; exit 1; }

DRY=$("$PAYLOAD/run-install.sh" --target arch --dry-run --device /dev/nbd99 2>&1)
printf '%s\n' "$DRY" | grep -q 'repos: arch' \
  || { echo "dry-run has no repo line"; exit 1; }
printf '%s\n' "$DRY" | grep -q 'https://mirror.rackspace.com/archlinux' \
  || { echo "dry-run lost Arch mirror"; exit 1; }
# the plan's stream display truncates the middle for >6 ops, so prove the
# closure resolved via the locked-package count, not a mid-stream op name.
printf '%s\n' "$DRY" | grep -q 'packages locked' \
  || { echo "dry-run locked no packages"; exit 1; }
if printf '%s\n' "$DRY" | grep -qE 'APKINDEX|"type": "apk"|file:///'; then
  echo "Arch dry-run leaked apk/local-repo ops"; exit 1
fi

# --force-wipe must reach the planned stream; the default plan must never wipe.
FORCE=$("$PAYLOAD/run-install.sh" --target arch --dry-run --force-wipe --device /dev/nbd99 2>&1)
if ! printf '%s\n' "$FORCE" | grep -q 'partition_disk(wipe)'; then
    printf '%s\n' "$FORCE" | tail -15
    echo "FAIL: --force-wipe never reaches the planned stream"; exit 1
fi
if printf '%s\n' "$DRY" | grep -q 'wipe'; then
    echo "FAIL: the default install plan wipes a partition table"; exit 1
fi

# The wipe is a device-path confirmation, never a "yes" menu: the operator
# must type what gets destroyed (field round 2026-11-20 bare metal). The
# confirmation now lives inside kodos install (the launcher delegates).
if ! grep -Fq 'Type the device path' "$REPO/executor/install.go"; then
    echo "FAIL: kodos install has no device-path wipe confirmation"; exit 1
fi

# the config embedded at /etc/kodos/config.lua must load on the installed box
EMBED=$TDIR/arch-embedded
rm -rf "$EMBED"; mkdir -p "$EMBED"
for name in config.lua arch-machine.lua; do
  printf '%s\n' "$ARCH_GEN" | jq -r --arg p "/etc/kodos/$name" \
    '.actions[] | select(.op=="write_file" and .path==$p) | .content' \
    > "$EMBED/$name"
  [ -s "$EMBED/$name" ] && ! grep -qx null "$EMBED/$name" \
    || { echo "no embedded /etc/kodos/$name"; exit 1; }
done
lua -e 'local c=dofile(arg[0]); assert(type(c)=="table", "embedded config did not load")' \
    "$EMBED/config.lua"

# Arch day-2 apply is now supported: the docs MUST document it and the
# ca-certificates HTTPS prerequisite. The live-stick installer still runs no
# day-2 apply, so it must not promise one.
grep -q 'kodos apply' "$REPO/build/usb/README-arch.md" \
    || { echo "Arch docs do not document supported kodos apply"; exit 1; }
grep -q 'ca-certificates' "$REPO/build/usb/README-arch.md" \
    || { echo "Arch docs omit the ca-certificates apply prerequisite"; exit 1; }
if grep -q 'kodos apply' "$REPO/build/usb/run-install.sh"; then
  echo "live installer promises day-2 kodos apply"; exit 1
fi
mkdir -p "$TDIR/fakebin"
printf '#!/bin/sh\n[ "$1" = -n -o "$1" = --mountpoint ] && echo /dev/nbd99\nexit 0\n' > "$TDIR/fakebin/findmnt"
printf '#!/bin/sh\necho nbd99\nexit 0\n' > "$TDIR/fakebin/lsblk"
chmod +x "$TDIR/fakebin/findmnt" "$TDIR/fakebin/lsblk"
if PATH="$TDIR/fakebin:$PATH" "$PAYLOAD/run-install.sh" --target arch --dry-run --device /dev/nbd99 2>&1 | grep -q 'USB stick'; then
  : # expected refusal
else
  echo "installer did not refuse the live stick"; exit 1
fi

echo "test-arch-media installer: ok"
