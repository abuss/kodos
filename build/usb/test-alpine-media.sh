#!/bin/sh
# test-alpine-media.sh — host-side checks for the Alpine install media payload.
# The Alpine media installs via first-class `kodos install` with a standalone
# alpine-machine.lua (Arch parity): no embedded system.lua layering, no
# machine.lua/target-config.lua, and kodos delivered as the static payload
# binary seeded into the new generation (--binary), never an apk.
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
TDIR=${TMPDIR:-/tmp/opencode}
STAGE=$TDIR/alpine-stage-test
IR=$TDIR/alpine-media-ir.json
mkdir -p "$TDIR"

# kodos install creates its --root even for --dry-run, and this host is not
# root, so /mnt is not writable. Point the launcher at a scratch root (the
# live-stick install runs as root, where the /mnt default is correct).
export TARGET_ROOT="$TDIR/alpine-target"

sh -n "$REPO/build/usb/mkinstall-usb.sh" || {
    echo "FAIL: staging script syntax"; exit 1;
}
sh -n "$REPO/build/usb/run-install.sh" || {
    echo "FAIL: installer script syntax"; exit 1;
}

# The installer delegates to kodos install with the payload binary seed (the
# Arch-parity contract); it must not hand-roll generate -> lockfile -> exec,
# and must not layer the (now external) system.lua.
grep -Fq 'install --config "$CFG" --binary "$KODOS"' "$REPO/build/usb/run-install.sh" || {
    echo "FAIL: installer must delegate to kodos install with the payload binary seed"; exit 1;
}
if grep -Fq 'generate.lua system.lua' "$REPO/build/usb/run-install.sh"; then
    echo "FAIL: installer still layers the embedded system.lua"; exit 1
fi

STAGE_ONLY=1 OUT="$STAGE" sh "$REPO/build/usb/mkinstall-usb.sh" \
    > "$TDIR/alpine-stage.log" 2>&1 || {
    tail -20 "$TDIR/alpine-stage.log"; echo "FAIL: staging"; exit 1;
}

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

# The superseded layer configs must be gone from the payload.
for f in machine.lua target-config.lua config.lua; do
    [ ! -e "$STAGE/config/$f" ] || { echo "FAIL: staged payload still ships $f"; exit 1; }
done

# Standalone IR from alpine-machine.lua ALONE (no system.lua layer): apk repos,
# the four-partition layout, a machine-id write (Alpine has no auto_machine_id),
# and the day-2 config + its sibling.
"$STAGE/bin/kodos" lua generate.lua "$STAGE/config/alpine-machine.lua" > "$IR"

jq -e '[.actions[] | select(.op=="configure_repos" and .type=="apk")] | length > 0' \
    "$IR" >/dev/null || {
    echo "FAIL: IR has no apk configure_repos"; exit 1;
}
PNAMES=$(jq -r '[.actions[] | select(.op=="partition_disk") | .partitions[].name] | join(" ")' "$IR")
[ "$PNAMES" = "boot root home swap" ] || {
    echo "FAIL: layout partitions = '$PNAMES', want 'boot root home swap'"; exit 1;
}
jq -e '[.actions[] | select(.op=="write_file" and .path=="/etc/machine-id")] | length > 0' \
    "$IR" >/dev/null || {
    echo "FAIL: IR has no /etc/machine-id write (Alpine has no auto_machine_id)"; exit 1;
}
# NanoVM field fix (2026-11-16): the mkinitfs trim must ride in the config.
jq -e '[.actions[] | select(.op=="write_file" and .path=="/etc/mkinitfs/mkinitfs.conf"
         and (.content | test("kms") | not))] | length > 0' \
    "$IR" >/dev/null || {
    echo "FAIL: IR has no kms-free /etc/mkinitfs/mkinitfs.conf write"; exit 1;
}
for p in /etc/kodos/config.lua /etc/kodos/alpine-machine.lua; do
    jq -e --arg p "$p" '[.actions[] | select(.op=="write_file" and .path==$p)] | length > 0' \
        "$IR" >/dev/null || {
        echo "FAIL: IR has no $p write (day-2 config + sibling)"; exit 1;
    }
done

# The config embedded at /etc/kodos/config.lua must load standalone on the
# installed box: its sibling beside it, and no require("system") (the base is
# no longer embedded in the binary).
EMBED=$TDIR/alpine-embedded
rm -rf "$EMBED"; mkdir -p "$EMBED"
for name in config.lua alpine-machine.lua; do
    jq -r --arg p "/etc/kodos/$name" \
        '.actions[] | select(.op=="write_file" and .path==$p) | .content' "$IR" \
        > "$EMBED/$name"
    [ -s "$EMBED/$name" ] && ! grep -qx null "$EMBED/$name" \
        || { echo "FAIL: no embedded /etc/kodos/$name"; exit 1; }
done
if grep -Fq 'require("system")' "$EMBED/config.lua"; then
    echo "FAIL: embedded config requires the removed system.lua"; exit 1
fi
lua -e 'local c=dofile(arg[0]); assert(type(c)=="table", "embedded config did not load")' \
    "$EMBED/config.lua"

# Standalone Debian IR: the selected backend and testing suite must survive
# generation, without Arch-only AUR work, and with boot artifacts planned.
DEB_IR=$TDIR/debian-media-ir.json
"$STAGE/bin/kodos" lua generate.lua "$STAGE/config/debian-machine.lua" > "$DEB_IR"
jq -e '[.actions[] | select(.op=="configure_repos" and .type=="deb" and .suite=="testing")] | length > 0' \
    "$DEB_IR" >/dev/null || {
    echo "FAIL: Debian IR lost distro deb or suite testing"; exit 1;
}
jq -e '[.actions[] | select(.op=="install_aur_packages")] | length == 0' \
    "$DEB_IR" >/dev/null || {
    echo "FAIL: Debian IR contains an AUR action"; exit 1;
}
jq -e '[.actions[] | select(.op=="install_bootloader" and .type=="grub")] | length > 0' \
    "$DEB_IR" >/dev/null || {
    echo "FAIL: Debian IR has no GRUB action"; exit 1;
}
jq -e '[.actions[] | select(.op=="install_packages") | .names[]?] |
    index("linux-image-amd64") != null' "$DEB_IR" >/dev/null || {
    echo "FAIL: Debian IR has no kernel package"; exit 1;
}

# Dry-run through the launcher: reaches the plan; the apk closure resolves via
# the vendored static apk-tools (--apk passes through to kodos install).
DRY=$("$STAGE/run-install.sh" --target alpine --dry-run --device /dev/nbd99 \
        --apk "$REPO/vm/apk-tools-static" 2>&1) || {
    printf '%s\n' "$DRY" | tail -20; echo "FAIL: installer dry-run"; exit 1;
}
printf '%s\n' "$DRY" | grep -q 'dry-run done' || {
    echo "FAIL: installer did not finish its dry-run"; exit 1;
}
# the plan's stream display truncates the middle for >6 ops, so prove the
# closure resolved via the locked-package count, not a mid-stream op name.
printf '%s\n' "$DRY" | grep -q 'packages locked' || {
    echo "FAIL: dry-run locked no packages"; exit 1;
}
printf '%s\n' "$DRY" | grep -q 'repos: apk' || {
    echo "FAIL: dry-run lost the apk repo type"; exit 1;
}
printf '%s\n' "$DRY" | grep -q 'dl-cdn.alpinelinux.org' || {
    echo "FAIL: dry-run lost the Alpine mirror"; exit 1;
}

# Full Debian closure through the staged launcher. Keep the live-host package
# managers visible as sentinels: a Debian dry-run must not execute apt/dpkg.
DEB_FAKEBIN=$TDIR/debian-fakebin
DEB_MIRROR=$TDIR/debian-mirror
mkdir -p "$DEB_FAKEBIN"
rm -rf "$DEB_MIRROR"
for tool in apt apt-get dpkg; do
    printf '#!/bin/sh\necho "target package manager executed: %s" >&2\nexit 91\n' "$tool" > "$DEB_FAKEBIN/$tool"
    chmod +x "$DEB_FAKEBIN/$tool"
done
# A local static index keeps this media test deterministic while exercising
# the real deb index parser and closure resolver through the staged launcher.
: > "$TDIR/debian-Packages"
DEB_DEP_ONE=media-transitive-dep-one
DEB_DEP_TWO=media-transitive-dep-two
DEB_REQUESTED=$(jq -r '.actions[] | select(.op=="install_packages") | .names | length' "$DEB_IR")
jq -r '.actions[] | select(.op=="install_packages") | .names[]' "$DEB_IR" | while IFS= read -r pkg; do
    depends=""
    [ "$pkg" != sudo ] || depends="Depends: $DEB_DEP_ONE"
    printf 'Package: %s\nVersion: 1\nFilename: pool/main/%s.deb\nSHA256: deadbeef\n%s\n\n' \
        "$pkg" "$pkg" "$depends" >> "$TDIR/debian-Packages"
done
printf 'Package: %s\nVersion: 1\nFilename: pool/main/%s.deb\nSHA256: cafebabe\nDepends: %s\n\n' \
    "$DEB_DEP_ONE" "$DEB_DEP_ONE" "$DEB_DEP_TWO" >> "$TDIR/debian-Packages"
printf 'Package: %s\nVersion: 1\nFilename: pool/main/%s.deb\nSHA256: feedface\n\n' \
    "$DEB_DEP_TWO" "$DEB_DEP_TWO" >> "$TDIR/debian-Packages"
for component in main contrib non-free non-free-firmware; do
    mkdir -p "$DEB_MIRROR/dists/testing/$component/binary-amd64"
    gzip -c "$TDIR/debian-Packages" \
        > "$DEB_MIRROR/dists/testing/$component/binary-amd64/Packages.gz"
done
sed -i "s|https://deb.debian.org/debian|file://$DEB_MIRROR|" \
    "$STAGE/config/debian-machine.lua"
DEB_DRY=$(PATH="$DEB_FAKEBIN:$PATH" TARGET_ROOT="$TDIR/debian-target" \
    "$STAGE/run-install.sh" --target deb --dry-run --device /dev/nbd99 2>&1) || {
    printf '%s\n' "$DEB_DRY" | tail -20; echo "FAIL: Debian installer dry-run"; exit 1;
}
DEB_LOCKED=$(printf '%s\n' "$DEB_DRY" | sed -n 's/.* \([0-9][0-9]*\) packages locked/\1/p')
DEB_EXPECTED=$((DEB_REQUESTED + 2))
[ "$DEB_LOCKED" = "$DEB_EXPECTED" ] || {
    echo "FAIL: Debian dry-run locked $DEB_LOCKED packages, want $DEB_EXPECTED ($DEB_REQUESTED + 2)"; exit 1;
}
set --
for component in main contrib non-free non-free-firmware; do
    plain="$DEB_MIRROR/dists/testing/$component/binary-amd64/Packages-plain"
    gzip -dc "$DEB_MIRROR/dists/testing/$component/binary-amd64/Packages.gz" > "$plain"
    set -- "$@" "$plain"
done
DEB_LOCK=$("$STAGE/bin/kodos" lua lockfile.lua 1 "$@" -- \
    "$STAGE/config/debian-machine.lua") || {
    echo "FAIL: Debian lock output failed"; exit 1;
}
for dep in "$DEB_DEP_ONE" "$DEB_DEP_TWO"; do
    printf '%s\n' "$DEB_LOCK" | jq -e --arg dep "$dep" '.packages[$dep] != null' \
        >/dev/null || {
        echo "FAIL: Debian lock output is missing transitive dependency $dep"; exit 1;
    }
done
printf '%s\n' "$DEB_DRY" | grep -Fxq "  repos: deb file://$DEB_MIRROR (testing)" || {
    echo "FAIL: Debian dry-run lost the exact repo/suite line"; exit 1;
}
! printf '%s\n' "$DEB_DRY" | grep -q 'target package manager executed' || {
    echo "FAIL: Debian dry-run executed a target package manager"; exit 1;
}

# --force-wipe must reach the planned stream; the default plan must never wipe.
FORCE=$("$STAGE/run-install.sh" --target alpine --dry-run --force-wipe --device /dev/nbd99 \
        --apk "$REPO/vm/apk-tools-static" 2>&1)
if ! printf '%s\n' "$FORCE" | grep -q 'partition_disk(wipe)'; then
    printf '%s\n' "$FORCE" | tail -15
    echo "FAIL: --force-wipe never reaches the planned stream"; exit 1;
fi
if printf '%s\n' "$DRY" | grep -q 'partition_disk(wipe)'; then
    echo "FAIL: the default install plan wipes a partition table"; exit 1
fi

# The installer must still refuse the USB stick it booted from.
mkdir -p "$TDIR/fakebin"
printf '#!/bin/sh\n[ "$1" = -n -o "$1" = --mountpoint ] && echo /dev/nbd99\nexit 0\n' > "$TDIR/fakebin/findmnt"
printf '#!/bin/sh\necho nbd99\nexit 0\n' > "$TDIR/fakebin/lsblk"
chmod +x "$TDIR/fakebin/findmnt" "$TDIR/fakebin/lsblk"
if PATH="$TDIR/fakebin:$PATH" "$STAGE/run-install.sh" --target alpine --dry-run --device /dev/nbd99 2>&1 | grep -q 'USB stick'; then
    : # expected refusal
else
    echo "installer did not refuse the live stick"; exit 1
fi

# Docs freshness: the runbooks must describe the shipped flow — no retired
# media-config tokens, and the new config name must appear.
for f in "$REPO/docs/INSTALL.md" "$REPO/build/usb/README.md"; do
    if grep -q 'target-config\.lua\|config/machine\.lua' "$f"; then
        echo "FAIL: $(basename "$(dirname "$f")")/$(basename "$f") names a retired media config"; exit 1
    fi
done
grep -q 'alpine-machine\.lua' "$REPO/docs/INSTALL.md" || {
    echo "FAIL: docs/INSTALL.md never mentions alpine-machine.lua"; exit 1
}

echo "test-alpine-media installer: ok"