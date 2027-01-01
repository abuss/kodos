#!/bin/sh
# build/usb/mkinstall-usb.sh — build the bare-metal kodos install USB.
#
#   sh build/usb/mkinstall-usb.sh /dev/sdX
#   STAGE_ONLY=1 sh build/usb/mkinstall-usb.sh
#
# Payload staged under build/usb/stage (OUT overrides): bin/kodos, live-host
# APK tools, exactly three standalone target configs, and one launcher/README.
# The booted live host is always Alpine 3.24; kodos install fetches target
# indexes live and no host pacman is needed.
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

# argv: [alpine|arch] [/dev/sdX]. Leading legacy selectors are ignored.
case "${1:-}" in
    alpine|arch) shift ;;
esac
DEV=${1:-}

REPO=$(cd "$(dirname "$0")/../.." && pwd)
REL=${ALPINE_REL:-3.24.4}
CACHE=$REPO/build/usb/iso
RUN=run-install.sh
OUT=${OUT:-$REPO/build/usb/stage}
LIVE_APKS="parted util-linux e2fsprogs btrfs-progs git openssh wpa_supplicant"
KISO=$CACHE/kodos-install-$REL.iso
CONFIRM_MSG="ALL DATA ON $DEV WILL BE DESTROYED (unified kodos install USB, Alpine $REL live host)."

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
    CLOSURE=$(awk -v requested="$LIVE_APKS" '
        function name(token) { sub(/[<>=~].*$/, "", token); return token }
        function resolve(dep,    i, provider, parts) {
            dep = name(dep)
            if (substr(dep, 1, 1) == "!") return
            if (provider_for[dep]) {
                provider = provider_for[dep]
            } else if (version[dep]) {
                provider = dep
            } else if (dep ~ /^(cmd:|so:)/) {
                print "ERROR: unsatisfied live APK dependency " dep > "/dev/stderr"
                failed = 1
                return
            } else {
                print "ERROR: missing live APK package " dep > "/dev/stderr"
                failed = 1
                return
            }
            if (wanted[provider]) return
            wanted[provider] = 1
            split(depends[provider], parts, " ")
            for (i in parts) if (parts[i] != "") resolve(parts[i])
        }
        BEGIN {
            RS = ""
            FS = "\n"
            split(requested, roots, " ")
        }
        {
            pkg = ver = deps = provides = ""
            for (i = 1; i <= NF; i++) {
                if ($i ~ /^P:/) pkg = substr($i, 3)
                else if ($i ~ /^V:/) ver = substr($i, 3)
                else if ($i ~ /^D:/) deps = substr($i, 3)
                else if ($i ~ /^p:/) provides = substr($i, 3)
            }
            if (pkg == "") next
            version[pkg] = ver
            depends[pkg] = deps
            delete offered
            split(provides, offered, " ")
            for (i in offered) if (offered[i] != "") provider_for[name(offered[i])] = pkg
        }
        END {
            for (i in roots) if (roots[i] != "") resolve(roots[i])
            if (failed) exit 1
            for (pkg in wanted) print pkg " " version[pkg]
        }
    ' "$CACHE/main-324.apkindex" | sort)
    [ -n "$CLOSURE" ] || { echo "ERROR: live APK dependency closure is empty" >&2; exit 1; }
    printf '%s\n' "$CLOSURE" | while read -r pk pv; do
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
    cp "$REPO/build/usb/config/alpine-machine.lua" \
       "$REPO/build/usb/arch-config/arch-machine.lua" \
       "$REPO/build/usb/deb-config/debian-machine.lua" "$OUT/config/"
    cp "$REPO/build/usb/run-install.sh" "$REPO/build/usb/live-ssh.sh" \
       "$REPO/build/usb/README.md" "$OUT/"
    stage_live_apks
    echo "unified payload staged in $OUT:"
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

sh "$(dirname "$0")/mkinstall-iso.sh"
[ -s "$KISO" ] || { echo "ERROR: mkinstall-iso.sh produced no $KISO"; exit 1; }
echo "dd $KISO -> $DEV"
dd if="$KISO" of="$DEV" bs=4M status=progress oflag=sync
sync

echo
echo "USB ready. Full walkthrough: /kodos/README.md in the ISO (also on the stick)."
echo "Boot the target from it (BIOS or UEFI, Secure Boot OFF), on the live system:"
echo "  D=\$(find /media /run/media -maxdepth 4 -name $RUN | head -1)"
echo "  cp -a \"\${D%/*}\" /root/kodos"
echo "  sh /root/kodos/$RUN --network-only    # auto Ethernet/Wi-Fi + SSH handoff"
echo "  vi /root/kodos/config/*-machine.lua    # choose the target and /dev/... disk (lsblk)"
echo "  sh /root/kodos/$RUN --dry-run"
echo "  sh /root/kodos/$RUN"
