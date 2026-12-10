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
echo "castmill-session-failed: all tests passed"
