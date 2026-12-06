#!/bin/sh
# build/usb/mkinstall-arch-usb.sh — stage (and later burn) Arch install media.
#
#   STAGE_ONLY=1 sh build/usb/mkinstall-arch-usb.sh   # stage payload only
#   sh build/usb/mkinstall-arch-usb.sh /dev/sdX       # whole stick, ERASED
#
# The booted live host is still the Alpine 3.24 standard ISO; the payload
# grafted at /kodos carries the static kodos binary and a standalone Arch
# machine config. NO index snapshots ship: kodos install/apply fetches every
# repo index LIVE from the mirror at startup. Host pacman -Sy runs here only
# as a build-time sanity check that the repo feed works (DB trust oracle).
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
REL=${ALPINE_REL:-3.24.4}
CACHE=$REPO/build/usb/iso
OUT=${OUT:-$REPO/build/usb/arch-stage}
ARCH_MIRROR=${ARCH_MIRROR:-https://mirror.rackspace.com/archlinux}
PACMAN_BIN=${PACMAN_BIN:-pacman}
# Optional pre-staged desc snapshots: lets a non-root host stage media without
# sudo. Real builds leave this unset so pacman remains the DB trust oracle.
ARCH_DESC_DIR=${ARCH_DESC_DIR:-}
export ARCH_DESC_DIR
# Per-run DBROOT under $OUT: a fixed shared path let a `sudo` build leave
# root-owned files that a later non-root run (or the media test) could not
# `rm -rf`. fetch_arch_dbs recreates it fresh each time, so nothing depends on
# it persisting.
DBROOT=${DBROOT:-$OUT/arch-media-work}
DBPATH=$DBROOT/db
PACMAN_CACHE=$DBROOT/cache

# Build-time DB sanity check only (the output is verified, never staged):
# installs lock against live indexes fetched by kodos itself, so stale media
# never blocks an install. ARCH_DESC_DIR lets a non-root host skip pacman.
fetch_arch_dbs() {
    VERIFY=$DBROOT/verify
    if [ -n "$ARCH_DESC_DIR" ]; then
        for r in core extra; do
            [ -s "$ARCH_DESC_DIR/$r.desc" ] || {
                echo "ERROR: $ARCH_DESC_DIR/$r.desc missing or empty" >&2
                exit 1
            }
        done
        return
    fi
    command -v "$PACMAN_BIN" >/dev/null 2>&1 || {
        echo "ERROR: $PACMAN_BIN not found (host pacman is the sync DB trust oracle)" >&2
        exit 1
    }
    rm -rf "$DBROOT"
    mkdir -p "$DBPATH" "$PACMAN_CACHE" "$VERIFY"
    cat > "$DBROOT/pacman.conf" <<EOF
[options]
DBPath = $DBPATH/
CacheDir = $PACMAN_CACHE/
GPGDir = /etc/pacman.d/gnupg/
LogFile = $DBROOT/pacman.log
SigLevel = Required DatabaseOptional
LocalFileSigLevel = Optional
[core]
Server = $ARCH_MIRROR/core/os/x86_64
[extra]
Server = $ARCH_MIRROR/extra/os/x86_64
EOF
    "$PACMAN_BIN" -Sy --config "$DBROOT/pacman.conf" >/dev/null || {
        echo "ERROR: pacman -Sy failed (Arch DB trust oracle)" >&2
        exit 1
    }
    for r in core extra; do
        dbf=$DBPATH/sync/$r.db
        [ -e "$dbf" ] || { echo "ERROR: pacman did not produce $r sync DB" >&2; exit 1; }
        tar -xzOf "$dbf" --wildcards '*/desc' > "$VERIFY/$r.desc" 2>/dev/null || true
        [ -s "$VERIFY/$r.desc" ] || {
            echo "ERROR: $r desc snapshot empty or missing from $dbf" >&2
            exit 1
        }
    done
}

# These apks equip the ALPINE LIVE HOST (parted/lsblk/mkfs.ext4 for the
# executor's storage ops). They are never installed on the Arch target.
stage_live_apks() {
    mkdir -p "$OUT/repo/x86_64"
    for pk in parted util-linux e2fsprogs btrfs-progs; do
        pv=$(awk -v p="$pk" '$0=="P:"p{f=1} f&&/^V:/{print substr($0,3); exit}' \
            "$CACHE/main-324.apkindex")
        [ -n "$pv" ] || { echo "ERROR: $pk missing from Alpine index snapshot" >&2; exit 1; }
        [ -s "$CACHE/$pk-$pv.apk" ] || {
            mkdir -p "$CACHE"
            curl -sf "https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/$pk-$pv.apk" \
                -o "$CACHE/$pk-$pv.apk"
        }
        cp "$CACHE/$pk-$pv.apk" "$OUT/repo/x86_64/"
    done
    "$REPO/vm/apk-tools-static" index --allow-untrusted --no-warnings \
        -o "$OUT/repo/x86_64/APKINDEX.tar.gz" "$OUT"/repo/x86_64/*.apk
}

stage_payload() {
    rm -rf "$OUT"
    mkdir -p "$OUT/bin" "$OUT/config"
    (cd "$REPO/executor" && CGO_ENABLED=0 go build -o "$OUT/bin/kodos" .)
    cp "$REPO"/build/usb/arch-config/*.lua "$OUT/config/"
    cp "$REPO"/build/usb/arch-run-install.sh "$REPO"/build/usb/arch-live-ssh.sh \
        "$REPO"/build/usb/README-arch.md "$OUT/"
    fetch_arch_dbs
    stage_live_apks
    echo "Arch payload staged in $OUT:"
    find "$OUT" -mindepth 1 -maxdepth 2 | sort
}

stage_payload
if [ -n "${STAGE_ONLY:-}" ]; then
    echo "STAGE_ONLY: no device touched"
    exit 0
fi

DEV=${1:-}
[ -b "$DEV" ] || { echo "usage: $0 /dev/sdX  (the WHOLE USB stick; it is erased)"; exit 2; }
if lsblk -n -o MOUNTPOINT "$DEV" 2>/dev/null | grep -q '[^[:space:]]'; then
    echo "ERROR: $DEV (or a partition of it) is mounted. Not the stick you mean?"
    exit 1
fi

echo "ALL DATA ON $DEV WILL BE DESTROYED (kodos install USB, Arch x86_64)."
printf 'type the device name to confirm: '
read -r CONFIRM
[ "$CONFIRM" = "$DEV" ] || { echo "not confirmed; aborted"; exit 1; }

KISO=$CACHE/kodos-arch-install-$REL.iso
sh "$(dirname "$0")/mkinstall-arch-iso.sh"
[ -s "$KISO" ] || { echo "ERROR: mkinstall-arch-iso.sh produced no $KISO"; exit 1; }
echo "dd $KISO -> $DEV"
dd if="$KISO" of="$DEV" bs=4M status=progress oflag=sync
sync

echo
echo "USB ready. Full walkthrough: /kodos/README-arch.md in the ISO (also on the stick)."
echo "Boot the target from it (BIOS or UEFI, Secure Boot OFF), on the live system:"
echo "  ifconfig eth0 up && udhcpc -i <if>   # network is required"
echo "  D=\$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)"
echo "  cp -a \"\${D%/*}\" /root/kodos"
echo "  vi /root/kodos/config/arch-machine.lua    # the /dev/... disk line (lsblk)"
echo "  sh /root/kodos/arch-run-install.sh --dry-run"
echo "  sh /root/kodos/arch-run-install.sh"
