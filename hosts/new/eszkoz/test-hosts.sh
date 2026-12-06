#!/bin/sh
# test-hosts.sh — proof for the ported eszkoz configs (this directory).
# The port must hold on BOTH distros: alpine.lua and arch.lua
#   1. schema-validate, and every base-package name hits a REAL distro
#      index (drift.sh cache under /tmp/opencode);
#   2. generate a correct IR: grub vs systemd-boot, install_aur_packages
#      only on Arch, flatpak remote on both;
#   3. survive the full `kodos install --dry-run` (lock closure included).
# Exits nonzero on any failure.
set -u
H=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$H/../../.." && pwd)
E=$R/example/eszkoz        # check-packages.lua lives there (drift pattern)
L=$R/executor/lua
D=${TMPDIR:-/tmp/opencode}
LOG=$D/eszkoz-hosts.log
fails=0
step() { name=$1; shift
    log=$LOG.$(echo "$name" | tr ' /' '__')
    if "$@" >"$log" 2>&1; then echo "ok    $name"
    else echo "FAIL  $name"; tail -20 "$log"; fails=$((fails+1)); fi }

for idx in main-324.pkgs community-324.pkgs arch.pkgs; do
    [ -s "$D/$idx" ] || { echo "FAIL  index cache: run tools/drift.sh first"; fails=$((fails+1)); }
done

step "build kodos" sh -c "cd $R/executor && CGO_ENABLED=0 go build -o $D/eszkoz-kodos ."
K=$D/eszkoz-kodos

step "check-packages alpine" sh -c \
    "cd $L && lua $E/check-packages.lua $D/main-324.pkgs $D/community-324.pkgs $H/alpine.lua | tail -1 | grep -q '0 missing'"
step "check-packages arch" sh -c \
    "cd $L && lua $E/check-packages.lua $D/arch.pkgs $D/arch.pkgs $H/arch.lua | tail -1 | grep -q '0 missing'"

# IR pins via the reference generator (full stream, no display truncation).
step "generate alpine" sh -c "cd $L && lua generate.lua $H/alpine.lua > $D/eszkoz-alpine-ir.json"
step "generate arch"   sh -c "cd $L && lua generate.lua $H/arch.lua   > $D/eszkoz-arch-ir.json"
grep -q '"op": "install_bootloader"' "$D/eszkoz-alpine-ir.json" \
    && grep -q '"type": "grub"' "$D/eszkoz-alpine-ir.json" \
    || { echo "FAIL  alpine IR: no grub bootloader op"; fails=$((fails+1)); }
grep -q '"type": "systemd-boot"' "$D/eszkoz-arch-ir.json" \
    || { echo "FAIL  arch IR: no systemd-boot bootloader op"; fails=$((fails+1)); }
grep -q '"op": "install_aur_packages"' "$D/eszkoz-arch-ir.json" \
    || { echo "FAIL  arch IR: no AUR install op"; fails=$((fails+1)); }
if grep -q 'install_aur' "$D/eszkoz-alpine-ir.json"; then
    echo "FAIL  alpine IR leaked AUR"; fails=$((fails+1)); fi
grep -q '"op": "configure_flatpak_remote"' "$D/eszkoz-alpine-ir.json" \
    && grep -q '"op": "configure_flatpak_remote"' "$D/eszkoz-arch-ir.json" \
    || { echo "FAIL  flatpak remote missing"; fails=$((fails+1)); }
# btrfs layout: both IRs must format btrfs with @ (default) + @home subvols
for ir in "$D/eszkoz-alpine-ir.json" "$D/eszkoz-arch-ir.json"; do
    grep -q '"filesystem": "btrfs"' "$ir" && grep -q '"default_subvol": "@"' "$ir" \
        && grep -q 'subvol=/@home' "$ir" \
        || { echo "FAIL  $ir: btrfs @/@home layout not in plan"; fails=$((fails+1)); }
done

# End-to-end dry runs (resolution + lock, like the media tests).
step "dry-run alpine" sh -c \
    "'$K' install --config '$H/alpine.lua' --dry-run --device /dev/nbd99 --root '$D/eszkoz-alpine-target' --apk '$R/vm/apk-tools-static'"
grep -q 'dry-run done' "$LOG.dry-run_alpine" && grep -q 'packages locked' "$LOG.dry-run_alpine" \
    || { echo "FAIL  alpine dry-run incomplete"; fails=$((fails+1)); }
step "dry-run arch" sh -c \
    "'$K' install --config '$H/arch.lua' --dry-run --device /dev/nbd99 --root '$D/eszkoz-arch-target'"
grep -q 'dry-run done' "$LOG.dry-run_arch" && grep -q 'packages locked' "$LOG.dry-run_arch" \
    || { echo "FAIL  arch dry-run incomplete"; fails=$((fails+1)); }

[ "$fails" -eq 0 ] && echo "PASS hosts/eszkoz" || { echo "FAIL $fails"; exit 1; }
