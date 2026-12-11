#!/bin/sh
# Tests castmill-trial-guard (ADR-0014) with temporary files in place of
# /data, /run and /proc, and fake rauc, systemctl, reboot and sleep that
# record what they were asked to do.
# The fake commands written below expand $* and $2 when they run, not here.
# shellcheck disable=SC2016
set -eu

GUARD="$(cd "$(dirname "$0")/.." && pwd)/layers/meta-castmill/recipes-castmill/castmill-agent/files/castmill-trial-guard"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
export CASTMILL_TRIAL_GUARD_ROOT="$T/root"
mkdir -p "$T/bin"
for c in rauc systemctl reboot sleep; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls"\n' "$c" "$T" > "$T/bin/$c"
    chmod +x "$T/bin/$c"
done
# sleep waits a little, as the real one does, so a fake RAUC gets to run
# while the guard waits for it.
REAL_SLEEP=$(PATH="/bin:/usr/bin" command -v sleep)
printf '#!/bin/sh\necho "sleep $*" >> "%s/calls"\nexec %s 0.05\n' "$T" "$REAL_SLEEP" > "$T/bin/sleep"
# castmill-data-setup.service has finished: "active" (RemainAfterExit).
printf '#!/bin/sh\necho "systemctl $*" >> "%s/calls"\n[ "$1" = show ] && echo "%s"\nexit 0\n' "$T" "active" > "$T/bin/systemctl"
# mv -T (no target directory) as in BusyBox and GNU; macOS's mv lacks it.
if mv -T /dev/null /dev/null 2>&1 | grep -q "illegal option\|invalid option"; then
    cat > "$T/bin/mv" <<'SHIM'
#!/bin/sh
[ "$1" = -T ] && shift
[ "$1" = -f ] && shift
[ -d "$2" ] && { echo "mv: '$2' is a directory" >&2; exit 1; }
exec /bin/mv -f "$1" "$2"
SHIM
    chmod +x "$T/bin/mv"
fi
# flock as util-linux's on the device: options, the lock, the command. With
# FAKE_FLOCK_TIMEOUT set it times out (-E code) instead (macOS has none).
cat > "$T/bin/flock" <<'SHIM'
#!/bin/sh
code=1
while :; do
    case "$1" in
        -E) code=$2; shift 2 ;;
        -w) shift 2 ;;
        -*) shift ;;
        *) break ;;
    esac
done
shift
[ -n "${FAKE_FLOCK_TIMEOUT:-}" ] && exit "$code"
exec "$@"
SHIM
chmod +x "$T/bin/flock"
PATH="$T/bin:$PATH"

fail() { echo "FAIL: $*"; [ -f "$T/calls" ] && cat "$T/calls"; exit 1; }

# setup STATE TARGET BOOTED UPTIME [HEARTBEAT|-] [COMMITTED_SLOT|-]
setup() {
    rm -rf "$CASTMILL_TRIAL_GUARD_ROOT" "$T/calls"
    R=$CASTMILL_TRIAL_GUARD_ROOT
    mkdir -p "$R/data/castmill/state" "$R/data/log/castmill" "$R/run/castmill-health" "$R/proc"
    echo "/dev/sda4 /data ext4 rw,noatime 0 0" > "$R/proc/mounts"
    # As the agent writes it (encoding/json, indented).
    printf '{\n  "state": "%s",\n  "version": "1.2.3",\n  "target_slot": "%s",\n  "attempt": 4\n}\n' "$1" "$2" \
        > "$R/data/castmill/state/update.json"
    echo "BOOT_IMAGE=x root=PARTUUID=y ro rauc.slot=$3 quiet" > "$R/proc/cmdline"
    echo "$4.17 12.00" > "$R/proc/uptime"
    [ "${5:--}" = - ] || echo "$5" > "$R/run/castmill-health/alive"
    if [ "${6:--}" != - ]; then
        printf '{\n  "slot": "%s",\n  "version": "%s",\n  "result": "pass",\n  "committed": true%s\n}\n' "$6" "${7:-1.2.3}" \
            "${8:+,
  \"attempt\": $8}" > "$R/data/log/castmill/health.json"
    fi
}
acted() { [ -f "$T/calls" ] && grep -q "rauc status mark-bad booted" "$T/calls" && grep -q "systemctl reboot" "$T/calls"; }
# Nothing done: no call but sleep (the guard waits for its reads of /data).
quiet() { ! grep -qv '^sleep ' "$T/calls" 2>/dev/null; }

setup idle B B 5000;                 sh "$GUARD" >/dev/null; quiet || fail "acted without a trial"
setup activating B A 5000;           sh "$GUARD" >/dev/null; quiet || fail "acted on the previous slot"
setup activating B B 600;            sh "$GUARD" >/dev/null; quiet || fail "acted 10 minutes after boot"
setup activating B B 1300;           sh "$GUARD" >/dev/null; acted || fail "no health check 20 minutes after boot"
grep -q "not running 20 minutes" "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" || fail "no note"
[ "$(head -n 1 "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard")" = "attempt 4" ] || fail "the note doesn't name the attempt"
[ -n "$(find "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" -perm -044)" ] || fail "the agent can't read the note"
# The forced fallback doesn't sync (a stalled file system never returns).
grep -q "^reboot -n -f$" "$T/calls" || fail "the forced reboot isn't -n -f"
setup activating B B 5000 4900;      sh "$GUARD" >/dev/null; quiet || fail "acted on a fresh heartbeat"
setup activating B B 5000 4600;      sh "$GUARD" >/dev/null; acted || fail "a silent health check was kept"
setup activating B B 5000 garbage;   sh "$GUARD" >/dev/null; acted || fail "a damaged heartbeat was trusted"
setup activating B B 5000 4600 B;    sh "$GUARD" >/dev/null; quiet || fail "acted on a committed slot"
setup activating B B 5000 4600 A;    sh "$GUARD" >/dev/null; acted || fail "another slot's commit counted"
setup activating B B 5000 4600 B 1.0.0; sh "$GUARD" >/dev/null; acted || fail "an older version's commit counted"
setup activating B B 5000 4600 B v1.2.3; sh "$GUARD" >/dev/null; quiet || fail "a leading v made the versions differ"
setup activating B B 5000 4600 B 1.2.3 4; sh "$GUARD" >/dev/null; quiet || fail "this attempt's commit didn't count"
setup activating B B 5000 4600 B 1.2.3 3; sh "$GUARD" >/dev/null; acted || fail "an older attempt's commit counted"
setup activating B B 130000 129990;  sh "$GUARD" >/dev/null; acted || fail "36 hours undecided was kept"
# Activated, but power was cut before "activating" was saved.
setup installed B B 1300;            sh "$GUARD" >/dev/null; acted || fail "an installed update on its trial was ignored"
setup installed B A 1300;            sh "$GUARD" >/dev/null; quiet || fail "acted on an update not activated yet"
# A link at the note's name isn't followed.
setup activating B B 1300
echo keep > "$T/target"
ln -s "$T/target" "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard"
sh "$GUARD" >/dev/null; acted || fail "no rollback with a link at the note"
[ "$(cat "$T/target")" = keep ] || fail "the guard wrote through a link"
[ ! -L "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" ] || fail "the link is still there"
# No note when marking the slot bad fails.
setup activating B B 1300
printf '#!/bin/sh\necho "rauc $*" >> "%s/calls"\nexit 1\n' "$T" > "$T/bin/rauc"
sh "$GUARD" >/dev/null
[ ! -e "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" ] || fail "a note without a rollback"
grep -q "systemctl reboot" "$T/calls" || fail "no reboot after a failed mark-bad"
# /data not mounted: rebooted after 20 minutes, whatever the state.
setup activating B B 600;  : > "$CASTMILL_TRIAL_GUARD_ROOT/proc/mounts"
sh "$GUARD" >/dev/null; quiet || fail "rebooted 10 minutes after boot without /data"
setup idle B B 1300;       : > "$CASTMILL_TRIAL_GUARD_ROOT/proc/mounts"
sh "$GUARD" >/dev/null; grep -q "systemctl reboot" "$T/calls" || fail "no reboot without /data"
grep -q "rauc" "$T/calls" && fail "used RAUC without /data"
# ...but not while /data is being checked.
setup idle B B 1300;       : > "$CASTMILL_TRIAL_GUARD_ROOT/proc/mounts"
printf '#!/bin/sh\necho "systemctl $*" >> "%s/calls"\n[ "$1" = show ] && echo "%s"\nexit 0\n' "$T" "activating" > "$T/bin/systemctl"
sh "$GUARD" >/dev/null; grep -q "systemctl reboot" "$T/calls" && fail "rebooted during the check of /data"
printf '#!/bin/sh\necho "systemctl $*" >> "%s/calls"\n[ "$1" = show ] && echo "%s"\nexit 0\n' "$T" "active" > "$T/bin/systemctl"
# A health check that holds its lock: reboot only, no mark-bad.
setup activating B B 5000 4600
FAKE_FLOCK_TIMEOUT=1 sh "$GUARD" >/dev/null
grep -q "systemctl reboot" "$T/calls" || fail "no reboot when the lock couldn't be taken"
grep -q "rauc" "$T/calls" && fail "marked the slot bad without the lock"
setup activating B B 5000 4900
FAKE_FLOCK_TIMEOUT=1 sh "$GUARD" >/dev/null; quiet || fail "rebooted without the lock on a fresh heartbeat"
# ...unless RAUC already marked the slot good and the check hangs saving
# its report: nothing can commit any more, so the slot is rejected.
setup activating B B 5000 4600
printf '#!/bin/sh\necho "rauc $*" >> "%s/calls"\n' "$T" > "$T/bin/rauc"
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/marked-good"
FAKE_FLOCK_TIMEOUT=1 sh "$GUARD" >/dev/null; acted || fail "kept a slot marked good whose commit hung"
grep -q "hung committing" "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" || fail "no note after a hung commit"
# A RAUC that never answers doesn't hold up the reboot.
setup activating B B 1300
# The guard's own sleep returns at once; RAUC's is real.
printf '#!/bin/sh\n:\n' > "$T/bin/sleep"
printf '#!/bin/sh\necho "rauc $*" >> "%s/calls"\nexec %s 30\n' "$T" "$REAL_SLEEP" > "$T/bin/rauc"
start=$(date +%s)
sh "$GUARD" >/dev/null
[ $(( $(date +%s) - start )) -lt 20 ] || fail "waited for a RAUC that doesn't answer"
grep -q "systemctl reboot" "$T/calls" || fail "no reboot after RAUC hung"
[ ! -e "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/trial-guard" ] || fail "a note without a rollback"
# ...also one that ignores SIGTERM.
setup activating B B 1300
printf '#!/bin/sh\necho "rauc $*" >> "%s/calls"\ntrap "" TERM\nexec %s 30\n' "$T" "$REAL_SLEEP" > "$T/bin/rauc"
start=$(date +%s)
sh "$GUARD" >/dev/null
[ $(( $(date +%s) - start )) -lt 20 ] || fail "waited for a RAUC that ignores SIGTERM"
grep -q "systemctl reboot" "$T/calls" || fail "no reboot after RAUC ignored SIGTERM"
# A /data that hangs writing the note doesn't hold up the reboot.
setup activating B B 1300
printf '#!/bin/sh\necho "rauc $*" >> "%s/calls"\n' "$T" > "$T/bin/rauc"
printf '#!/bin/sh\necho "sync $*" >> "%s/calls"\nexec %s 30\n' "$T" "$REAL_SLEEP" > "$T/bin/sync"
chmod +x "$T/bin/sync" # not executable, the host's sync would run instead
# A sleep that takes time again (the cases above made it instant), so the
# note gets as far as its sync before its time is up.
printf '#!/bin/sh\necho "sleep $*" >> "%s/calls"\nexec %s 0.05\n' "$T" "$REAL_SLEEP" > "$T/bin/sleep"
start=$(date +%s)
sh "$GUARD" >/dev/null
[ $(( $(date +%s) - start )) -lt 20 ] || fail "waited for a note that hangs"
acted || fail "no rollback after the note hung"
grep -q "^sync" "$T/calls" || fail "the hanging sync wasn't used"
rm -f "$T/bin/sync"
# A /data that stalls while the guard reads the update state: a trial
# (its health check left a heartbeat this boot) is rebooted, without RAUC;
# otherwise nothing happens.
REAL_CAT=$(PATH="/bin:/usr/bin" command -v cat)
printf '#!/bin/sh\ncase "$1" in *update.json) exec %s 30 ;; esac\nexec %s "$@"\n' "$REAL_SLEEP" "$REAL_CAT" > "$T/bin/cat"
chmod +x "$T/bin/cat"
setup activating B B 5000 4600
start=$(date +%s)
sh "$GUARD" >/dev/null
[ $(( $(date +%s) - start )) -lt 20 ] || fail "waited for a /data that stalls"
grep -q "systemctl reboot" "$T/calls" || fail "no reboot when /data stalls during a trial"
grep -q "rauc" "$T/calls" && fail "used RAUC while /data stalls"
# ...and past 36 hours a fresh heartbeat doesn't hold the trial open: the
# slot is rejected.
setup activating B B 130000 129990
sh "$GUARD" >/dev/null; acted || fail "a fresh heartbeat stretched the trial past 36 hours while /data stalls"
setup activating B B 130000 129990
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/committed"
sh "$GUARD" >/dev/null; grep -q "rauc" "$T/calls" 2>/dev/null && fail "rejected a committed slot at 36 hours"
# ...but not while the health check's heartbeat is fresh: a slow read isn't
# a stall the check is stuck in.
setup activating B B 5000 4950
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/marked-good"
sh "$GUARD" >/dev/null; quiet || fail "acted on a slow /data with a fresh heartbeat"
setup idle B B 5000
sh "$GUARD" >/dev/null; quiet || fail "rebooted on a stalled /data outside a trial"
# ...until /data hasn't answered for 20 minutes: then it reboots anyway
# (the health check may be stuck before its first heartbeat).
[ "$(cat "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/data-stalled")" = 5000 ] || fail "the stall's start wasn't recorded"
echo "6300.00 1.00" > "$CASTMILL_TRIAL_GUARD_ROOT/proc/uptime"
sh "$GUARD" >/dev/null; grep -q "systemctl reboot" "$T/calls" || fail "no reboot after /data stalled for 20 minutes"
grep -q "rauc" "$T/calls" && fail "used RAUC while /data stalls outside a trial"
# Read errors count as a stall too (a heartbeat: rebooted).
printf '#!/bin/sh\ncase "$1" in *update.json) echo "cat: I/O error" >&2; exit 1 ;; esac\nexec %s "$@"\n' "$REAL_CAT" > "$T/bin/cat"
setup activating B B 5000 4600
sh "$GUARD" >/dev/null 2>&1; grep -q "systemctl reboot" "$T/calls" || fail "no reboot when /data gives read errors during a trial"
setup idle B B 5000
sh "$GUARD" >/dev/null 2>&1
[ -f "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/data-stalled" ] || fail "read errors didn't count as a stall"
printf '#!/bin/sh\ncase "$1" in *update.json) exec %s 30 ;; esac\nexec %s "$@"\n' "$REAL_SLEEP" "$REAL_CAT" > "$T/bin/cat"
# ...and a commit that hung after mark-good is rejected, not just rebooted.
setup activating B B 5000 4600
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/marked-good"
sh "$GUARD" >/dev/null; acted || fail "a hung commit on a stalled /data was only rebooted"
[ -e "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/rejected" ] || fail "no rejected marker for the agent"
rm -f "$T/bin/cat"
# A read that works again forgets the stall.
setup idle B B 5000
echo 4000 > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/data-stalled"
sh "$GUARD" >/dev/null; quiet || fail "acted once /data answered again"
[ ! -e "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/data-stalled" ] || fail "the stall wasn't forgotten"
[ -z "$(find "$CASTMILL_TRIAL_GUARD_ROOT/run" -name 'castmill-trial-guard.*')" ] || fail "left its copies in /run"
# A commit that finished after the guard read the report (the guard
# without the lock): the committed note ends the trial, nothing is done.
setup activating B B 5000 4600
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/committed"
FAKE_FLOCK_TIMEOUT=1 sh "$GUARD" >/dev/null; quiet || fail "acted on a trial committed in this boot"
setup activating B B 1300
: > "$CASTMILL_TRIAL_GUARD_ROOT/run/castmill-health/committed"
sh "$GUARD" >/dev/null; quiet || fail "rebooted a committed boot without a heartbeat"
# update.json that can't be looked up (looks missing) while a trial's
# heartbeat is stale: unreadable, so the trial is rebooted, not ignored.
setup activating B B 5000 4600
rm "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/update.json"
sh "$GUARD" >/dev/null; grep -q "systemctl reboot" "$T/calls" || fail "a failed lookup of update.json hid a trial"
# Missing for real, no trial notes: nothing to do.
setup idle B B 5000
rm "$CASTMILL_TRIAL_GUARD_ROOT/data/castmill/state/update.json"
sh "$GUARD" >/dev/null; quiet || fail "acted without update.json and without a trial"
echo "castmill-trial-guard: all tests passed"
