#!/bin/sh
# Regression tests for mkinstall-usb.sh staging.
#
# Field round 2027-01-01: `sudo ./mkinstall-usb.sh /dev/sda` appeared to do
# nothing — a stale cached APK index pinned package versions the mirror had
# rotated out, and `curl -sf` died silently (exit 22, no message) on the
# resulting 404s. These tests pin the fixed contract with fake curl/apk-tool
# on PATH (no network, no real apk-tools-static needed):
#   1. a stale cached index is refreshed, and the fresh closure is staged
#   2. an apk missing from the mirror fails the build with a visible ERROR
#   3. device validation happens BEFORE the expensive staging
#   4. the payload index rewrites noarch pkgs to the repo arch — apk builds
#      the fetch URL from the index A: field, so an A:noarch entry would send
#      it to <repo>/noarch/ (nonexistent) instead of <repo>/x86_64/
set -eu
REPO=$(cd "$(dirname "$0")/../.." && pwd)
SCRIPT="$REPO/build/usb/mkinstall-usb.sh"
T=$(mktemp -d /tmp/kodos-usb-stage-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
export T
PKGS="parted util-linux e2fsprogs btrfs-progs git openssh wpa_supplicant"

sh -n "$SCRIPT"

# ---- fake curl: serves a fresh 1.0 index + apks, 404s (exit 22) else ----
mkdir -p "$T/bin"
cat > "$T/bin/curl" <<'CURL'
#!/bin/sh
out= url=
while [ $# -gt 0 ]; do
    case $1 in
        -o) shift; out=$1 ;;
        -*) ;;
        *) url=$1 ;;
    esac
    shift
done
case $url in
    *APKINDEX.tar.gz)
        [ -n "${FAKE_INDEX_FAIL:-}" ] && exit 22
        if [ -n "$out" ]; then cat "$T/fresh-index.tar.gz" > "$out"
        else cat "$T/fresh-index.tar.gz"; fi
        echo "index $url" >> "$T/curl.log"
        ;;
    *)
        b=${url##*/}
        grep -q "^$b\$" "$T/ok-apks" 2>/dev/null || exit 22
        : > "$out"
        echo "apk $b" >> "$T/curl.log"
        ;;
esac
CURL
cat > "$T/bin/apk-tool" <<'TOOL'
#!/bin/sh
printf '%s\n' "$*" >> "$T/apk-tool-args.log"
out=
while [ $# -gt 0 ]; do
    case $1 in -o) shift; out=$1 ;; esac
    shift
done
[ -n "$out" ] && : > "$out"
exit 0
TOOL
chmod +x "$T/bin/curl" "$T/bin/apk-tool"

# stale (0.9) vs fresh (1.0) index snapshots; mirror only serves 1.0 apks
mkdir -p "$T/idx"
for p in $PKGS; do printf 'P:%s\nV:1.0\n\n' "$p"; done > "$T/idx/APKINDEX"
tar -czf "$T/fresh-index.tar.gz" -C "$T/idx" APKINDEX
for p in $PKGS; do printf 'P:%s\nV:0.9\n\n' "$p"; done > "$T/stale-index"
for p in $PKGS; do echo "$p-1.0.apk"; done > "$T/ok-apks"
: > "$T/curl.log"

# 1. stale cached index must be refreshed, not trusted
mkdir -p "$T/cache1"
cp "$T/stale-index" "$T/cache1/main-324.apkindex"
rm -rf "$T/stage1"
rc=0
PATH="$T/bin:$PATH" APK_CACHE="$T/cache1" APK_TOOL="$T/bin/apk-tool" \
    OUT="$T/stage1" STAGE_ONLY=1 sh "$SCRIPT" > "$T/out1" 2>&1 || rc=$?
[ "$rc" -eq 0 ] || { cat "$T/out1"; echo "FAIL: staging with a stale cached index failed (rc=$rc)"; exit 1; }
grep -q '^index ' "$T/curl.log" || {
    echo "FAIL: stale cached index was trusted instead of refreshed"; exit 1; }
for p in $PKGS; do
    [ -f "$T/stage1/repo/x86_64/$p-1.0.apk" ] || {
        echo "FAIL: $p-1.0.apk from the fresh index was not staged"; exit 1; }
done
grep -q -- '--rewrite-arch x86_64' "$T/apk-tool-args.log" || {
    echo "FAIL: payload index was not built with --rewrite-arch x86_64 (noarch pkgs would fetch from <repo>/noarch/)"; cat "$T/apk-tool-args.log"; exit 1; }

# 2. an apk rotated out of the mirror fails visibly, never silently
rm -rf "$T/cache2" "$T/stage2"
mkdir -p "$T/cache2"
grep -v '^git-1.0.apk$' "$T/ok-apks" > "$T/ok2" && mv "$T/ok2" "$T/ok-apks"
rc=0
PATH="$T/bin:$PATH" APK_CACHE="$T/cache2" APK_TOOL="$T/bin/apk-tool" \
    OUT="$T/stage2" STAGE_ONLY=1 sh "$SCRIPT" > "$T/out2" 2>&1 || rc=$?
for p in $PKGS; do echo "$p-1.0.apk"; done > "$T/ok-apks"
[ "$rc" -ne 0 ] || { echo "FAIL: apk missing from the mirror did not fail the build"; exit 1; }
grep -q 'ERROR' "$T/out2" || {
    echo "FAIL: apk missing from the mirror failed silently (rc=$rc)"; cat "$T/out2"; exit 1; }

# 3. a bad device is rejected before staging touches anything
rm -rf "$T/cache3" "$T/stage3"
mkdir -p "$T/cache3"
rc=0
PATH="$T/bin:$PATH" APK_CACHE="$T/cache3" APK_TOOL="$T/bin/apk-tool" \
    OUT="$T/stage3" sh "$SCRIPT" /nonexistent-device-xyz > "$T/out3" 2>&1 || rc=$?
[ "$rc" -eq 2 ] || { cat "$T/out3"; echo "FAIL: bad device should exit 2 (got $rc)"; exit 1; }
[ ! -e "$T/stage3" ] || {
    echo "FAIL: staging ran before the device was validated"; exit 1; }

echo "test-usb-stage: ok"