#!/bin/sh
# build/usb/mkinstall-arch-usb.sh — Arch install media entry point.
# Thin wrapper: all staging/burning lives in mkinstall-usb.sh (target "arch"),
# so the guarded dd/confirm block exists exactly once. Same env knobs as that
# script: STAGE_ONLY, OUT, ARCH_MIRROR, PACMAN_BIN, ARCH_DESC_DIR.
exec sh "$(cd "$(dirname "$0")" && pwd)/mkinstall-usb.sh" arch "$@"
