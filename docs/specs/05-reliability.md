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
| 5 | New OS version doesn't boot | Bootloader boot counter | Fall back to the previous slot |
| 6 | New OS version boots but is broken | `castmill-health` fails | `mark-bad` → reboot into the previous slot |
| 7 | Corrupt rootfs block | dm-verity (*planned*) | Reboot; on repeat, switch slot |
| 8 | Corrupt or full `data` partition | Mount failure / free-space check | Fsck → recreate cache → (last resort) re-provision state while keeping identity |

> **Not implemented yet:** layer 7 (dm-verity is designed in [ADR-0011](../adr/0011-dm-verity.md) but not built; the system is a read-only ext4 without integrity checking) and the free-space part of layer 8. For a damaged `data` partition, the boot-time setup runs `e2fsck`; when that fails, it recreates the filesystem and keeps only the device identity. Nothing checks free space on `data`. Layers 1 to 6 are built. A rollback after a bad update is not verified on real hardware yet, and whether the Intel PC has a working hardware watchdog is not checked.

## Health check (`castmill-health`)

Runs after every boot into an uncommitted slot, and periodically afterwards (report-only).

A slot is committed when all of the following pass within **N minutes** (default 10):

- [ ] system reached `multi-user.target` with no failed critical units
- [ ] `data` mounted and writable
- [ ] the compositor is running and at least one output is enabled
- [ ] the player reports "frame rendered" on every connected output
- [ ] the agent reached the Castmill backend **or** the network is confirmed down for reasons outside the device (no link / no DHCP). A network outage must not cause a rollback.

> **Known gap:** the agent counts the network as down only when no interface has a link or there is no default route. When the link is up but Castmill is out of reach for the whole check (DNS, the internet connection, a proxy, Castmill itself), a good update is rolled back, and that version is not installed again on that device.

On failure: record the reason in `/data/log`, run `rauc status mark-bad`, reboot. After rollback, the agent reports the reason to the backend. The rollout halt threshold that would count it is *planned* ([03](03-updates.md#rollout-model-planned)).

**Reboot loops of a committed slot.** The health check also counts each slot's boots that end within 5 minutes. The current boot counts too: after 4 in a row, the health check of the 5th boot rejects the slot the same way (`boot-loop` in the report) and the device boots the other one, if that slot is good and holds a system; that version isn't installed again. The thresholds are strict because power cuts look the same as reboots. Once dm-verity is built, this catches, for example, dm-verity rebooting on a corrupted block in a file read after boot ([ADR-0011](../adr/0011-dm-verity.md), decision 6). On the Raspberry Pi it can't help when the slot fails before the health check runs.

## Power loss and storage

- Rootfs read-only. All writes go to `data` (ext4 with journaling, `commit=` tuned).
- Updates write the **inactive** slot only. Losing power during installation leaves the old slot untouched and bootable.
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
