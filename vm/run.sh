#!/bin/sh
# run.sh — qcow2 end-to-end test: install the layered eszkoz config into a
# VM disk with the executor, then boot it.
#   vm/run.sh          install + boot (Ctrl-a x quits qemu)
#   vm/run.sh install  just install   vm/run.sh boot   just boot
#   vm/run.sh fresh    delete the disk first
#   vm/run.sh guest '<cmd>'      run <cmd> inside the BOOTED guest (ssh 2222)
#   vm/run.sh guest-file F [DIR] copy F into the guest (default: its repo dir)
# Everything is idempotent: re-running install re-partitions nothing
# (partition table/fs checks) and re-creates generation N+... as designed.
set -eu
VMDIR=$(cd "$(dirname "$0")" && pwd)
REPO=$(dirname "$VMDIR")
D=/tmp/opencode
DISK=$VMDIR/vm-disk.qcow2
# repo-local VM root: NEVER pick a path that may live inside the host's own
# live storage (e.g. /var/tmp canonicalized into /kod/store on a kodos host)
MNT=$VMDIR/mnt
MNT_LEGACY=/var/tmp/kodos-vm-root
NBD=/dev/nbd0

FRESH=0
if [ "${1:-}" = fresh ]; then FRESH=1; fi
PHASE=${1:-all}; [ "$PHASE" = fresh ] && PHASE=all

if [ "$(id -u)" -ne 0 ]; then
    # the in-guest phases are a plain ssh client: they need no root here
    case "$PHASE" in
        guest|guest-file) ;;
        *) exec sudo env APK_BIN="${APK_BIN:-}" "$0" "$@" ;;
    esac
fi
if [ "$FRESH" = 1 ]; then rm -f "$DISK"; fi

cleanup() {
    # Only touch OURS on an unknown host. MOUNT OWNERSHIP = target path:
    # anything mounted UNDER our VM mountpoints is ours, whatever its source
    # device. A crashed round leaves gen-chroot proc/sys/dev binds there
    # (not /dev/nbd*): the old device-column filter kept them and the next
    # round's chroot hit EIO over the stale stack (arch-round incident, now
    # applied to both scripts). Disconnects need a qemu-nbd cmdline proof
    # of OUR disk (vm-disk).
    Mreal=$(readlink -f "$MNT" 2>/dev/null || echo "$MNT")
    Lreal=$(readlink -f "$MNT_LEGACY" 2>/dev/null || echo "$MNT_LEGACY")
    awk -v m="$MNT" -v r="$Mreal" -v l="$MNT_LEGACY" -v lr="$Lreal" \
        '(index($2, m) == 1 || index($2, r) == 1 || index($2, l) == 1 ||
            index($2, lr) == 1) {print $2}' \
        /proc/mounts | while read -r mm; do
        # demote first: never propagate an unmount outward to the host
        mount --make-rprivate "$mm" >/dev/null 2>&1 || true
        umount -R "$mm" >/dev/null 2>&1 || umount -l -R "$mm" >/dev/null 2>&1 || true
    done
    proven=""
    for f in /sys/block/nbd*/pid; do
        [ -e "$f" ] || continue
        i=$(basename "$(dirname "$f")")   # nbdN
        p=$(cat "$f" 2>/dev/null) || continue
        # Dead holder pid => nobody can serve that connection anymore: an
        # orphan from a killed/crashed run (a live nbd server ALWAYS leaves
        # a live /proc pid, so this can never steal a working foreign conn).
        # Real incident: crashed rounds burned nbd0-7 this way and the
        # cmdline-proof could never prove a dead pid was ours.
        [ -d "/proc/$p" ] || { proven="$proven $i"; continue; }
        grep -qa "vm-disk" "/proc/$p/cmdline" 2>/dev/null || continue
        proven="$proven $i"
    done
    if [ -n "$proven" ]; then
        alt=$(echo $proven | tr ' ' '|' | sed 's/nbd//g')
        awk -v re="^/dev/nbd(${alt})p?[0-9]*$" '$1 ~ re {print $1}' /proc/swaps |
            while read -r s; do swapoff "$s" >/dev/null 2>&1 || true; done
        for i in $proven; do
            p=$(cat "/sys/block/$i/pid" 2>/dev/null || true)
            for t in 1 2 3 4 5; do
                qemu-nbd -d "/dev/$i" >/dev/null 2>&1 && break
                sleep 1
            done
            # measured: -d can exit 0 yet leave the server process (and its
            # qcow2 write lock) alive forever. The pid above is
            # ownership-proven (vm-disk cmdline or dead), so killing is safe.
            [ -n "$p" ] && [ -d "/proc/$p" ] && kill "$p" 2>/dev/null || true
        done
    fi
    # remove OUR (now-empty) legacy mountpoint from wherever it pointed
    rmdir "$MNT_LEGACY" 2>/dev/null || true
}

attach_nbd() {
    # NEVER disconnect an nbd we cannot prove is ours; a wedged dead
    # connection burns one index, take the next free one.
    modprobe nbd max_part=8 nbds_max=64 || { echo "ERROR: modprobe nbd failed"; exit 1; }
    # a host that preloaded nbd without max_part gets no nbdXpY partition
    # nodes at all: try to take over the module, else fail loudly.
    if [ "$(cat /sys/module/nbd/parameters/max_part 2>/dev/null || echo 0)" -lt 8 ]; then
        modprobe -r nbd >/dev/null 2>&1 || true
        modprobe nbd max_part=8 nbds_max=64 2>/dev/null || true
        mp=$(cat /sys/module/nbd/parameters/max_part 2>/dev/null || echo 0)
        [ "$mp" -ge 8 ] || { echo "ERROR: nbd loaded with max_part=$mp (someone else's module state): partition nodes will not exist"; exit 1; }
    fi
    [ -e /dev/nbd0 ] || sleep 1   # udev may be slow to create the nodes
    # Pool = EVERY existing /dev/nbdN (the old 0-7 window was self-imposed
    # and is already half burned on this host). Gate = NEVER-configured
    # indices only (no pid file): measured on this kernel, once an index has
    # been configured, qemu-nbd -d does NOT release the config and a fresh
    # -c is a SILENT NO-OP (rc=0, old pid retained, reads EIO) - that index
    # is dead until the module reloads. Live pids (foreign servers) are
    # left alone. The verify-read backstops any other dud index.
    for d in /dev/nbd*; do
        case "${d#/dev/nbd}" in ''|*[!0-9]*) continue ;; esac  # pure nbdN only
        [ -e "/sys/block/${d#/dev/}/pid" ] && continue
        qemu-nbd -c "$d" "$DISK" >/dev/null 2>&1 || continue
        ok=0
        for t in 1 2 3; do
            if dd if="$d" of=/dev/null bs=512 count=34 skip=1 status=none 2>/dev/null; then ok=1; break; fi
            sleep 1
        done
        if [ "$ok" = 1 ]; then NBD=$d; return 0; fi
        qemu-nbd -d "$d" >/dev/null 2>&1 || true
    done
    echo "ERROR: no never-configured readable /dev/nbd node left this module load."
    echo "Configured-once indices are dead on this kernel (nbd configs are never"
    echo "released); reboot or 'modprobe -r nbd' (if nothing holds it) revives them."
    exit 1
}

snapshots() {
    # /tmp/opencode snapshots can vanish (tmp cleanup); "force" refetches even
    # present ones: lock drift means the cached snapshot predates a mirror roll.
    for r in main community; do
        if [ "${1:-}" = force ] || [ ! -s "$D/$r-324.apkindex" ]; then
            echo "refetching $r index snapshot"
            mkdir -p "$D"
            curl -sf "https://dl-cdn.alpinelinux.org/alpine/v3.24/$r/x86_64/APKINDEX.tar.gz" \
                | tar -xzO APKINDEX > "$D/$r-324.apkindex"
            # we run under sudo: leave snapshots writable by the real user
            if [ -n "${SUDO_USER:-}" ]; then
                chown "$SUDO_USER" "$D" "$D/$r-324.apkindex"
            fi
        fi
    done
}

do_install() {
    # this round generates AND execs $REPO/executor/kodos: always rebuild it
    # from current source first. mkapk.sh builds its own staging copy for the
    # guest apk, so nothing else keeps executor/kodos fresh - a stale binary
    # silently re-tests old code (2026-11-20: a round re-hung on a bug that
    # had already been fixed in source).
    (cd "$REPO/executor" && go build -o kodos .)
    # recover cleanly from a previous crashed run (stale mounts/nbd)
    cleanup
    [ -f "$DISK" ] || qemu-img create -f qcow2 "$DISK" 200G
    attach_nbd

    # test-only secrets (vm is a throwaway box; never reuse these patterns)
    if [ ! -f "$VMDIR/secrets.json" ]; then
        rh=$(openssl passwd -6 'kodos-root-test')
        uh=$(openssl passwd -6 'kodos-user-test')
        printf '{"wifi.home.psk": "vm-test-not-a-real-psk", "users.root.hashed_password": "%s", "users.abuss.hashed_password": "%s"}\n' "$rh" "$uh" > "$VMDIR/secrets.json"
        echo "wrote vm/secrets.json (test passwords: kodos-root-test / kodos-user-test)"
    fi

    cd "$REPO/executor/lua"
    gen_actions() {
        # regenerate the stream from the config: partition ops are emitted for
        # nbd0, then swapped to the index we actually attached (a foreign or
        # dead-burned nbd0 may have forced us higher)
        lua generate.lua ../../example/eszkoz/system.lua "$REPO/vm/vm-layer.lua" \
            ../../example/eszkoz/layers/machine.lua \
            ../../example/eszkoz/layers/user.lua > "$VMDIR/actions.json"
        if [ "${NBD#/dev/nbd}" != 0 ]; then
            sed -i "s|nbd0|nbd${NBD#/dev/nbd}|g" "$VMDIR/actions.json"
        fi
    }
    gen_actions
    snapshots
    # build repo artifacts (fixture dummy + kodos apk + APKINDEX)
    (cd "$REPO" && sh build/mkrepo.sh && sh build/mkapk.sh)

    relock() {
        lua lockfile.lua 0 "$D/main-324.apkindex" "$D/community-324.apkindex" "$VMDIR/repo/x86_64/APKINDEX.tar.gz" -- \
            ../../example/eszkoz/system.lua "$REPO/vm/vm-layer.lua" ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua \
            > "$VMDIR/generation-0.json"
    }
    relock

    mkdir -p "$MNT"
    # static apk-tools: repo-local copy (vm/apk-tools-static) or APK_BIN;
    # never rely on a host-path guess for an unknown distro
    APK=${APK_BIN:-$VMDIR/apk-tools-static}
    [ -x "$APK" ] || { echo "ERROR: no static apk-tools at $APK (APK_BIN=/path vm/run.sh)"; exit 1; }
    run_exec() {
        # stderr captured for the drift check below, then replayed: stdout
        # (the == op progress) stays live on the terminal
        rc=0
        "$REPO/executor/kodos" exec -actions "$VMDIR/actions.json" \
            -metadata "$VMDIR/generation-0.json" -root "$MNT" \
            -secrets "$VMDIR/secrets.json" \
            -apk "$APK" 2> "$D/vm-exec.err" || rc=$?
        cat "$D/vm-exec.err" >&2
        return $rc
    }
    if ! run_exec; then
        # lock drift = the cached snapshot predates a mirror roll (real case:
        # libfontenc 1.1.9-r0 -> 1.1.10-r0 between fetch and install). Alpine
        # branches keep only the current build, so the repair is a fresh
        # snapshot + relock + one retry; a second failure stays a failure.
        grep -q 'lock drift' "$D/vm-exec.err" || return 1
        echo "lock drift: refetching index snapshots, relocking, retrying once"
        snapshots force
        relock
        # arch-round retry doctrine: exec leaves the disk mounted (and the
        # index may have gone dead) - tear down, reattach, regenerate the
        # stream for the new index, then replay
        cleanup
        attach_nbd
        gen_actions
        run_exec
    fi
    sync
    cleanup
}

# ====== in-guest runner: the paste rounds drive the booted VM over ssh ======
# vm/run.sh boot forwards host 2222 -> guest 22 (qemu hostfwd). Root login over
# ssh is enabled in vm-layer/guest-config for this throwaway box only; the
# password is the public test cred vm/run.sh writes into vm/secrets.json.
GUEST_HOST=127.0.0.1
GUEST_PORT=2222
GUEST_USER=root
GUEST_PASS=kodos-root-test
# host keys: the guest is recreated every round, so trust-on-first-use and
# keep the host's known_hosts clean (ConnectTimeout: a guest that is not
# booted must fail fast, not hang the paste round).
GUEST_SSH_OPTS="-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10"

guest_ssh() { # $* = one command string, run by the guest's /bin/sh
    if command -v sshpass >/dev/null 2>&1; then
        sshpass -p "$GUEST_PASS" ssh $GUEST_SSH_OPTS -p "$GUEST_PORT" \
            "$GUEST_USER@$GUEST_HOST" "$*"
    else
        # no sshpass here: same command, one manual keystroke more. Type the
        # guest password (kodos-root-test) when ssh asks.
        echo "(host has no sshpass: ssh will prompt for $GUEST_PASS)" >&2
        ssh $GUEST_SSH_OPTS -p "$GUEST_PORT" "$GUEST_USER@$GUEST_HOST" "$*"
    fi
}

do_guest() {
    [ $# -ge 1 ] || { echo "usage: vm/run.sh guest '<cmd>'"; exit 2; }
    guest_ssh "$*"
}

# guest-file LOCAL [REMOTE]: no scp/sftp — the sshd_config our config renders
# carries no Subsystem line, so an sftp-based scp dies on the spot; an ssh
# pipe needs nothing on the guest but a shell. REMOTE defaults to the repo dir
# the guest applies (self-upgrade round: copy the newer kodos.apk in).
do_guest_file() {
    [ $# -ge 1 ] || { echo "usage: vm/run.sh guest-file LOCAL [REMOTE]"; exit 2; }
    [ -r "$1" ] || { echo "no such file: $1"; exit 1; }
    rem=${2:-/kod/repo/x86_64/}
    case $rem in */) rem="$rem$(basename "$1")";; esac
    guest_ssh "cat > '$rem'" < "$1"
    echo "sent $1 -> $GUEST_USER@$GUEST_HOST:$rem"
}

do_boot() {
    [ -f "$DISK" ] || { echo "no $DISK: run 'vm/run.sh install' first"; exit 1; }
    # Firmware handling is distro- AND qemu-version-sensitive: recent qemu
    # refuses -bios with CODE-only OVMF images (needs pflash unit=0/1), and
    # some distros only ship split CODE/VARS, others combined OVMF.fd.
    # Treat the host as unknown: probe the known layouts.
    QARGS=""
    for pair in \
        "/usr/share/edk2-ovmf/x64/OVMF_CODE.4m.fd /usr/share/edk2-ovmf/x64/OVMF_VARS.4m.fd" \
        "/usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_VARS_4M.fd" \
        "/usr/share/edk2/ovmf/OVMF_CODE.4m.fd /usr/share/edk2/ovmf/OVMF_VARS.4m.fd"; do
        CODE=${pair% *}; VARS=${pair#* }
        [ -r "$CODE" ] && [ -r "$VARS" ] || continue
        [ -f "$VMDIR/vm-vars.4m.fd" ] || cp "$VARS" "$VMDIR/vm-vars.4m.fd"
        QARGS="-machine q35 -drive if=pflash,format=raw,readonly=on,file=$CODE -drive if=pflash,format=raw,file=$VMDIR/vm-vars.4m.fd"
        break
    done
    if [ -z "$QARGS" ]; then
        BIOS=""
        for c in /usr/share/edk2-ovmf/x64/OVMF.4m.fd /usr/share/OVMF/OVMF.fd \
                 /usr/share/edk2/ovmf/OVMF.fd; do
            [ -r "$c" ] && { BIOS=$c; break; }
        done
        [ -n "$BIOS" ] || { echo "ERROR: no OVMF firmware found (install edk2-ovmf/ovmf)"; exit 1; }
        QARGS="-bios $BIOS"
    fi
    # netdev=n0 is NOT cosmetic: a NIC with no netdev= property lands on
    # qemu's default hub literally named "net0", while our netdev id is
    # "n0" -> both sides "have no peer" and the guest NIC talks to nothing
    # (zero DHCP offers, no ICMP to 10.0.2.2). Verified: adding the
    # property makes 10.0.2.2 answer pings instantly, same kernel/qemu.
    echo "booting (quit: Ctrl-a x; login: abuss / kodos-user-test, then 'su -')"
    exec qemu-system-x86_64 -m 4096 -smp 2 \
        -drive file="$DISK",if=virtio,format=qcow2 \
        -netdev user,id=n0,hostfwd=tcp:127.0.0.1:2222-:22 \
        -device virtio-net-pci,netdev=n0 \
        $QARGS \
        -nographic
}

case "$PHASE" in
    install) trap cleanup EXIT; do_install ;;
    guest)      shift; do_guest "$@" ;;
    guest-file) shift; do_guest_file "$@" ;;
    debug)   trap cleanup EXIT; cleanup; attach_nbd; mkdir -p "$MNT"
             mount "${NBD}p2" "$MNT"
             G=$MNT/kod/generation
             echo "--- live etc entry types (hardlinks expected):"
             for f in group passwd; do
                 echo "$f: $(stat -Lc '%F nlink=%h ino=%i' "$MNT/etc/$f" 2>&1) store_ino=$(stat -Lc %i "$G/0/etc_store/$f" 2>&1)"
             done
             echo "--- shell below; exit to detach"
             exec su -s /bin/sh "${SUDO_USER:-root}" ;;
    boot)    do_boot ;;
    all)     trap cleanup EXIT; do_install; do_boot ;;
    *) echo "usage: vm/run.sh [install|boot|fresh|guest '<cmd>'|guest-file LOCAL [REMOTE]]"; exit 2 ;;
esac
