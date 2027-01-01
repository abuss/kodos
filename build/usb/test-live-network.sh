#!/bin/sh
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
TDIR=${TMPDIR:-/tmp/opencode}/live-network-test
rm -rf "$TDIR"
mkdir -p "$TDIR/payload/bin" "$TDIR/payload/config" "$TDIR/fakebin"
cp "$REPO/build/usb/run-install.sh" "$TDIR/payload/run-install.sh"
cat > "$TDIR/payload/bin/kodos" <<'EOF'
#!/bin/sh
printf 'KODOS-ARG:<%s>\n' "$@"
EOF
chmod +x "$TDIR/payload/bin/kodos"
for config in alpine arch debian; do
    case "$config" in
        alpine) backend=apk ;;
        arch) backend=arch ;;
        debian) backend=deb ;;
    esac
    cat > "$TDIR/payload/config/$config-machine.lua" <<EOF
return { repos = { base = { type = "$backend" } } }
EOF
done
printf '{}\n' > "$TDIR/payload/config/secrets.json"

cat > "$TDIR/fakebin/ip" <<'EOF'
#!/bin/sh
if [ "${1:-}" = route ] && [ "${2:-}" = show ] && [ "${3:-}" = default ]; then
    [ -f "$NETWORK_STATE" ] && echo 'default via 192.0.2.1 dev eth0'
elif [ "${1:-}" = -o ] && [ "${2:-}" = link ]; then
    if [ -n "${4:-}" ]; then
        printf '%s: <UP> mtu 1500 qdisc noop state UP mode DEFAULT\n' "${4:-}"
    elif [ "$NET_MODE" = wifi ]; then
        echo '2: wlan0: <UP> mtu 1500 qdisc noop state UP mode DEFAULT group default'
    elif [ "$NET_MODE" = ether-mixed ]; then
        echo '2: dummy0: <NO-CARRIER> mtu 1500 qdisc noop state DOWN mode DEFAULT group default'
        echo '3: eth0: <BROADCAST,UP> mtu 1500 qdisc noop state UP mode DEFAULT group default'
    else
        echo '2: eth0: <BROADCAST,UP> mtu 1500 qdisc noop state UP mode DEFAULT group default'
    fi
fi
exit 0
EOF
cat > "$TDIR/fakebin/iw" <<'EOF'
#!/bin/sh
if [ "$NET_MODE" = wifi ]; then
    if [ "${1:-}" = dev ] && [ "${3:-}" = link ]; then
        [ -f "$ASSOCIATED_STATE" ] && echo 'Connected to test-ap' || echo 'Not-Connected'
    elif [ "${1:-}" = dev ]; then
        echo 'Interface wlan0'
    fi
fi
exit 0
EOF
cat > "$TDIR/fakebin/ifconfig" <<'EOF'
#!/bin/sh
printf 'ifconfig:%s\n' "$*" >> "$NETWORK_LOG"
exit 0
EOF
cat > "$TDIR/fakebin/udhcpc" <<'EOF'
#!/bin/sh
printf 'udhcpc:%s\n' "$*" >> "$NETWORK_LOG"
case "$*" in *dummy0*) exit 1 ;; esac
case "$*" in *wlan0*) [ -f "$ASSOCIATED_STATE" ] || exit 1 ;; esac
: > "$NETWORK_STATE"
exit 0
EOF
cat > "$TDIR/fakebin/wpa_passphrase" <<'EOF'
#!/bin/sh
printf 'network={ssid="%s",psk="' "$1"; cat; printf '"}\n'
EOF
cat > "$TDIR/fakebin/wpa_supplicant" <<'EOF'
#!/bin/sh
printf 'wpa:%s\n' "$*" >> "$NETWORK_LOG"
( sleep 1; : > "$ASSOCIATED_STATE" ) &
exit 0
EOF
cat > "$TDIR/fakebin/modprobe" <<'EOF'
#!/bin/sh
printf 'modprobe:%s\n' "$*" >> "$NETWORK_LOG"
exit 1
EOF
cat > "$TDIR/fakebin/uname" <<'EOF'
#!/bin/sh
if [ "${1:-}" = -r ]; then echo '6.12.0-1-lts'; else echo Alpine; fi
EOF
cat > "$TDIR/fakebin/apk" <<'EOF'
#!/bin/sh
printf 'apk:%s\n' "$*" >> "$NETWORK_LOG"
exit 0
EOF
for tool in blkid parted mkfs.ext4 lsblk; do
    printf '#!/bin/sh\nexit 0\n' > "$TDIR/fakebin/$tool"
done
chmod +x "$TDIR/fakebin"/*

common_env="PATH=$TDIR/fakebin:$PATH NETWORK_LOG=$TDIR/network.log NETWORK_STATE=$TDIR/network.state ASSOCIATED_STATE=$TDIR/associated.state SKIP_SSHD=1 TARGET_ROOT=$TDIR/root VERSION_ID=3.24"

rm -f "$TDIR/network.log" "$TDIR/network.state"
out=$(env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --dry-run --config "$TDIR/payload/config/alpine-machine.lua" 2>&1)
printf '%s\n' "$out" | grep -q 'KODOS-ARG:' || { echo 'FAIL: existing dry-run did not delegate'; exit 1; }
printf '%s\n' "$out" | grep -q 'KODOS-ARG:<--dry-run>' || { echo 'FAIL: --dry-run was not forwarded'; exit 1; }
[ "$(printf '%s\n' "$out" | grep -c 'KODOS-ARG:<--config>')" -eq 1 ] || {
    echo 'FAIL: --config was not forwarded exactly once'; exit 1;
}
printf '%s\n' "$out" | grep -q "KODOS-ARG:<$TDIR/payload/config/alpine-machine.lua>" || {
    echo 'FAIL: selected --config value did not win'; exit 1;
}
[ "$(printf '%s\n' "$out" | grep -c "$TDIR/payload/config/alpine-machine.lua")" -eq 1 ] || {
    echo 'FAIL: selected --config value was duplicated'; exit 1;
}
[ ! -s "$TDIR/network.log" ] || { echo 'FAIL: dry-run mutated networking'; exit 1; }

# Backend behavior is selected from the config, not its filename. Every
# backend still delegates the same install command with the same payload.
cat > "$TDIR/payload/live-ssh.sh" <<'EOF'
#!/bin/sh
printf 'SSH-STARTED\n' >> "$NETWORK_LOG"
EOF
chmod +x "$TDIR/payload/live-ssh.sh"
backend_env="PATH=$TDIR/fakebin:$PATH NETWORK_LOG=$TDIR/network.log NETWORK_STATE=$TDIR/network.state ASSOCIATED_STATE=$TDIR/associated.state TARGET_ROOT=$TDIR/root VERSION_ID=3.24"
for backend in arch apk deb; do
    cfg="$TDIR/payload/config/synthetic-$backend.lua"
    case "$backend" in
        arch) misleading_type=deb ;;
        *) misleading_type=arch ;;
    esac
    cat > "$cfg" <<EOF
-- unrelated type = "arch" must not select the backend
--[[ misleading block comment
repos = { base = { type = "arch" } }
]]
return {
  note = 'type = "arch" and braces = { }',
  repos = {
    base = {
      -- type = "arch"
      type = "$backend",
      mirror = { type = "$misleading_type" },
    },
  },
  storage = { type = "$misleading_type" },
}
EOF
    rm -f "$TDIR/network.log" "$TDIR/network.state"
    out=$(env $backend_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --config "$cfg" 2>&1)
    printf '%s\n' "$out" | grep -q "KODOS-ARG:<$cfg>" || { echo "FAIL: $backend did not delegate selected config"; exit 1; }
    printf '%s\n' "$out" | grep -q "KODOS-ARG:<$TDIR/payload/bin/kodos>" || { echo "FAIL: $backend did not delegate payload binary"; exit 1; }
    grep -q '^SSH-STARTED$' "$TDIR/network.log" || { echo "FAIL: $backend did not start live SSH"; exit 1; }
    if [ "$backend" = arch ]; then
        grep -q '^modprobe:btrfs$' "$TDIR/network.log" || { echo 'FAIL: arch skipped Btrfs preparation'; exit 1; }
    else
        ! grep -q '^modprobe:btrfs$' "$TDIR/network.log" || { echo "FAIL: $backend ran Btrfs preparation"; exit 1; }
    fi
done
rm -f "$TDIR/network.log"

for target in alpine arch deb; do
    out=$(env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --dry-run --target "$target" 2>&1)
    case "$target" in
        alpine) expected=alpine-machine.lua ;;
        arch) expected=arch-machine.lua ;;
        deb) expected=debian-machine.lua ;;
    esac
    printf '%s\n' "$out" | grep -q "KODOS-ARG:<$TDIR/payload/config/$expected>" || {
        echo "FAIL: --target $target did not select config/$expected"; exit 1;
    }
    ! printf '%s\n' "$out" | grep -q 'KODOS-ARG:<--target>' || {
        echo "FAIL: --target $target leaked to kodos install"; exit 1;
    }
    ! grep -q '^modprobe:btrfs$' "$TDIR/network.log" 2>/dev/null || {
        echo "FAIL: --dry-run $target loaded the Btrfs module"; exit 1;
    }
    [ "$target" != arch ] || arch_out=$out
done
! grep -q 'apk:' "$TDIR/network.log" 2>/dev/null || { echo 'FAIL: Arch dry-run invoked apk for kernel module'; exit 1; }
printf '%s\n' "$arch_out" | grep -q 'WARN: no kernel btrfs driver' || { echo 'FAIL: Arch dry-run did not warn about missing btrfs driver'; exit 1; }
rm -f "$TDIR/network.log"
if env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --dry-run \
        --config X --target deb > "$TDIR/config-target.out" 2>&1; then
    echo 'FAIL: --config and --target were accepted together'; exit 1
fi
grep -q 'cannot combine --config with --target' "$TDIR/config-target.out" || {
    echo 'FAIL: --config/--target conflict is unclear'; exit 1;
}
[ ! -e "$TDIR/network.log" ] || [ ! -s "$TDIR/network.log" ] || { echo 'FAIL: selector conflict mutated networking'; exit 1; }
if env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --target fedora > "$TDIR/unknown-target.out" 2>&1; then
    echo 'FAIL: unknown --target was accepted'; exit 1
fi
grep -q 'unknown target' "$TDIR/unknown-target.out" || { echo 'FAIL: unknown-target error is unclear'; exit 1; }
if env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --config "$TDIR/missing.lua" > "$TDIR/missing-config.out" 2>&1; then
    echo 'FAIL: missing --config was accepted'; exit 1
fi
grep -q 'config not found' "$TDIR/missing-config.out" || { echo 'FAIL: missing-config error is unclear'; exit 1; }
[ ! -e "$TDIR/network.log" ] || [ ! -s "$TDIR/network.log" ] || { echo 'FAIL: config error mutated networking'; exit 1; }
if env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --dry-run \
        </dev/null > "$TDIR/no-selector.out" 2>&1; then
    echo 'FAIL: no selector was accepted in a non-terminal process'; exit 1
fi
grep -q 'select a target' "$TDIR/no-selector.out" || {
    echo 'FAIL: missing-selector error is unclear'; exit 1;
}
if env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --dry-run --network-only > "$TDIR/dry-remote.out" 2>&1; then
    echo 'FAIL: --dry-run --network-only was accepted'; exit 1
fi
grep -q 'cannot combine' "$TDIR/dry-remote.out" || { echo 'FAIL: dry-run network-only error is unclear'; exit 1; }

rm -f "$TDIR/network.log" "$TDIR/network.state"
out=$(env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --yes --target alpine 2>&1)
grep -q 'ifconfig:eth0 up' "$TDIR/network.log" || { echo 'FAIL: ethernet was not brought up'; exit 1; }
grep -q 'udhcpc:-n -q -i eth0' "$TDIR/network.log" || { echo 'FAIL: ethernet DHCP not attempted'; exit 1; }
printf '%s\n' "$out" | grep -q 'KODOS-ARG:' || { echo 'FAIL: ethernet run did not continue'; exit 1; }

rm -f "$TDIR/network.log" "$TDIR/network.state"
out=$(env $common_env NET_MODE=ether-mixed sh "$TDIR/payload/run-install.sh" --yes --target alpine 2>&1)
[ "$(head -1 "$TDIR/network.log")" = 'ifconfig:eth0 up' ] || {
    echo 'FAIL: disconnected Ethernet was tried before carrier-active interface'; cat "$TDIR/network.log"; exit 1;
}
printf '%s\n' "$out" | grep -q 'KODOS-ARG:' || { echo 'FAIL: ethernet run did not continue'; exit 1; }

rm -f "$TDIR/network.log" "$TDIR/network.state" "$TDIR/associated.state"
printf 'lab-wifi\nsecret-pass\n' | env $common_env NET_MODE=wifi sh "$TDIR/payload/run-install.sh" --yes --target alpine > "$TDIR/wifi.out" 2>&1
grep -q 'wpa:-B -i wlan0 -c ' "$TDIR/network.log" || { echo 'FAIL: Wi-Fi association not attempted'; cat "$TDIR/network.log"; exit 1; }
grep -q 'udhcpc:-n -q -i wlan0' "$TDIR/network.log" || { echo 'FAIL: Wi-Fi DHCP not attempted'; exit 1; }
[ "$(grep -n 'wpa:-B' "$TDIR/network.log" | cut -d: -f1)" -lt "$(grep -n 'udhcpc:-n -q -i wlan0' "$TDIR/network.log" | cut -d: -f1)" ] || {
    echo 'FAIL: DHCP ran before association'; exit 1;
}
! grep -q 'secret-pass' "$TDIR/wifi.out" || { echo 'FAIL: Wi-Fi PSK leaked to output'; exit 1; }

# --network-only is the remote-config handoff: connect, expose SSH, and do
# not invoke kodos install.
cat > "$TDIR/payload/live-ssh.sh" <<'EOF'
#!/bin/sh
echo SSH-STARTED >> "$NETWORK_LOG"
EOF
chmod +x "$TDIR/payload/live-ssh.sh"
rm -f "$TDIR/network.log"
: > "$TDIR/network.state"
env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --network-only > "$TDIR/remote.out" 2>&1
grep -q 'SSH-STARTED' "$TDIR/network.log" || { echo 'FAIL: --network-only did not start SSH'; exit 1; }
grep -q 'Copy a config with scp' "$TDIR/remote.out" || { echo 'FAIL: --network-only has no handoff message'; exit 1; }
! grep -q 'KODOS-ARG:' "$TDIR/remote.out" || { echo 'FAIL: --network-only invoked installer'; exit 1; }
for target in alpine arch deb; do
    rm -f "$TDIR/payload/config/$(case "$target" in deb) echo debian ;; *) echo "$target" ;; esac)-machine.lua"
    rm -f "$TDIR/network.log"
    : > "$TDIR/network.state"
    env $common_env NET_MODE=ether sh "$TDIR/payload/run-install.sh" --network-only --target "$target" > "$TDIR/remote-$target.out" 2>&1 || {
        echo "FAIL: --network-only --target $target required a staged config"; exit 1;
    }
    grep -q 'SSH-STARTED' "$TDIR/network.log" || { echo "FAIL: --network-only --target $target did not start SSH"; exit 1; }
    ! grep -q 'KODOS-ARG:' "$TDIR/remote-$target.out" || { echo "FAIL: --network-only --target $target invoked installer"; exit 1; }
done

# live SSH auth mode is explicit and repeatable: a key run must replace old
# files, a later password run must re-enable passwords, and a live daemon is
# not started twice.
mkdir -p "$TDIR/ssh-root" "$TDIR/ssh-etc"
printf '# base\n' > "$TDIR/ssh-etc/sshd_config"
cat > "$TDIR/fakebin/ssh-keygen" <<'EOF'
#!/bin/sh
exit 0
EOF
cat > "$TDIR/fakebin/sshd" <<'EOF'
#!/bin/sh
exit 0
EOF
cat > "$TDIR/fakebin/sshd-test" <<'EOF'
#!/bin/sh
sleep 30 &
echo $! > "$LIVE_SSHD_PID"
echo SSHD-START >> "$NETWORK_LOG"
exit 0
EOF
cat > "$TDIR/fakebin/chpasswd-test" <<'EOF'
#!/bin/sh
cat > "$LIVE_CHPASSWD_INPUT"
EOF
chmod +x "$TDIR/fakebin/sshd" "$TDIR/fakebin/ssh-keygen" "$TDIR/fakebin/sshd-test" "$TDIR/fakebin/chpasswd-test"
printf 'ssh-ed25519 AAAATEST\n' > "$TDIR/operator.pub"
PATH="$TDIR/fakebin:$PATH" LIVE_SSH_HOME="$TDIR/ssh-root" LIVE_SSHD_CONFIG="$TDIR/ssh-etc/sshd_config" \
LIVE_SSHD_BIN="$TDIR/fakebin/sshd-test" LIVE_SSHD_PID="$TDIR/sshd.pid" \
LIVE_SSH_KEYGEN_BIN="$TDIR/fakebin/ssh-keygen" LIVE_CHPASSWD_BIN="$TDIR/fakebin/chpasswd-test" LIVE_CHPASSWD_INPUT="$TDIR/chpasswd.input" \
LIVE_SSH_AUTHORIZED_KEY_FILE="$TDIR/operator.pub" NETWORK_LOG="$TDIR/network.log" \
    sh "$REPO/build/usb/live-ssh.sh" > "$TDIR/ssh-key.out"
grep -q 'PasswordAuthentication no' "$TDIR/ssh-etc/sshd_config" || { echo 'FAIL: key auth left passwords enabled'; exit 1; }
printf 'temporary-password\n' | PATH="$TDIR/fakebin:$PATH" LIVE_SSH_HOME="$TDIR/ssh-root" LIVE_SSHD_CONFIG="$TDIR/ssh-etc/sshd_config" \
LIVE_SSHD_BIN="$TDIR/fakebin/sshd-test" LIVE_SSHD_PID="$TDIR/sshd.pid" \
LIVE_SSH_KEYGEN_BIN="$TDIR/fakebin/ssh-keygen" LIVE_CHPASSWD_BIN="$TDIR/fakebin/chpasswd-test" LIVE_CHPASSWD_INPUT="$TDIR/chpasswd.input" \
NETWORK_LOG="$TDIR/network.log" sh "$REPO/build/usb/live-ssh.sh" > "$TDIR/ssh-pass.out"
grep -q 'PasswordAuthentication yes' "$TDIR/ssh-etc/sshd_config" || { echo 'FAIL: password mode did not enable password auth'; exit 1; }
[ ! -e "$TDIR/ssh-root/.ssh/authorized_keys" ] || { echo 'FAIL: password mode retained stale key'; exit 1; }
[ "$(grep -c SSHD-START "$TDIR/network.log")" = 1 ] || { echo 'FAIL: repeated SSH setup started sshd twice'; exit 1; }
kill "$(cat "$TDIR/sshd.pid")" 2>/dev/null || true

echo 'live network launcher: ok'
