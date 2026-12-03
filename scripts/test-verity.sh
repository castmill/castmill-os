#!/bin/sh
# Integration test for `castmill-agent verity open|close` (ADR-0011): a slot
# image read through dm-verity gives back its files, and a byte changed
# after the hash tree was built fails the read.
#
#   sudo scripts/test-verity.sh AGENT_BINARY
#
# Needs root, loop devices, mkfs.ext4 and veritysetup (cryptsetup-bin). CI
# runs it in checks.yml.
set -eu

AGENT="$(realpath "${1:?usage: test-verity.sh AGENT_BINARY}")"
work="$(mktemp -d)"
loop=""
cleanup() {
    umount "$work/mnt" 2>/dev/null || true
    "$AGENT" verity close castmill-test 2>/dev/null || true
    [ -n "$loop" ] && losetup -d "$loop" 2>/dev/null || true
    rm -rf "$work"
}
trap cleanup EXIT
fail() {
    echo "FAIL: $*" >&2
    exit 1
}

# A small slot image: ext4 with one file, then the hash tree appended, as
# meta-oe's image_types_verity builds it.
mkdir "$work/root" "$work/mnt"
head -c 65536 /dev/urandom >"$work/root/kernel"
printf 'MARKER-castmill-verity-test\n' >>"$work/root/kernel"
mkfs.ext4 -q -b 4096 -d "$work/root" "$work/slot.img" 4M
blocks=$(($(stat -c %s "$work/slot.img") / 4096))
salt=00112233445566778899aabbccddeeff
hash="$(veritysetup format --no-superblock --salt="$salt" --data-blocks="$blocks" \
    --data-block-size=4096 --hash-block-size=4096 --hash-offset=$((blocks * 4096)) \
    "$work/slot.img" "$work/slot.img" | sed -n 's/^Root hash:[[:space:]]*//p')"
[ -n "$hash" ] || fail "veritysetup gave no root hash"

open() { # root hash -> mounts the verity device on $work/mnt
    loop="$(losetup -f --show -r "$work/slot.img")"
    node="$("$AGENT" verity open castmill-test "$loop" "$1" "$salt" "$blocks")"
    [ -b "$node" ] || fail "verity open printed '$node', not a block device"
    mount -o ro "$node" "$work/mnt"
}
close() {
    umount "$work/mnt"
    "$AGENT" verity close castmill-test
    losetup -d "$loop"
    loop=""
}

open "$hash"
cmp -s "$work/root/kernel" "$work/mnt/kernel" || fail "file read through verity differs"
close
echo "ok   intact slot reads back"

"$AGENT" verity open castmill-test /dev/null "$hash" "$salt" "$blocks" 2>/dev/null &&
    fail "opened a character device"
echo "ok   refuses a non-block device"

# Change one byte of the file's data on the slot, as a writer of the
# partition would after RAUC wrote it.
off="$(grep -abo MARKER-castmill "$work/slot.img" | head -n 1 | cut -d: -f1)"
[ -n "$off" ] || fail "marker not found in the image"
printf 'X' | dd of="$work/slot.img" bs=1 seek="$off" conv=notrunc 2>/dev/null
open "$hash"
if cat "$work/mnt/kernel" >/dev/null 2>&1; then
    fail "a changed block was read without an error"
fi
close
echo "ok   changed block fails the read"

other="$(printf '%064d' 0)"
open "$other" 2>/dev/null || true
if [ -n "$loop" ] && cat "$work/mnt/kernel" >/dev/null 2>&1; then
    fail "read with the wrong root hash"
fi
echo "ok   wrong root hash fails"
