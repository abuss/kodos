#!/bin/sh
# build/usb/mkinstall-usb.sh — build the bare-metal kodos install USB (both distros).
#
#   sh build/usb/mkinstall-usb.sh /dev/sdX            # Alpine target, whole stick
#   sh build/usb/mkinstall-usb.sh arch /dev/sdX       # Arch target (or use the
#                                                     # mkinstall-arch-usb.sh wrapper)
#   STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh [arch] # stage payload dir only (testing)
#
# Payload staged under build/usb/stage (arch: build/usb/arch-stage; OUT=...
# overrides): bin/kodos (static, from executor/), repo/x86_64 (live-host tools
# + APKINDEX; no kodos.apk), config/ (standalone machine config), the
# run-install launcher. No index snapshots: kodos install fetches every repo
# index LIVE from the mirror at startup.
#
# For the Arch payload the booted live host is STILL the Alpine 3.24 standard
# ISO; the payload carries the standalone Arch machine config. Host pacman -Sy
# runs here only as a build-time sanity check that the Arch repo feed works
# (DB trust oracle; its output is verified into $DBROOT/verify, never staged).
# ARCH_DESC_DIR (known-good desc files) lets a non-root host skip pacman;
# real builds leave it unset so pacman remains the DB trust oracle.
#
# The stick = the kodos INSTALL ISO (mkinstall-iso.sh: Alpine standard ISO
# re-mastered with xorriso, payload grafted read-only at /kodos) dd'd onto the
# whole device: isohybrid, boots BIOS+UEFI. Boot the stick, bring up
# Ethernet, then find the payload the live auto-mounts:
#   D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
#   cp -a "${D%/*}" /root/kodos && sh /root/kodos/run-install.sh
#
# The earlier design (Alpine ISO dd + carved ext4 KODOS partition) died on
# its FIRST physical round (2026-11-16), three independent ways: sgdisk
# refuses the ISO's hybrid-DOS table ("Invalid partition data!" — parted
# works); the payload partition is then unmountable on the live (the
# automounter holds the WHOLE disk as ISO9660 at /media/vda and busybox
# mount/losetup exclusive-opens on its partitions fail EBUSY); and it was
# never needed: the installer edits/works from its copy under /root/kodos
# anyway. Burn the ISO; the payload travels inside it.
set -eu

# argv: [alpine|arch] [/dev/sdX] — the bare `... /dev/sdX` form stays Alpine.
TARGET=alpine
case "${1:-}" in
    alpine|arch) TARGET=$1; DEV=${2:-} ;;
    *)           DEV=${1:-} ;;
esac

REPO=$(cd "$(dirname "$0")/../.." && pwd)
REL=${ALPINE_REL:-3.24.4}
CACHE=$REPO/build/usb/iso

# The five real differences between the two media, and nothing else.
case $TARGET in
alpine)
    OUT=${OUT:-$REPO/build/usb/stage}
    LIVE_APKS="parted util-linux"
    CFG_DIR=$REPO/build/usb/config
    EXTRA_FILES="$REPO/build/usb/run-install.sh"
    DOC=README.md; RUN=run-install.sh; MACHINE=alpine-machine.lua
    ISO_SCRIPT=mkinstall-iso.sh; KISO=$CACHE/kodos-install-$REL.iso
    CONFIRM_MSG="ALL DATA ON $DEV WILL BE DESTROYED (kodos install USB, Alpine $REL)."
    ;;
arch)
    OUT=${OUT:-$REPO/build/usb/arch-stage}
    LIVE_APKS="parted util-linux e2fsprogs btrfs-progs"
    CFG_DIR=$REPO/build/usb/arch-config
    EXTRA_FILES="$REPO/build/usb/arch-run-install.sh $REPO/build/usb/arch-live-ssh.sh"
    DOC=README-arch.md; RUN=arch-run-install.sh; MACHINE=arch-machine.lua
    ISO_SCRIPT=mkinstall-arch-iso.sh; KISO=$CACHE/kodos-arch-install-$REL.iso
    CONFIRM_MSG="ALL DATA ON $DEV WILL BE DESTROYED (kodos install USB, Arch x86_64)."
    ;;
esac
ARCH_MIRROR=${ARCH_MIRROR:-https://mirror.rackspace.com/archlinux}
PACMAN_BIN=${PACMAN_BIN:-pacman}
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

# These apks equip the ALPINE LIVE HOST (parted/lsblk/mkfs.* for the
# executor's storage ops). They are never installed on any target.
stage_live_apks() {
    mkdir -p "$OUT/repo/x86_64"
    # build-cache index (pins the live-host tool apks below); not shipped
    [ -s "$CACHE/main-324.apkindex" ] || {
        mkdir -p "$CACHE"
        curl -sf "https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/APKINDEX.tar.gz" \
            | tar -xzO APKINDEX > "$CACHE/main-324.apkindex"
    }
    for pk in $LIVE_APKS; do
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
    # payload-local index over exactly what we ship (live-host tools only)
    "$REPO/vm/apk-tools-static" index --allow-untrusted --no-warnings \
        -o "$OUT/repo/x86_64/APKINDEX.tar.gz" "$OUT"/repo/x86_64/*.apk
}

stage_payload() {
    rm -rf "$OUT"
    mkdir -p "$OUT/bin" "$OUT/config"
    (cd "$REPO/executor" && CGO_ENABLED=0 go build -o "$OUT/bin/kodos" .)
    # kodos itself is this static binary — no kodos.apk, no repo needed to
    # deliver it (same on both media). The repo above carries only the
    # live installer host's tools.
    cp "$CFG_DIR"/*.lua "$OUT/config/"
    # shellcheck disable=SC2086  # deliberate word-split file list
    cp $EXTRA_FILES "$REPO/build/usb/$DOC" "$OUT/"
    [ "$TARGET" = arch ] && fetch_arch_dbs
    stage_live_apks
    echo "$TARGET payload staged in $OUT:"
    find "$OUT" -mindepth 1 -maxdepth 2 | sort
}

stage_payload
if [ -n "${STAGE_ONLY:-}" ]; then
    echo "STAGE_ONLY: no device touched"
    exit 0
fi

[ -b "$DEV" ] || { echo "usage: $0 [alpine|arch] /dev/sdX  (the WHOLE USB stick; it is erased)"; exit 2; }
if lsblk -n -o MOUNTPOINT "$DEV" 2>/dev/null | grep -q '[^[:space:]]'; then
    echo "ERROR: $DEV (or a partition of it) is mounted. Not the stick you mean?"
    exit 1
fi

echo "$CONFIRM_MSG"
printf 'type the device name to confirm: '
read -r CONFIRM
[ "$CONFIRM" = "$DEV" ] || { echo "not confirmed; aborted"; exit 1; }

sh "$(dirname "$0")/$ISO_SCRIPT"
[ -s "$KISO" ] || { echo "ERROR: $ISO_SCRIPT produced no $KISO"; exit 1; }
echo "dd $KISO -> $DEV"
dd if="$KISO" of="$DEV" bs=4M status=progress oflag=sync
sync

echo
echo "USB ready. Full walkthrough: /kodos/$DOC in the ISO (also on the stick)."
echo "Boot the target from it (BIOS or UEFI, Secure Boot OFF), on the live system:"
echo "  ifconfig eth0 up && udhcpc -i <if>   # network is required"
echo "  D=\$(find /media /run/media -maxdepth 4 -name $RUN | head -1)"
echo "  cp -a \"\${D%/*}\" /root/kodos"
echo "  vi /root/kodos/config/$MACHINE    # the /dev/... disk line (lsblk)"
echo "  sh /root/kodos/$RUN --dry-run"
echo "  sh /root/kodos/$RUN"
