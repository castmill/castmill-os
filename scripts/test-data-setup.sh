#!/bin/sh
# Tests castmill-data-setup with temporary files in place of /boot, /sys
# and /run, a plain file in place of the data partition, and fake blkid,
# mount, umount, mkfs.ext4, e2fsck, sfdisk, partx and resize2fs. The data
# partition's file system is the directory $T/fs ("mounting" copies it in,
# "unmounting" copies it back) and its type the content of $T/type.
# The fake commands written below expand $* and $1 when they run, not here.
# shellcheck disable=SC2016
set -eu

SETUP="$(cd "$(dirname "$0")/.." && pwd)/layers/meta-castmill/recipes-castmill/castmill-base/files/castmill-data-setup"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
export CASTMILL_DATA_SETUP_ROOT="$T/root"
export CASTMILL_DATA_SETUP_DEV="$T/by-partuuid"
R=$CASTMILL_DATA_SETUP_ROOT
mkdir -p "$T/bin"
for c in sfdisk partx resize2fs; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls"\n' "$c" "$T" > "$T/bin/$c"
done
printf '#!/bin/sh\ncat "%s/type" 2>/dev/null\n' "$T" > "$T/bin/blkid"
cat > "$T/bin/mount" <<EOF
#!/bin/sh
echo "mount \$*" >> "$T/calls"
if [ "\${1:-}" != "-o" ] && [ -n "\${FAKE_RESTORE_MOUNT_FAIL:-}" ]; then
    exit 1
fi
for a; do mnt=\$a; done
mkdir -p "\$mnt"
cp -a "$T/fs/." "\$mnt/"
EOF
cat > "$T/bin/umount" <<EOF
#!/bin/sh
echo "umount \$*" >> "$T/calls"
rm -rf "$T/fs"
mkdir "$T/fs"
cp -a "\$1/." "$T/fs/"
rm -rf "\$1"
mkdir "\$1"
EOF
cat > "$T/bin/mkfs.ext4" <<EOF
#!/bin/sh
echo "mkfs.ext4 \$*" >> "$T/calls"
[ -z "\${FAKE_MKFS_FAIL:-}" ] || exit 1
rm -rf "$T/fs"
mkdir "$T/fs"
echo ext4 > "$T/type"
EOF
cat > "$T/bin/e2fsck" <<EOF
#!/bin/sh
echo "e2fsck \$*" >> "$T/calls"
exit \${FAKE_E2FSCK:-0}
EOF
cat > "$T/bin/cp" <<EOF
#!/bin/sh
case "\$*" in
    *"$T/root/run/castmill-data-setup/keep/identity/."*)
        [ -z "\${FAKE_RESTORE_COPY_FAIL:-}" ] || exit 1 ;;
esac
exec /bin/cp "\$@"
EOF
chmod +x "$T/bin/"*
PATH="$T/bin:$PATH"

fail() { echo "FAIL: $*"; [ -f "$T/calls" ] && cat "$T/calls"; exit 1; }

# setup TYPE: a data partition vda4 of a disk that it fills (nothing to
# grow), holding a file system of TYPE (empty: none).
setup() {
    rm -rf "$R" "$T/fs" "$T/calls" "${T:?}/dev" "$T/by-partuuid"
    mkdir -p "$R/boot" "$R/run" "$R/sys/devices/vda/vda4" "$R/sys/class/block" "$T/fs" "$T/dev"
    : > "$T/dev/vda4"
    ln -s "$T/dev/vda4" "$T/by-partuuid"
    echo 4 > "$R/sys/devices/vda/vda4/partition"
    echo 2048 > "$R/sys/devices/vda/vda4/start"
    echo 100000 > "$R/sys/devices/vda/vda4/size"
    echo 102048 > "$R/sys/devices/vda/size"
    ln -s ../../devices/vda/vda4 "$R/sys/class/block/vda4"
    ln -s ../../devices/vda "$R/sys/class/block/vda"
    printf '%s' "${1:-}" > "$T/type"
}
# A data partition in use: identity, state, configuration.
populate() {
    mkdir -p "$T/fs/castmill/identity" "$T/fs/castmill/state" "$T/fs/castmill/config"
    echo '{"v":1}' > "$T/fs/castmill/identity/root"
    chmod 600 "$T/fs/castmill/identity/root"
    echo 0123456789abcdef0123456789abcdef > "$T/fs/castmill/state/machine-id"
    echo '{"state":"idle"}' > "$T/fs/castmill/state/update.json"
    echo x > "$T/fs/castmill/config/provisioning.json"
}
# run [E2FSCK_EXIT]
run() { FAKE_E2FSCK=${1:-0} sh "$SETUP" > "$T/out" 2>&1 || fail "castmill-data-setup failed: $(cat "$T/out")"; }
created() { cat "$R/run/castmill-data-setup/created" 2>/dev/null; }
files() { (cd "$T/fs" && find . -type f | sort | tr '\n' ' '); }

# Damaged beyond repair: the identity and the machine ID are kept, nothing else.
setup ext4; populate
run 8
[ "$(files)" = "./castmill/identity/root ./castmill/state/machine-id " ] || fail "kept: $(files)"
[ -n "$(find "$T/fs/castmill/identity/root" -perm 0600)" ] || fail "the root's disk copy isn't 0600"
[ "$(cat "$T/fs/castmill/state/machine-id")" = 0123456789abcdef0123456789abcdef ] || fail "machine ID changed"
[ "$(created)" = recreated ] || fail "created: $(created)"
[ -f "$R/run/castmill-data-setup/recreated" ] || fail "no recreated note"
[ ! -e "$R/run/castmill-data-setup/keep" ] || fail "the copy is still in /run"
grep -q "device identity restored" "$T/out" || fail "not logged"

# Damaged beyond repair, and mkfs fails: retain the backup and block retry.
setup ext4; populate
if FAKE_E2FSCK=8 FAKE_MKFS_FAIL=1 sh "$SETUP" > "$T/out" 2>&1; then fail "succeeded although mkfs failed"; fi
[ -f "$R/run/castmill-data-setup/keep/identity/root" ] || fail "backup lost after mkfs failed"
if sh "$SETUP" > "$T/out" 2>&1; then fail "resumed after failed mkfs"; fi

# Failed restore blocks startup, retains the backup, and can be retried.
setup ext4; populate
if FAKE_E2FSCK=8 FAKE_RESTORE_MOUNT_FAIL=1 sh "$SETUP" > "$T/out" 2>&1; then fail "succeeded although restore failed"; fi
[ -f "$R/run/castmill-data-setup/keep/identity/root" ] || fail "backup lost after restore failed"
[ -f "$R/run/castmill-data-setup/keep/machine-id" ] || fail "machine ID lost after restore failed"
run
[ "$(files)" = "./castmill/identity/root ./castmill/state/machine-id " ] || fail "retry lost identity: $(files)"
[ ! -e "$R/run/castmill-data-setup/keep" ] || fail "backup remains after successful retry"

# A failed restore copy also blocks startup and preserves the backup.
setup ext4; populate
if FAKE_E2FSCK=8 FAKE_RESTORE_COPY_FAIL=1 sh "$SETUP" > "$T/out" 2>&1; then fail "succeeded although restore copy failed"; fi
[ -f "$R/run/castmill-data-setup/keep/identity/root" ] || fail "backup lost after copy failed"
run
[ "$(files)" = "./castmill/identity/root ./castmill/state/machine-id " ] || fail "copy retry lost identity: $(files)"

# A link at machine-id isn't followed, and a file that isn't an ID isn't kept.
setup ext4; populate
echo fedcba9876543210fedcba9876543210 > "$T/outside"
rm "$T/fs/castmill/state/machine-id"
ln -s "$T/outside" "$T/fs/castmill/state/machine-id"
run 8
[ "$(files)" = "./castmill/identity/root " ] || fail "kept through a link: $(files)"
setup ext4; populate
echo "not an id" > "$T/fs/castmill/state/machine-id"
run 8
[ "$(files)" = "./castmill/identity/root " ] || fail "kept a bad machine ID: $(files)"
# Only the machine ID.
setup ext4; populate
rm -r "$T/fs/castmill/identity"
run 8
[ "$(files)" = "./castmill/state/machine-id " ] || fail "machine ID alone: $(files)"

# A fallback machine ID (no pc_id from the identity service yet) is kept
# under its own name, never turned into the legacy machine-id.
setup ext4; populate
rm "$T/fs/castmill/state/machine-id"
echo 89abcdef0123456789abcdef01234567 > "$T/fs/castmill/state/machine-id.fallback"
run 8
[ "$(files)" = "./castmill/identity/root ./castmill/state/machine-id.fallback " ] || fail "fallback: $(files)"
[ "$(cat "$T/fs/castmill/state/machine-id.fallback")" = 89abcdef0123456789abcdef01234567 ] || fail "fallback ID changed"

# Repaired: nothing made new.
setup ext4; populate
run 1
[ -z "$(created)" ] || fail "created after a repair: $(created)"
grep -q mkfs "$T/calls" && fail "file system made new after a repair"
[ "$(files)" = "./castmill/config/provisioning.json ./castmill/identity/root ./castmill/state/machine-id ./castmill/state/update.json " ] ||
    fail "files lost: $(files)"

# No file system, or the images' empty one: fresh.
setup ""
run
[ "$(created)" = fresh ] || fail "no file system: $(created)"
grep -q mkfs "$T/calls" || fail "no file system made"
setup ext4
run
[ "$(created)" = fresh ] || fail "empty file system: $(created)"
grep -q mkfs "$T/calls" && fail "the empty file system was made again"

# Factory resets.
setup ext4; populate
: > "$R/boot/factory-reset"
run
[ "$(created)" = reset-boot ] || fail "reset from /boot: $(created)"
[ ! -e "$R/boot/factory-reset" ] || fail "the flag is still on /boot"
[ -z "$(files)" ] || fail "kept after a factory reset: $(files)"
setup ext4; populate
: > "$T/fs/castmill/state/factory-reset"
run
[ "$(created)" = reset-agent ] || fail "reset by the agent: $(created)"
setup ext4; populate
: > "$T/fs/castmill/state/factory-reset"
: > "$R/boot/factory-reset"
run
[ "$(created)" = reset-boot ] || fail "both flags: $(created)"

echo "castmill-data-setup: all tests passed"
