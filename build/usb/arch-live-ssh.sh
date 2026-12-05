#!/bin/sh
# build/usb/arch-live-ssh.sh — turn the booted Alpine live stick into an
# ssh-reachable host. Live-host operator convenience only: it never touches
# the Arch target. The installer calls it automatically; call it by hand for
# post-mortem sessions (chroot journals etc.) on an already-running stick:
#   sh /root/kodos/arch-live-ssh.sh
set -eu

PAYLOAD=$(cd "$(dirname "$0")" && pwd)

apk add --allow-untrusted \
    --repository "$PAYLOAD/repo" \
    --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/main \
    --repository https://dl-cdn.alpinelinux.org/alpine/v3.24/community \
    openssh openssh-server-common-openrc

# ssh-keygen -A needs /etc/ssh; diskless live has none until openssh lands.
ssh-keygen -A
grep -q '^PermitRootLogin yes' /etc/ssh/sshd_config ||
    echo 'PermitRootLogin yes' >> /etc/ssh/sshd_config
# Lab convention (the whole fleet uses this password); the stick is a
# throwaway on a trusted LAN.
echo 'root:abuss' | chpasswd

/usr/sbin/sshd || { echo "ERROR: sshd failed to start"; exit 1; }
ip -brief address
echo ">>> ssh root@<ip listed above>   password: abuss"
