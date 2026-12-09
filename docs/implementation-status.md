# Implementation status (v0.3)

What exists for each requirement in [spec 01](specs/01-vision-and-requirements.md), and how far it has been verified.

**Verification levels:** **tested** = covered by automated tests that run in `checks.yml` (`go test`, `npm run check`) · **parsed** = the Yocto metadata parses and its dependency graph resolves (`bitbake -g`), but no image has been built or booted yet · **–** = not started.

> All three targets build in CI, and the development VM boots, pairs with castmill.net and plays content. On real hardware nothing is verified yet: the Intel installer and GPU acceleration, A/B updates on the Raspberry Pi 5 and display power control wait for a test on a device.

## Security

| ID | Status | Where | Verified |
|---|---|---|---|
| SEC-001 | Read-only ext4 rootfs (`read-only-rootfs`). **dm-verity not yet** ([ADR-0011](adr/0011-dm-verity.md)): the agent can open and close a verity device for the update handlers (`castmill-agent verity`, v0.3); the verity images, the boot setup and the Pi follow in v0.4. The spec asks for erofs/squashfs; ext4 is used until verity lands. | `castmill-os-image.bb` | parsed |
| SEC-002 | RAUC verity bundles signed with X.509. Release images trust only the production root CA; release bundles are re-signed with the production key in a protected, approval-gated job ([Release signing](release-signing.md)). Development keys sign everything else; all keys outside the repo. Releases are production-signed since v0.3.0-rc.2. | `castmill-os-bundle.bb`, `rauc-conf.bbappend`, `scripts/gen-dev-keys.sh` | parsed |
| SEC-003 | – (FC release: Secure Boot + signed kernel images; Pi signed boot) | | |
| SEC-004 | nftables: drop all inbound except established/related, ICMP errors, IPv6 ND, DHCPv6. Outbound: only the web, DNS, NTP and DHCP; nothing else to the local network but a configured proxy's port. SSH and the local network only on dev images. | `castmill.nft`, `castmill-dev`, `agent/internal/provision` (proxy) | tested in the VM (x86-64 release image with the new rules) |
| SEC-005 | **Revised by [ADR-0008](adr/0008-reuse-castmill-device-stack.md):** devices use Castmill's device token from pincode pairing (no per-device certificates or mTLS). Device ID: random, kept on `/data`, new after a factory reset. | Castmill device app, `agent/internal/agent` | tested (ID) |
| SEC-006 | – (key on `/data`, 0600, agent user; TPM in the FC release) | | |
| SEC-007 | – (FC release) | | |
| SEC-008 | Agent downloads and installs updates automatically; activation per maintenance window or security policy. | `agent/internal/updater` | tested |
| SEC-009 | SPDX SBOM (`create-spdx`, OE-core default) uploaded by `build.yml`; CVE report per image (`.cve.txt`, `.cve.json`) from OE-core's `sbom-cve-check` on the SBOM, run by `release.yml` against the CVE databases of the release day. A daily re-scan (`cve-watch.yml`) comes later. | `scripts/cve-report.sh`, `release.yml` | published with the releases since v0.3.0-rc.2 |
| SEC-010 | `player` and `agent` users with fixed UIDs; systemd sandboxing on every Castmill service; polkit limits the agent to rebooting and restarting the session/players; D-Bus policy limits the agent to RAUC's installer interface. Electron: `contextIsolation`, `sandbox`, no Node.js in renderers, navigation allowlist, permissions denied by default. | `castmill-base`, unit files, `player/app` | parsed / tested (player policy) |

## Reliability

| ID | Status | Where | Verified |
|---|---|---|---|
| REL-001 | GRUB boot counting (3 attempts) + `castmill-health` mark-bad → fallback; a rolled-back version is not retried. Boot-loop guard: after 4 boots in a row that ended within 5 minutes, the health check of the 5th rejects a committed slot when the other one is good; on the Pi it can't help when the slot fails before the health check runs ([spec 05](specs/05-reliability.md)). | `castmill-grub.cfg.in`, `agent/internal/health`, `agent/internal/updater` | tested (logic) / parsed (boot); boot-loop guard checked in the UEFI VM, not yet on hardware |
| REL-002 | Trial boot detection; commit only when units, `/data`, outputs, frames on every connected output and backend (or external network outage) all pass within 10 min. A network outage never causes a rollback. | `agent/internal/health` | tested |
| REL-003 | `RuntimeWatchdogSec=30s`; watchdog drivers in the kernel config; the VM gets an emulated `i6300esb`. Agent (`WatchdogSec=60`) and session (Weston `systemd-notify`) are watched by systemd. | `system.conf`, `castmill.cfg`, `run-vm.sh` | parsed |
| REL-004 | Frame heartbeat → reload → restart player; `Restart=always`; player crash loop → session restart; session crash loop → reboot. | `agent/internal/agent` (frame watchdog), unit files | partly tested |
| REL-005 | Updates write only the inactive slot; `activate-installed=false` so a power cut can't activate an update early; atomic writes (fsync + rename) for all agent state. | `system.conf` (RAUC), `config.WriteFileAtomic` | tested (logic) |
| REL-006 | Volatile logs + 16 MB persistent journal on `/data`; zram swap; `noatime`, `commit=30`. | `castmill-base` | parsed |
| REL-007 | A `factory-reset` file on the boot partition: `/data` is recreated at boot. Factory reset from Castmill needs Castmill support (the agent's reset flag is ready). | `castmill-data-setup`, `agent/internal/system` | parsed |
| REL-008 | Agent reconnects with back-off; NetworkManager retries forever; clock from the HTTPS `Date` header when NTP is blocked; activation postponed until time is trusted; DRM hotplug starts/stops players. | agent, `castmill-outputs`, udev rule | partly tested |

## Updates

| ID | Status | Where | Verified |
|---|---|---|---|
| UPD-001 | RAUC A/B (ext4 slots): GRUB with boot counting on UEFI targets; on the Raspberry Pi 5 the firmware's tryboot with one boot partition per slot ([ADR-0009](adr/0009-raspberry-pi-tryboot.md)). | `rauc-conf.bbappend`, wks files, `castmill-tryboot` | parsed; Pi backend tested (`scripts/test-tryboot.sh`), not yet on a Pi |
| UPD-002 | Installation streams into the inactive slot in the background; the player keeps running. | updater | tested (logic) |
| UPD-003 | Maintenance windows (per day, crossing midnight, device time zone), "apply now", 24 h security policy. | `agent/internal/maintenance` | tested |
| UPD-004 / 005 | Pending (FC): release channels, staged percentage rollouts and automatic pausing on failures. In place as groundwork (ADR-0010, Castmill #618): releases imported from the release manifest, an organization policy and per-device override for the target version, update status on the device page; `castmill-agent update` on the device for tests. | [Castmill integration](castmill-integration.md#os-updates) | – |
| UPD-006 | HTTP streaming with mTLS and adaptive updates (`block-hash-index`). | bundle recipe, agent | parsed |

## Display and media

| ID | Status | Where | Verified |
|---|---|---|---|
| MED-001 | Weston kiosk-shell on KMS/DRM, Electron as a native Wayland client. | `castmill-session`, `weston_%.bbappend` | parsed |
| MED-002 / 003 / 004 | Intel: Mesa `iris` for GPU rendering (CSS, WebGL, compositing) and the Intel media driver (iHD, from `meta-intel`) for VA-API video decoding; Chromium flags per platform. Each player reports hardware or software rendering and the formats it decodes in hardware (`castmill-agent status`, journal). Benchmark matrix pending. | `mesa.bbappend`, `kas/x86-64.yml`, `castmill-player` recipe, `player/app/gpu.js` | tested (report); not yet on Intel hardware |
| MED-005 | One player process per output, pinned by app ID; per-output mode, rotation and scale from Castmill. | `agent/internal/session`, `castmill-player@.service` | tested (config generation) |
| MED-006 | Castmill's device schedule: the device app blanks the screen; the agent puts the display in standby over HDMI-CEC or DDC/CI and wakes it. Saved on `/data`, applied offline, accepted by the health check while displays are in standby. | `agent/internal/display`, `agent/internal/agent/display.go`, `player/app/bridge.js` | tested (schedule, encoding, VM without CEC/DDC); CEC and DDC/CI not yet on real displays |
| MED-007 | Device info (OS, Electron, Chromium versions) goes to Castmill through the bridge. Hardware details (CPU, memory, GPU, graphics acceleration, hardware-decoded formats, display mode) go to Castmill through `getHardwareInfo` (shown in the device details with a Castmill version that has them) and to `castmill-agent status`. | `player/app/bridge.js` | tested |
| MED-008 | Video walls: one player across a grid of outputs (`display wall`), with bezel gaps; a kiosk-shell patch adds output positions and windows spanning several outputs ([ADR-0012](adr/0012-video-walls.md)). Configured on the device, or from Castmill through the bridge (`setDisplays`, on trial with automatic revert; `identifyDisplays`; [ADR-0013](adr/0013-video-walls-from-castmill.md)); Castmill's dashboard part is not yet there. | `agent/internal/session/wall.go`, `agent/internal/agent/displays.go`, `weston_%.bbappend` (patch), `castmill-outputs` | tested (layout); not yet in the VM with 4 outputs |

## Device management

| ID | Status | Where | Verified |
|---|---|---|---|
| MGT-001 | Through Castmill's device app and dashboard: restart app, reboot device (bridge → agent), refresh, clear cache, telemetry. Screenshots and log upload don't exist in Castmill yet. | `player/app/bridge.js`, agent | tested (bridge) |
| MGT-002 | – (after 1.0) | | |
| MGT-003 | The agent is a separate service; the frame watchdog reloads and restarts a hung player. Remote access while the player is down needs Castmill support. | agent | tested |
| MGT-004 | CPU usage and load, memory, `/data` usage, temperatures, network type, IP and Wi-Fi signal, uptime, in Castmill's `TelemetryData` format. Pi throttling, storage wear and dropped frames aren't in that format yet. | `agent/internal/telemetry` | tested |

## Installation and provisioning

| ID | Status | Where | Verified |
|---|---|---|---|
| PRV-001 | x86 USB installer stick: automatic disk choice with countdown, menu, progress, `castmill.conf` copy, power off. Secure Boot enrollment and boot-order setting not yet. | `castmill-os-installer.bb`, `castmill-installer` | shellcheck; not yet run on a PC |
| PRV-002 | Pi image as `wic.zst` + `bmap` (flashable with bmaptool; Imager JSON later). | `kas/rpi5.yml` | parsed |
| PRV-003 | Castmill's pincode and QR code on screen (Castmill device app). Zero-touch bulk enrollment with an organization token needs Castmill support. | Castmill device app | – |
| PRV-004 | – | | |
| PRV-005 | `castmill.conf`: Wi-Fi, proxy (+ CA), NTP, time zone; moved into `/data` and deleted from the boot partition. From a USB stick (udev, `provision-usb`) and the on-screen Wi-Fi setup of the status page and of the device menu (`getWifiStatus`/`connectWifi` bridge calls), all only while offline ([Wi-Fi on site](setup/wifi.md)). Wi-Fi country (`wifi_country`, else the time zone's country) as a cfg80211 module option and `iw reg set`, with `wireless-regdb`. Proxy CA isn't imported into Chromium yet. | `agent/internal/provision`, `agent/internal/wifi`, `player/app/status.js`, `player/app/bridge.js` | tested; on-screen Wi-Fi checked in the VM up to the join (no Wi-Fi adapter there); menu and Wi-Fi country untested on hardware |

## Development

| ID | Status | Verified |
|---|---|---|
| DEV-001 / 002 | `scripts/run-vm.sh` (2 outputs, watchdog); pairing with castmill.net or a local Castmill backend; `castmill-agent update` for update and rollback tests. | booted on an Apple Silicon Mac (QEMU): pairing, playback, telemetry |
| DEV-003 | `build.yml` builds all targets and uploads images and bundles; `release.yml` publishes them on a version tag. | runs for every release and on demand |
| DEV-004 | `kas/dev.yml` → `castmill-dev` (SSH firewall rule), backend override allowed only there, red "DEVELOPMENT IMAGE" badge on screen. | parsed |

## Licensing

| ID | Status | Where | Verified |
|---|---|---|---|
| LIC-001 | `REUSE.toml` + `LICENSES/`; `reuse lint` passes. Not yet in CI (`checks.yml` job to add). | `REUSE.toml` | tested (locally) |
| LIC-002 | – (`INCOMPATIBLE_LICENSE` not set yet; impact to check before FC) | | |
| LIC-003 | – (release pipeline) | | |

## Known gaps and decisions to make

- **License checksums for Go modules**: licensing is decided ([ADR-0007](adr/0007-licensing.md)); the agent recipe still needs per-module `LIC_FILES_CHKSUM` entries for its Go dependencies.
- **Backend**: devices load Castmill's device app from `https://castmill.net`. `CastmillOSMachine` (native integration) needs the Castmill change to be deployed; without it devices pair and play as plain web players. The backend CA isn't pinned (system roots).
- **Device location**: devices register without one (`getLocation` returns nothing). The plan is to set it in the Castmill dashboard, which already stores `loc_lat` and `loc_long`. GPS for moving screens comes later ([Castmill integration](castmill-integration.md#location)).
- **OS updates from Castmill**: release import, policy, device override and status are in place (Castmill #618). Channels, staged rollouts and the automatic halt on rollbacks are for the FC release.
- **Fallback screen** when the player can't start: the status page is part of the player process; a native fallback (spec 07) is still to do.
- **Electron app ID on Wayland**: verify `app.setDesktopName` → app ID with Weston kiosk-shell on the first boot (ADR-0004).
- **dm-verity** and erofs: v0.4 (the agent's part shipped in v0.3). Secure Boot, TPM, encrypted `/data`: FC release ([roadmap](specs/11-roadmap.md)).
