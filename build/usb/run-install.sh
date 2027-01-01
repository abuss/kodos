#!/bin/sh
# build/usb/run-install.sh — install bootstrap, run ON the booted Alpine live
# stick. ONE launcher for both distro targets: the target is detected from
# the payload's config/*-machine.lua. The heavy lifting is INSIDE
# `kodos install` (#10): confirmation, disk guards, --device retarget,
# generate->lock->exec, the payload-binary seed, sync+unmount. This launcher
# keeps only what only the live media can do: equipping the ALPINE LIVE HOST
# (parted/mkfs.*/lsblk via apk — host package management, nothing else can
# do it, and it never touches the target). The Arch target additionally
# preps the live btrfs kernel driver and starts live sshd (SKIP_SSHD=1 opts
# out) — both gated on the config name below.
#
# Find the read-only payload and copy it first:
#   D=$(find /media /run/media -maxdepth 4 -name run-install.sh | head -1)
#   cp -a "${D%/*}" /root/kodos
#   vi /root/kodos/config/*-machine.lua   # the /dev/... disk line (lsblk)
#   sh /root/kodos/run-install.sh --dry-run
#   sh /root/kodos/run-install.sh
#   sh /root/kodos/run-install.sh --config config/odin.lua   # host config
#   sh /root/kodos/run-install.sh --network-only # SSH handoff for scp/git config
# (any name; without --config the staged config/*-machine.lua is used)
set -eu

PAYLOAD=$(cd "$(dirname "$0")" && pwd)
KODOS=$PAYLOAD/bin/kodos

# Flags the launcher itself needs. Rotate retained arguments to the end so
# stripping remains positional and preserves spaces/quoting exactly.
CFG=""
TARGET=""
DRY=""
DEVQ=""
NETWORK_ONLY=""
remaining=$#
while [ "$remaining" -gt 0 ]; do
    case "$1" in
        --target)
            [ "$remaining" -gt 1 ] || { echo "ERROR: --target requires alpine, arch, or deb" >&2; exit 1; }
            TARGET=$2
            shift 2
            remaining=$((remaining - 2))
            ;;
        --config)
            [ "$remaining" -gt 1 ] || { echo "ERROR: $1 requires a value" >&2; exit 1; }
            CFG=$2
            shift 2
            remaining=$((remaining - 2))
            ;;
        --device)
            [ "$remaining" -gt 1 ] || { echo "ERROR: $1 requires a value" >&2; exit 1; }
            DEVQ=$2
            shift 2
            set -- "$@" --device "$DEVQ"
            remaining=$((remaining - 2))
            ;;
        --network-only)
            NETWORK_ONLY=1
            shift
            remaining=$((remaining - 1))
            ;;
        *)
            argument=$1
            [ "$argument" != --dry-run ] || DRY=1
            shift
            set -- "$@" "$argument"
            remaining=$((remaining - 1))
            ;;
    esac
done

[ -z "$DRY" ] || [ -z "$NETWORK_ONLY" ] || {
    echo "ERROR: cannot combine --dry-run with --network-only" >&2
    exit 1
}
[ -z "$CFG" ] || [ -z "$TARGET" ] || {
    echo "ERROR: cannot combine --config with --target" >&2
    exit 1
}
if [ -n "$TARGET" ]; then
    case "$TARGET" in
        alpine) CFG=$PAYLOAD/config/alpine-machine.lua ;;
        arch) CFG=$PAYLOAD/config/arch-machine.lua ;;
        deb) CFG=$PAYLOAD/config/debian-machine.lua ;;
        *) echo "ERROR: unknown target '$TARGET' (expected alpine, arch, or deb)" >&2; exit 1 ;;
    esac
    if [ -z "$NETWORK_ONLY" ]; then
        [ -f "$CFG" ] || { echo "ERROR: target config not found: $CFG" >&2; exit 1; }
    fi
elif [ -z "$CFG" ] && [ -z "$NETWORK_ONLY" ]; then
    if [ -t 0 ]; then
        printf 'Select target (1=alpine, 2=arch, 3=deb): '
        IFS= read -r selection
        case "$selection" in
            1) CFG=$PAYLOAD/config/alpine-machine.lua ;;
            2) CFG=$PAYLOAD/config/arch-machine.lua ;;
            3) CFG=$PAYLOAD/config/debian-machine.lua ;;
            *) echo "ERROR: invalid target selection" >&2; exit 1 ;;
        esac
    else
        echo 'ERROR: select a target with --target alpine|arch|deb or provide --config FILE' >&2
        exit 1
    fi
    [ -f "$CFG" ] || { echo "ERROR: target config not found: $CFG" >&2; exit 1; }
fi
if [ -z "$NETWORK_ONLY" ] && [ -n "$CFG" ]; then
    [ -f "$CFG" ] || { echo "ERROR: config not found: $CFG" >&2; exit 1; }
fi

[ -x "$KODOS" ] || { echo "ERROR: no $KODOS (payload copied wrong?)"; exit 1; }

network_ready() {
    ip route show default 2>/dev/null | grep -q 'default'
}

wireless_interfaces() {
    iw dev 2>/dev/null | awk '$1 == "Interface" { print $2 }'
}

ensure_network() {
    [ -z "$DRY" ] || return 0
    network_ready && return 0

    echo "network: no default route; trying Ethernet"
    wifi=$(wireless_interfaces)
    links=$(ip -o link show 2>/dev/null)
    active=$(printf '%s\n' "$links" | awk -F: '!/NO-CARRIER/ {gsub(/^[ ]+/, "", $2); print $2}')
    inactive=$(printf '%s\n' "$links" | awk -F: '/NO-CARRIER/ {gsub(/^[ ]+/, "", $2); print $2}')
    for iface in $active $inactive; do
        [ "$iface" = lo ] && continue
        case " $wifi " in *" $iface "*) continue ;; esac
        ifconfig "$iface" up 2>/dev/null || true
        udhcpc -n -q -i "$iface" 2>/dev/null && network_ready && return 0
    done

    wifi=$(printf '%s\n' "$wifi" | awk 'NF { print; exit }')
    [ -n "$wifi" ] || {
        echo "ERROR: no Ethernet lease and no wireless interface found" >&2
        return 1
    }
    if ! command -v wpa_supplicant >/dev/null 2>&1; then
        apk add --allow-untrusted --repository "$PAYLOAD/repo" wpa_supplicant >/dev/null || {
            echo "ERROR: wireless interface $wifi found, but wpa_supplicant is unavailable from the payload" >&2
            return 1
        }
    fi
    printf 'Wi-Fi SSID: '
    IFS= read -r ssid || true
    [ -n "$ssid" ] || { echo "ERROR: Wi-Fi SSID is empty" >&2; return 1; }
    printf 'Wi-Fi passphrase: '
    stty -echo 2>/dev/null || true
    IFS= read -r psk || true
    stty echo 2>/dev/null || true
    printf '\n'
    [ -n "$psk" ] || { echo "ERROR: Wi-Fi passphrase is empty" >&2; return 1; }

    conf=$(mktemp /tmp/kodos-wifi.XXXXXX)
    trap 'rm -f "$conf"' EXIT INT TERM
    chmod 600 "$conf"
    printf '%s\n' "$psk" | wpa_passphrase "$ssid" > "$conf"
    ifconfig "$wifi" up
    wpa_supplicant -B -i "$wifi" -c "$conf" >/dev/null || {
        echo "ERROR: Wi-Fi association failed for $ssid on $wifi" >&2
        return 1
    }
    rm -f "$conf"
    unset psk
    associated=""
    n=0
    while [ "$n" -lt 20 ]; do
        if iw dev "$wifi" link 2>/dev/null | grep -q 'Connected to'; then
            associated=1
            break
        fi
        sleep 1
        n=$((n + 1))
    done
    [ -n "$associated" ] || { echo "ERROR: Wi-Fi did not associate with $ssid" >&2; return 1; }
    udhcpc -n -q -i "$wifi" 2>/dev/null || {
        echo "ERROR: Wi-Fi associated, but DHCP failed on $wifi" >&2
        return 1
    }
    network_ready || { echo "ERROR: Wi-Fi DHCP completed without a default route" >&2; return 1; }
}

ensure_network || exit 1

if [ -n "$NETWORK_ONLY" ]; then
    if ! command -v sshd >/dev/null 2>&1 || ! command -v git >/dev/null 2>&1; then
        apk add --allow-untrusted \
            --repository "$PAYLOAD/repo" \
            --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/main \
            --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/community \
            openssh openssh-server-common-openrc git || exit 1
    fi
    sh "$PAYLOAD/live-ssh.sh"
    echo "Network/SSH ready. Copy a config with scp, then run this script with --config /path/to/config.lua."
    exit 0
fi

[ -f "$CFG" ] || { echo "ERROR: no --config FILE and no config/*-machine.lua in $PAYLOAD"; exit 1; }
command -v blkid >/dev/null || { echo "ERROR: blkid missing (util-linux); boot the ALPINE standard stick, not some other stick"; exit 1; }

# Backend gates come from the selected config's authoritative base type, not
# from --target, the config filename, or unrelated type fields.
BASE_TYPE=$(awk '
function emit(token) {
    if (token == "{") {
        depth++
        if (pending == "repos" && !repos) repos = depth
        else if (pending == "base" && repos && depth == repos + 1) base = depth
        pending = ""
    } else if (token == "}") {
        if (depth == base) base = 0
        if (depth == repos) repos = 0
        depth--
        pending = ""
    } else if (token == "=") {
        want_value = 1
    } else if (substr(token, 1, 1) == "\"") {
        if (want_value && pending == "type" && base && depth == base) {
            print substr(token, 2)
            exit
        }
        want_value = 0
    } else {
        pending = token
        want_value = 0
    }
}
{
    line = $0
    for (i = 1; i <= length(line); i++) {
        if (block_comment) {
            rest = substr(line, i)
            end_at = index(rest, "]]")
            if (!end_at) break
            i += end_at + 1
            block_comment = 0
            continue
        }
        c = substr(line, i, 1)
        n = substr(line, i + 1, 1)
        if (c == "-" && n == "-") {
            if (substr(line, i, 4) == "--[[") {
                block_comment = 1
                i += 3
                continue
            }
            break
        }
        if (c ~ /[[:space:]]/ || c == ",") continue
        if (c == "\"" || c == "\047") {
            quote = c
            value = ""
            for (i++; i <= length(line); i++) {
                c = substr(line, i, 1)
                if (c == "\\" && i < length(line)) {
                    i++
                    value = value substr(line, i, 1)
                } else if (c == quote) {
                    break
                } else value = value c
            }
            emit("\"" value)
        } else if (c == "{" || c == "}" || c == "=") {
            emit(c)
        } else if (c ~ /[[:alpha:]_]/) {
            value = c
            while (substr(line, i + 1, 1) ~ /[[:alnum:]_]/) {
                value = value substr(line, ++i, 1)
            }
            emit(value)
        }
    }
}' "$CFG")
IS_ARCH=""
IS_DEB=""
IS_ALPINE=""
[ "$BASE_TYPE" != arch ] || IS_ARCH=1
[ "$BASE_TYPE" != deb ] || IS_DEB=1
[ "$BASE_TYPE" != apk ] || IS_ALPINE=1

# refuse to install onto the stick we are running from (dry-run too: it is
# a config mistake worth catching early)
[ -n "$DEVQ" ] || DEVQ=$(grep -o '"/dev/[a-z0-9/]*"' "$CFG" | head -1 | tr -d '"')
[ -n "$DEVQ" ] || DEVQ=$(grep -o '"/dev/[a-z0-9/]*"' "$CFG" | head -1 | tr -d '"')
if [ -n "$DEVQ" ]; then
    SRC=$(findmnt -n -o SOURCE "$PAYLOAD" 2>/dev/null || true)
    if [ -n "$SRC" ]; then
        USBDISK=$(lsblk -n -o PKNAME "$SRC" 2>/dev/null | head -1)
        [ -n "$USBDISK" ] || USBDISK=$(basename "$SRC" | sed 's/p[0-9]*$//; s/[0-9]*$//')
        if [ "/dev/$USBDISK" = "$DEVQ" ]; then
            echo "ERROR: $DEVQ is the USB stick this script runs from. Pick the"
            echo "machine's own disk in $CFG (lsblk) and re-run."
            exit 1
        fi
    fi
fi

# live-host tools the executor's storage ops shell out to. parted rides in
# the payload repo (offline); the rest resolve from the mirror (network is
# an install assumption anyway). dry-run only warns: never apk on a plan.
MISSING=""
command -v parted    >/dev/null || MISSING="$MISSING parted"
command -v mkfs.ext4 >/dev/null || MISSING="$MISSING e2fsprogs"
[ -z "$IS_ARCH" ] || command -v mkfs.btrfs >/dev/null || MISSING="$MISSING btrfs-progs"
command -v lsblk     >/dev/null || MISSING="$MISSING util-linux"

if [ -n "$MISSING" ] && [ -z "$DRY" ]; then
    echo "installing from payload repo + mirror:$MISSING"
    apk add --allow-untrusted \
        --repository "$PAYLOAD/repo" \
        --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/main \
        --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/community \
        $MISSING || { echo "ERROR: apk add$MISSING failed"; exit 1; }
elif [ -n "$MISSING" ]; then
    echo "WARN: dry-run would install live tools:$MISSING" >&2
fi

# Btrfs module preparation is Arch-only. The standard ISO carries the module
# tree; if it is still unavailable, install the package matching the running
# kernel and retry once.
if [ -n "$IS_ARCH" ] && [ -n "$DRY" ]; then
    echo "WARN: no kernel btrfs driver for $(uname -r) — btrfs mounts will fail" >&2
elif [ -n "$IS_ARCH" ] && ! modprobe btrfs >/dev/null 2>&1; then
    . /etc/os-release
    KVER=v${VERSION_ID%.*}
    KVAR=$(uname -r | sed -nE 's/.*-(lts|virt)$/\1/p')
    [ -n "$KVAR" ] || KVAR=lts
    KREL=$(uname -r | sed -E 's/^([0-9.]+)-([0-9]+)-(lts|virt)$/\1-r\2/')
    echo "installing live kernel modules: linux-$KVAR=$KREL"
    apk add --allow-untrusted \
        --repository "$PAYLOAD/repo" \
        --repository "https://dl-cdn.alpinelinux.org/alpine/$KVER/main" \
        "linux-$KVAR=$KREL" 2>/dev/null ||
        apk add --allow-untrusted \
            --repository "https://dl-cdn.alpinelinux.org/alpine/$KVER/main" \
            "linux-$KVAR" || true
    modprobe btrfs >/dev/null 2>&1 ||
        echo "WARN: kernel btrfs driver still missing (linux-virt version != $(uname -r)?)" >&2
fi

# ---- live-host sshd: every install session remotely reachable ----
# (SKIP_SSHD=1 to opt out; needs LAN, which the install needs anyway.)
if [ -z "$DRY" ] && [ -z "${SKIP_SSHD:-}" ]; then
    sh "$PAYLOAD/live-ssh.sh" || echo "WARN: live sshd setup failed; continuing on the console" >&2
fi

# ---- secrets: shipped sidecar, else prompt for root + install user ----
# written NEXT TO THE CONFIG kodos reads (its config dir), and kodos install
# stages it into the target itself. A --config outside the payload must
# carry its sidecar with it (odin 2026-12-07: the payload-dir path left the
# prompted passwords where kodos never looked).
SECRETS=$(dirname "$CFG")/secrets.json
if [ ! -f "$SECRETS" ] && [ -z "$DRY" ]; then
    command -v openssl >/dev/null || {
        echo "ERROR: no $SECRETS and no openssl to hash passwords."; exit 1; }
    printf 'root password (empty = account locked, no password login): '
    stty -echo 2>/dev/null || true
    IFS= read -r P1 || true
    stty echo 2>/dev/null || true
    printf '\nabuss password (empty = no password): '
    stty -echo 2>/dev/null || true
    IFS= read -r P2 || true
    stty echo 2>/dev/null || true
    printf '\n'
    H1=""; H2=""
    [ -n "$P1" ] && H1=$(openssl passwd -6 "$P1")
    [ -n "$P2" ] && H2=$(openssl passwd -6 "$P2")
    printf '{\n  "users.root.hashed_password": "%s",\n  "users.abuss.hashed_password": "%s"\n}\n' \
        "$H1" "$H2" > "$SECRETS"
    chmod 600 "$SECRETS"
fi

# ---- the install ----
# --binary: the payload binary IS the package for the target's /usr/bin/kodos
# (no repo package exists on day 0). Flags pass through: --dry-run --yes
# --force-wipe --device /dev/sdX --root DIR (--apk only applies to Alpine).
exec "$KODOS" install --config "$CFG" --binary "$KODOS" --root "${TARGET_ROOT:-/mnt/kodos-target}" "$@"
