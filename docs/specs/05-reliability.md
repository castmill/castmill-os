# 05 — Reliability and self-healing

Status: the design for 1.0. Parts are not built; the notes below say which, and the [implementation status](../implementation-status.md) gives the details · Related: REL-*

**Goal:** a correctly installed device on working hardware never needs a person on site.

## Layers of recovery

Each layer handles what the one above it can't:

| # | Failure | Detection | Recovery |
|---|---|---|---|
| 1 | Player shows a blank or frozen screen, or content fails | Player heartbeat + "frame rendered" signal to the agent | Reload the window → restart the player |
| 2 | Player or compositor process crashes | systemd | `Restart=always` with back-off |
| 3 | Repeated crash loop | systemd `StartLimit*`, `castmill-session-failed` | Restart the whole graphics session → reboot; after 3 such reboots in a row soon after boot on the same slot, stop rebooting and say so on the console (a session that can't start on this hardware at all) |
| 4 | Kernel or system hang | Hardware watchdog (`RuntimeWatchdogSec`) | Hard reset |
| 5 | New OS version doesn't boot | Bootloader boot counter | Fall back to the previous slot; `castmill-health` rewrites a damaged `grubenv` ([ADR-0015](../adr/0015-damaged-grubenv-and-skipped-slots.md)) |
| 6 | New OS version boots but is broken | `castmill-health` fails | `mark-bad` → reboot into the previous slot |
| 7 | Corrupt rootfs block | dm-verity (*planned*) | Reboot; on repeat, switch slot |
| 8 | Corrupt or full `data` partition | Mount failure / free-space check | Fsck → recreate cache → (last resort) re-provision state while keeping identity |

> **Not implemented yet:** layer 7 (dm-verity is designed in [ADR-0011](../adr/0011-dm-verity.md) but not built; the system is a read-only ext4 without integrity checking) and the free-space part of layer 8. For a damaged `data` partition, the boot-time setup runs `e2fsck`; when that fails, it recreates the filesystem and keeps only the device identity: the identity root's disk copy (`castmill/identity/`) and the device ID (`castmill/state/machine-id`). It notes why `data` was made new in `/run/castmill-data-setup/created`. Nothing checks free space on `data`. Layers 1 to 6 are built. A rollback after a bad update is not verified on real hardware yet, and whether the Intel PC has a working hardware watchdog is not checked.

If restoring the salvaged identity fails, data setup fails and keeps its root-only backup in `/run` for a retry during the same boot. This backup is volatile: a reboot or power loss during recreation can still lose it.

## Health check (`castmill-health`)

Runs after every boot into an uncommitted slot, and periodically afterwards (report-only).

The rules are [ADR-0014](../adr/0014-trial-boot-verdicts.md). An update is activated only when Castmill answered in the last 10 minutes, and the running version first records a baseline: network adapters by kind and with a link, graphics cards with connectors, connected screens.

A slot is committed as soon as all of these pass:

- [ ] no failed critical units
- [ ] `data` mounted and writable
- [ ] the agent reports
- [ ] the player reports "frame rendered" on every connected output
- [ ] nothing missing since the baseline: graphics cards, and (while Castmill isn't reached) network adapters
- [ ] as many screens connected as in the baseline (or in scheduled standby)
- [ ] Castmill answered (any HTTP answer, a server error included)

Any of the first five failing for 10 minutes in a row proves the new version at fault: roll back. The last two only make the trial wait: it ends at the start of the first maintenance window at least 12 hours after the activation (24 hours without a window, 30 hours at most), committed if Castmill was reached and only the screens were in doubt, rolled back otherwise. Times count from boot, not from the wall clock. `castmill-trial-guard` (a timer independent of the agent, on the new slot like everything else: [ADR-0014](../adr/0014-trial-boot-verdicts.md)) rolls back a trial whose health check stops reporting for 5 minutes, hasn't started 20 minutes after boot, or runs past 36 hours.

On failure: record the reason in `/data/log`, run `rauc status mark-bad`, reboot. The version is tried again from the next maintenance window and rejected on that device at its third failed trial. After rollback, the agent reports the reason to the backend. The rollout halt threshold that would count it is *planned* ([03](03-updates.md#rollout-model-planned)).

**Reboot loops of a committed slot.** The health check also counts each slot's boots that end within 5 minutes. The current boot counts too: after 4 in a row, the health check of the 5th boot rejects the slot the same way (`boot-loop` in the report) and the device boots the other one, if that slot is good and holds a system; that version isn't installed again. Only this rejection bans a committed version: a committed slot that GRUB skips (its 3 attempts used up by power cuts early in boot, or a kernel that can't be loaded) is reported in `last_error` and installed again while Castmill targets it ([ADR-0015](../adr/0015-damaged-grubenv-and-skipped-slots.md)). The thresholds are strict because power cuts look the same as reboots. Once dm-verity is built, this catches, for example, dm-verity rebooting on a corrupted block in a file read after boot ([ADR-0011](../adr/0011-dm-verity.md), decision 6). On the Raspberry Pi it can't help when the slot fails before the health check runs.

## Power loss and storage

- Rootfs read-only. All writes go to `data` (ext4 with journaling, `commit=` tuned).
- Updates write the **inactive** slot only. Losing power during installation leaves the old slot untouched and bootable. A power cut while RAUC writes `grubenv` (on UEFI) can damage it: GRUB then boots slot A without counting, and the health check rewrites the file from the update state ([ADR-0015](../adr/0015-damaged-grubenv-and-skipped-slots.md)).
- journald: volatile by default, plus a small persistent ring buffer on `data` (for example 16 MB) for post-mortem debugging.
- No swap on flash. **zram** for compressed swap in RAM.
- Player content cache has a size limit and an eviction policy, and monitors free space.
- Storage health monitoring (eMMC/SSD wear indicators where available) is reported to the backend.
- **Recommendation for deployments:** eMMC/NVMe/SSD over SD cards; industrial-grade SD cards when SD is unavoidable.

> **Not implemented yet:** Castmill OS sets no size limit on the player's cache and doesn't watch free space on `data`; storage wear is not collected. A power cut during an installation has not been tried.

## Time

TLS, schedules and maintenance windows all need correct time, and many devices (including the Pi) have no battery-backed clock.

- `systemd-timesyncd` with several NTP servers plus a configurable customer NTP server.
- Fallback: get the time from the HTTPS `Date` header of the Castmill backend when NTP (UDP 123) is blocked. When the clock is so far off that the backend's certificate looks expired or not yet valid, the agent still verifies the chain and host name, as of the middle of the certificate's validity, and accepts only a time inside that validity.
- The last known time is saved on shutdown and periodically, so the clock never starts before the build date.
- Until time is trusted, schedules use cached content and maintenance-window activation is postponed.

## Network

- NetworkManager with priorities: Ethernet > Wi-Fi > (later) LTE.
- Automatic reconnect; Wi-Fi roaming between configured networks.
- Connectivity check against Castmill; captive portals are detected and reported (not handled automatically). *Not implemented yet:* NetworkManager's connectivity check is not configured, so captive portals are not detected.
- The player keeps playing cached content while offline.

## Display

- Hotplug: when a display is disconnected and reconnected, the compositor restores the configured mode and rotation, and the player restores the window on that output.
- When the EDID is missing or wrong (common with HDMI extenders and matrices), a forced mode per output can be set in configuration.
- Display power schedules through CEC or DDC/CI. The device itself never sleeps.

> **Not implemented yet:** setting a mode or rotation per output. The agent can write them into the compositor configuration, but nothing sets them, from Castmill or on the device ([06](06-display-and-media.md)). The display power schedule is built; CEC and DDC/CI are not tried on real displays.

## Thermal

- Report temperature and throttling state (Pi: `vcgencmd get_throttled` equivalent; x86: thermal zones).
- Alert in Castmill when a device throttles for long periods (bad ventilation is a common field problem).

> **Not implemented yet:** temperatures are reported; the throttling state and the alert are not.
