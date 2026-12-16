#!/bin/sh
# Checks the device identity (ADR-0016) on a running development image: who
# can see EFI variables, the identity root's disk copy and the OTP rows, and
# who can use the identity service. Runs as root on the device, for example
# on the development VM:
#
#   ssh -p 2222 root@localhost sh -s < scripts/test-identity-image.sh
#
# Not in CI: images are tested in QEMU only before 1.0. Still checked by
# hand: an output plugged in after boot gets keys, and registers with them
# (needs Castmill's device-key support).
# The awk programs below use awk's $ fields.
# shellcheck disable=SC2016
set -u

failed=0
fail() { echo "FAIL: $*"; failed=1; }
ok() { echo "ok: $*"; }
# check WHAT COMMAND...: ok if the command succeeds.
check() { what=$1; shift; if "$@"; then ok "$what"; else fail "$what"; fi; }
# as USER COMMAND...: run a command as USER in a service of its own.
# --collect unloads the transient unit even when the command fails, as the
# access-denial probes are meant to, so they don't count as failed units
# in the final check.
as() { u=$1; shift; systemd-run --quiet --wait --pipe --collect --uid="$u" "$@"; }
# hidden TYPE: what is mounted at the efivars path hides it (not efivarfs).
hidden() { [ "$1" != none ] && [ "$1" != efivarfs ]; }
pid() { systemctl show -p MainPID --value "$1"; }
# efivars_mount PID: the file system type mounted at the efivars path in
# the mount namespace of PID, "none" if nothing is.
efivars_mount() {
    t=$(awk '$5 == "/sys/firmware/efi/efivars" { for (i = 6; i <= NF; i++) if ($i == "-") { print $(i + 1); exit } }' "/proc/$1/mountinfo")
    echo "${t:-none}"
}

[ "$(id -u)" = 0 ] || { echo "run as root"; exit 2; }
player=$(systemctl list-units --no-legend --plain 'castmill-player@*.service' | awk 'NR == 1 { print $1 }')
EFIVARS=/sys/firmware/efi/efivars

if [ -d /sys/firmware/efi ]; then
    check "castmill-efivars-off.service is active" [ "$(systemctl is-active castmill-efivars-off.service)" = active ]
    check "no system-wide efivarfs" [ "$(efivars_mount 1)" = none ]
    for unit in castmill-agent.service castmill-session.service; do
        p=$(pid "$unit")
        if [ "${p:-0}" = 0 ]; then
            fail "$unit isn't running"
        else
            t=$(efivars_mount "$p")
            check "$unit: $EFIVARS hidden ($t)" hidden "$t"
        fi
    done
    if [ -n "$player" ]; then
        t=$(efivars_mount "$(pid "$player")")
        check "$player: $EFIVARS hidden ($t)" hidden "$t"
    else
        fail "no player running"
    fi
    for u in nobody agent player; do
        n=$(as "$u" sh -c "ls -A $EFIVARS 2>/dev/null | wc -l")
        check "$u sees no EFI variables ($n)" [ "$n" = 0 ]
    done
    check "castmill-identity.service has its own efivarfs" [ "$(efivars_mount "$(pid castmill-identity.service)")" = efivarfs ]
fi

# The root's disk copy: root only.
dir=/data/castmill/identity
copy=$dir/root
[ -f "$dir/root-dev" ] && copy=$dir/root-dev
check "$dir is root 0700" [ "$(stat -c '%U %a' "$dir")" = "root 700" ]
check "$copy is root 0600" [ "$(stat -c '%U %a' "$copy" 2>/dev/null)" = "root 600" ]
if as agent cat "$copy" >/dev/null 2>&1; then fail "agent can read $copy"; else ok "agent can't read $copy"; fi
if grep -q 'castmill/identity' /usr/lib/systemd/system/castmill-agent.service; then fail "the agent may write $dir"; fi

# The board fingerprint has the onboard NIC's MAC when there is one: the
# identity service sees the system's network interfaces (no
# PrivateNetwork, whose sysfs has only lo).
idpid=$(pid castmill-identity.service)
if [ "${idpid:-0}" = 0 ]; then
    fail "castmill-identity.service isn't running"
else
    check "castmill-identity.service sees the network interfaces" \
        [ "$(find "/proc/$idpid/root/sys/class/net" -mindepth 1 -maxdepth 1 -printf '%f\n' | LC_ALL=C sort)" = "$(find /sys/class/net -mindepth 1 -maxdepth 1 -printf '%f\n' | LC_ALL=C sort)" ]
fi
# onboard_nic: a wired, non-USB interface with a burnt-in MAC that isn't
# QEMU's default (fingerprint.go, nicMAC).
onboard_nic() {
    for n in /sys/class/net/*; do
        [ "$(cat "$n/type")" = 1 ] || continue
        [ "$(cat "$n/addr_assign_type" 2>/dev/null)" = 0 ] || continue
        [ -e "$n/device" ] || continue
        if readlink -f "$n/device" | grep -q /usb; then continue; fi
        [ -e "$n/wireless" ] || [ -e "$n/phy80211" ] && continue
        case $(cat "$n/address") in 52:54:00:12:34:56 | 00:00:00:00:00:00) continue ;; esac
        echo "${n##*/}"
        return 0
    done
    return 1
}
if nic=$(onboard_nic); then
    check "the fingerprint has $nic's MAC" grep -q '"mac":"[0-9a-f]' "$copy"
else
    ok "no onboard NIC with its own MAC: the fingerprint has none"
fi

# No private key anywhere in /run, /tmp or /dev/shm.
k=$(sed -n 's/.*"k":"\([^"]*\)".*/\1/p' "$copy" 2>/dev/null)
if [ -n "$k" ]; then
    khex=$(echo "$k" | base64 -d | od -An -tx1 | tr -d ' \n')
    # The patterns go through stdin (printf is a shell builtin), never argv,
    # so the root never shows in /proc/<pid>/cmdline while grep runs.
    found=$(printf '%s\n%s\n' "$k" "$khex" | grep -rlF -f - /run /tmp /dev/shm 2>/dev/null)
    check "the root isn't in /run, /tmp or /dev/shm ($found)" [ -z "$found" ]
else
    fail "no root in $copy"
fi

# The identity service answers root and the agent, nobody else.
sock=/run/castmill-identity/socket
check "$sock is root:castmill-id 0660" [ "$(stat -c '%U %G %a' "$sock")" = "root castmill-id 660" ]
identity() { "$@" 2>/dev/null | grep -q '"pc_id"'; }
check "root gets the identity" identity castmill-agent status
check "agent gets the identity" identity as agent /usr/bin/castmill-agent status
if identity as player /usr/bin/castmill-agent status; then fail "player gets the identity"; else ok "player gets no identity"; fi

# Raspberry Pi 5 and CM5: the OTP rows are root only, and can't be written
# yet, through nvmem or through the firmware mailbox.
pi5=0
tr '\0' '\n' < /proc/device-tree/compatible 2>/dev/null | grep -q '^raspberrypi,5' && pi5=1
otp=$(for d in /sys/bus/nvmem/devices/*; do
    [ "$(tr -d '\0' < "$d/of_node/name" 2>/dev/null)" = nvmem_priv ] && echo "$d/nvmem"
done | head -n 1)
if [ "$pi5" = 1 ] && [ -z "$otp" ]; then
    fail "no nvmem_priv device (CONFIG_NVMEM_RASPBERRYPI_OTP)"
fi
if [ -e /dev/vcio ] || [ "$pi5" = 1 ]; then
    check "/dev/vcio is root root 0600" [ "$(stat -c '%U %G %a' /dev/vcio 2>/dev/null)" = "root root 600" ]
    if as player sh -c 'exec 3</dev/vcio' 2>/dev/null; then fail "player can open /dev/vcio"; else ok "player can't open /dev/vcio"; fi
    if as agent sh -c 'exec 3</dev/vcio' 2>/dev/null; then fail "agent can open /dev/vcio"; else ok "agent can't open /dev/vcio"; fi
    for unit in castmill-session.service $player; do
        p=$(pid "$unit")
        [ "${p:-0}" = 0 ] && continue
        # Even root can't open what InaccessiblePaths= put there.
        # /proc/PID/root is the unit's view of the file system.
        if sh -c "exec 3<'/proc/$p/root/dev/vcio'" 2>/dev/null; then
            fail "/dev/vcio usable in $unit's namespace"
        else
            ok "/dev/vcio hidden in $unit"
        fi
    done
fi
if [ -n "$otp" ]; then
    check "$otp is root 0400" [ "$(stat -c '%U %a' "$otp")" = "root 400" ]
    if as agent cat "$otp" >/dev/null 2>&1; then fail "agent can read the OTP rows"; else ok "agent can't read the OTP rows"; fi
    if grep -q nvmem_priv_rw /boot/config.txt; then fail "config.txt makes the OTP rows writable"; fi
fi

# Nothing else asks for EFI variables, and every unit runs.
others=$(grep -l 'efivars' /usr/lib/systemd/system/*.service /usr/lib/systemd/system/*.mount 2>/dev/null |
    grep -v -e castmill-efivars-off -e castmill-agent -e castmill-session -e castmill-player -e castmill-identity |
    xargs -r grep -l 'RequiresMountsFor=.*efivars\|Requires=.*efivars' 2>/dev/null)
check "no unit requires efivarfs ($others)" [ -z "$others" ]
f=$(systemctl --failed --no-legend --plain)
check "no failed units ($f)" [ -z "$f" ]

if [ "$failed" != 0 ]; then exit 1; fi
echo "identity image checks passed"
