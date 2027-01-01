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
for pkg in parted util-linux e2fsprogs btrfs-progs git openssh wpa_supplicant; do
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