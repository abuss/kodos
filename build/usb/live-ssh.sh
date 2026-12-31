#!/bin/sh
# Bring up a throwaway SSH server on the Alpine live USB, for copying a
# machine config before installation. This never touches the target.
set -eu

PAYLOAD=$(cd "$(dirname "$0")" && pwd)
. /etc/os-release
VERSION_ID=${VERSION_ID:-0.0}
ALPVER=v${VERSION_ID%.*}
SSH_HOME=${LIVE_SSH_HOME:-/root}
SSHD_CONFIG=${LIVE_SSHD_CONFIG:-/etc/ssh/sshd_config}
SSHD_BIN=${LIVE_SSHD_BIN:-/usr/sbin/sshd}
SSHD_PID=${LIVE_SSHD_PID:-/run/sshd.pid}
SSH_KEYGEN_BIN=${LIVE_SSH_KEYGEN_BIN:-ssh-keygen}
CHPASSWD_BIN=${LIVE_CHPASSWD_BIN:-chpasswd}

if ! command -v sshd >/dev/null 2>&1; then
    apk add --allow-untrusted \
        --repository "$PAYLOAD/repo" \
        --repository "https://dl-cdn.alpinelinux.org/alpine/$ALPVER/main" \
        --repository "https://dl-cdn.alpinelinux.org/alpine/$ALPVER/community" \
        openssh openssh-server-common-openrc
fi

"$SSH_KEYGEN_BIN" -A
mkdir -p "$SSH_HOME/.ssh"
chmod 700 "$SSH_HOME/.ssh"
: > "$SSH_HOME/.ssh/authorized_keys"

key_file=${LIVE_SSH_AUTHORIZED_KEY_FILE:-}
if [ -n "$key_file" ] && [ -f "$key_file" ]; then
    cat "$key_file" > "$SSH_HOME/.ssh/authorized_keys"
elif [ -n "${LIVE_SSH_AUTHORIZED_KEY:-}" ]; then
    printf '%s\n' "$LIVE_SSH_AUTHORIZED_KEY" > "$SSH_HOME/.ssh/authorized_keys"
else
    printf 'temporary live-USB root password: '
    stty -echo 2>/dev/null || true
    IFS= read -r live_pass || true
    stty echo 2>/dev/null || true
    printf '\n'
    [ -n "$live_pass" ] || { echo 'ERROR: live SSH password is empty' >&2; exit 1; }
    printf 'root:%s\n' "$live_pass" | "$CHPASSWD_BIN"
    unset live_pass
fi

sed -i '/^[#[:space:]]*PermitRootLogin /d; /^[#[:space:]]*PasswordAuthentication /d' "$SSHD_CONFIG"
if [ -s "$SSH_HOME/.ssh/authorized_keys" ]; then
    chmod 600 "$SSH_HOME/.ssh/authorized_keys"
    printf '%s\n' 'PermitRootLogin prohibit-password' 'PasswordAuthentication no' >> "$SSHD_CONFIG"
else
    rm -f "$SSH_HOME/.ssh/authorized_keys"
    printf '%s\n' 'PermitRootLogin yes' 'PasswordAuthentication yes' >> "$SSHD_CONFIG"
fi

if [ -s "$SSHD_PID" ] && kill -0 "$(cat "$SSHD_PID")" 2>/dev/null; then
    echo 'SSH already running; credentials refreshed.'
else
    "$SSHD_BIN" || { echo 'ERROR: sshd failed to start' >&2; exit 1; }
fi
ip -brief address
printf '>>> SSH ready. Copy config to /root with scp.\n'
