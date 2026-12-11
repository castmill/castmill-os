#!/bin/sh
# Tests castmill-session-failed (spec 05, recovery layer 3) with temporary
# files in place of /data, /proc and the console, and a fake systemctl.
set -eu

SCRIPT="$(cd "$(dirname "$0")/.." && pwd)/layers/meta-castmill/recipes-castmill/castmill-session/files/castmill-session-failed"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
export CASTMILL_SESSION_FAILED_ROOT="$T/root"
export CASTMILL_SESSION_FAILED_CONSOLE="$T/console"
mkdir -p "$T/bin" "$T/root/data/castmill/state" "$T/root/proc"
printf '#!/bin/sh\necho "systemctl $*" >> "%s/calls"\n' "$T" > "$T/bin/systemctl"
chmod +x "$T/bin/systemctl"
# mv -T (no target directory) as in BusyBox and GNU; macOS's mv lacks it.
if ! mv -T /dev/null /dev/null 2>&1 | grep -q "illegal option\|invalid option"; then :; else
    cat > "$T/bin/mv" <<'SHIM'
#!/bin/sh
[ "$1" = -T ] && shift
[ "$1" = -f ] && shift
[ -d "$2" ] && { echo "mv: '$2' is a directory" >&2; exit 1; }
exec /bin/mv -f "$1" "$2"
SHIM
    chmod +x "$T/bin/mv"
fi
PATH="$T/bin:$PATH"
STATE="$T/root/data/castmill/state/session-reboots"

fail() { echo "FAIL: $*"; exit 1; }
# run SLOT UPTIME: one failure of the session; prints "reboot" or "stop".
run() {
    rm -f "$T/calls" "$T/console"
    echo "BOOT_IMAGE=x root=PARTUUID=y ro rauc.slot=$1 quiet" > "$T/root/proc/cmdline"
    echo "$2.42 3.00" > "$T/root/proc/uptime"
    sh "$SCRIPT" > /dev/null
    if grep -q "systemctl reboot" "$T/calls" 2>/dev/null; then echo reboot; else echo stop; fi
}

[ "$(run A 60)" = reboot ] || fail "first failure"
[ "$(cat "$STATE")" = "A 1" ] || fail "count: $(cat "$STATE")"
[ "$(run A 60)" = reboot ] || fail "second failure"
[ "$(run A 60)" = reboot ] || fail "third failure"
[ "$(run A 60)" = stop ] || fail "fourth failure rebooted"
grep -q "can't start on this device" "$T/console" || fail "no message on the console"
[ "$(run A 60)" = stop ] || fail "rebooted after stopping"

# The other slot (an update, or a fallback): counted from the start.
[ "$(run B 60)" = reboot ] || fail "other slot"
[ "$(cat "$STATE")" = "B 1" ] || fail "count on the other slot: $(cat "$STATE")"

# A failure long after boot follows a session that ran: counted from the start.
run B 60 > /dev/null; run B 60 > /dev/null
[ "$(run B 4000)" = reboot ] || fail "a late failure didn't start over"
[ "$(cat "$STATE")" = "B 1" ] || fail "count after a late failure: $(cat "$STATE")"

# A damaged count counts as none; a link at its name isn't followed.
echo "garbage here" > "$STATE"
[ "$(run B 60)" = reboot ] || fail "damaged count"
rm -f "$STATE"
echo keep > "$T/target"
ln -s "$T/target" "$STATE"
[ "$(run B 60)" = reboot ] || fail "with a link"
[ "$(cat "$T/target")" = keep ] || fail "wrote through a link"
[ ! -L "$STATE" ] || fail "the link is still there"
# A link to a directory: nothing lands inside it. GNU mv -T replaces the
# link (the count is saved, so a reboot is fine); BusyBox refuses (nothing
# saved, so the device must not reboot).
rm -f "$STATE"; mkdir -p "$T/dir"; ln -s "$T/dir" "$STATE"
got=$(run B 60)
[ -z "$(ls -A "$T/dir")" ] || fail "the count was written into the directory"
if [ -L "$STATE" ]; then
    [ "$got" = stop ] || fail "rebooted without saving the count"
    grep -q "can't record it" "$T/console" || fail "no message when the count can't be saved"
else
    [ "$got" = reboot ] && [ "$(cat "$STATE")" = "B 1" ] || fail "count not saved over the link"
fi
# A directory at the count's name: the count can't be saved, so the device
# stops instead of rebooting with the old count.
rm -rf "$STATE"; mkdir -p "$STATE"
[ "$(run B 60)" = stop ] || fail "rebooted without saving the count"
grep -q "can't record it" "$T/console" || fail "no message when the count can't be saved"
echo "castmill-session-failed: all tests passed"
