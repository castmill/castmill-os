# Implementation status

What exists on `main` for each requirement in [spec 01](specs/01-vision-and-requirements.md), and how far it has been verified. Releases are pre-releases until 1.0; the newest is on the [releases page](https://github.com/castmill/castmill-os/releases). What is planned before 1.0 is in the [roadmap](specs/11-roadmap.md).

**Verification levels**, from weakest to strongest. A row names each level that applies and what it covers.

- **–** = not started.
- **built** = part of the images that CI builds for every release; not checked on its own.
- **tested** = covered by automated tests that run in `checks.yml` (`go test`, `npm run check`, the script tests). "tested (logic)" means the decisions are tested with the bootloader, RAUC and the hardware replaced by fakes.
- **VM** = checked by hand in a virtual machine (QEMU). Not automated.
- **Intel PC** = checked by hand on real hardware: an Intel i3-1315U mini PC with four HDMI outputs, installed from a release with the USB installer.
- **not on hardware** = not verified on a real device, whatever the levels above say.

> **Verified on the Intel PC:** the USB installer and boot from the internal disk; Wi-Fi from the on-screen status page and from `castmill.conf` on a USB stick; pairing with Castmill and playing content; several outputs registered as separate players; the Screens tab of the Castmill dashboard showing the PC's outputs, and video walls created from it (first use only: trial and revert, unplugging a screen and refresh pinning are not checked).
>
> **Not verified on real hardware:** an OS update from the dashboard end to end; rollback after a bad update; the outbound firewall as a built image; Intel VA-API and the GPU report; display power over HDMI-CEC and DDC/CI; IPv6; an HTTP proxy; anything on a Raspberry Pi 5.
>
> **Installed from v0.3.0-rc.2 to v0.4.0?** Those release images carry the development keyring by mistake. Such a device rejects every release bundle and has to be installed again from 0.5.0 or later to receive updates.

## Security

| ID | Status | Where | Verified |
|---|---|---|---|
| SEC-001 | Read-only ext4 root filesystem (`read-only-rootfs`). **No integrity checking:** GRUB boots the system slot as plain ext4 (`root=PARTUUID=…`), so a change made to the disk offline is not detected. dm-verity is designed ([ADR-0011](adr/0011-dm-verity.md), accepted). On `main` from that design: the agent's helper to open and close a verity device (`castmill-agent verity`), the boot-loop guard (REL-001) and the kernel option. Not built: the verity images, the boot setup (GRUB, Raspberry Pi tryboot) and mounting the system through dm-verity. Planned before 1.0 ([roadmap](specs/11-roadmap.md)); devices installed before it lands need one reinstall, because on x86-64 `grub.cfg` is written at install and never updated. The spec asks for erofs/squashfs; ext4 is used. | `castmill-os-image.bb`, `castmill-grub.cfg.in`, `agent/internal/verity` | built; boots on the Intel PC; verity helper tested (`scripts/test-verity.sh`) |
| SEC-002 | RAUC bundles in the "verity" format, signed with X.509. The format protects a bundle while it downloads and installs, not the system once it is on disk (SEC-001). Release images trust only the production root CA, and `release.yml` checks each image's keyring before signing; release bundles are re-signed with the production key in a protected, approval-gated job ([Release signing](release-signing.md)). The images of v0.3.0-rc.2 to v0.4.0 carry the development keyring by mistake: reinstall those devices from 0.5.0 or later. Development keys sign everything else; all keys outside the repo. No certificate revocation list is checked. | `castmill-os-bundle.bb`, `rauc-conf.bbappend`, `scripts/gen-dev-keys.sh`, `release.yml` | keyring check in `release.yml` for every release since 0.5.0; installing a production-signed bundle: not on hardware |
| SEC-003 | – Secure Boot has to be off to install. Signed kernels and Raspberry Pi signed boot: not started, to decide before 1.0 ([roadmap](specs/11-roadmap.md)). | | |
| SEC-004 | nftables: drop all inbound except established/related, ICMP errors, IPv6 ND, DHCPv6. Outbound: only the web (TCP 80 and 443, UDP 443), DNS, NTP, DHCP and ping; nothing else to the local network (no ping either) but a configured proxy's port ([Network](operate/network.md)). SSH and the local network only on dev images. The outbound rules are in releases since 0.6.0; earlier releases filter inbound only. Limits: DNS and NTP are allowed to any address, the local network included; the proxy's port is open to any address; the rules can't filter by host name. If the rules fail to load, the device runs without a firewall and a trial boot still commits (the firewall is not one of the health check's critical units). | `castmill.nft`, `castmill-dev`, `agent/internal/provision` (proxy), `agent/internal/firewall` | tested (attached networks, proxy rule); VM (the final rules loaded by hand into the 0.5.0 x86-64 release image: DHCP, DNS, the player reaching Castmill, local network and multicast refused; the boot units that fill the sets and open the proxy port not yet as a built image); not on hardware, not with IPv6, not with a proxy |
| SEC-005 | **Revised by [ADR-0008](adr/0008-reuse-castmill-device-stack.md):** devices use Castmill's device token from pincode pairing (no per-device certificates or mTLS). Device ID: random, kept on `/data`, new after a factory reset. The backend's CA is not pinned (system roots). | Castmill device app, `agent/internal/agent` | tested (ID); Intel PC (pairing) |
| SEC-006 | – Each player keeps its Castmill credentials as a file on `/data` (mode 0600, `player` user), not encrypted. A key in the TPM: not started, to decide before 1.0 ([roadmap](specs/11-roadmap.md)). | `player/app/bridge.js` | |
| SEC-007 | – `/data` is plain ext4: the Castmill credentials, the Wi-Fi password and the applied `castmill.conf` are readable by anyone who takes the disk out. Encryption: not started, to decide before 1.0 ([roadmap](specs/11-roadmap.md)). | `castmill-data-setup` | |
| SEC-008 | The agent downloads and installs the version Castmill sets as the device's target, in the background, and activates it in the maintenance window or at once ("update now"). The 24-hour security policy is in the agent, but nothing can turn it on and the release manifest marks no release as a security release, so a security release waits for the window like any other. | `agent/internal/updater`, `agent/internal/maintenance`, `scripts/release-manifest.py` | tested (logic); not on hardware |
| SEC-009 | SPDX SBOM (`create-spdx`, OE-core default) uploaded by `build.yml`; CVE report per image (`.cve.txt`, `.cve.json`) from OE-core's `sbom-cve-check` on the SBOM, run by `release.yml` against the CVE databases of the release day. Open CVEs are reported and don't block a release. Not there: a re-scan after the release day, and Electron/Chromium in the report (the recipe names no CVE product, so its CVEs don't match). | `scripts/cve-report.sh`, `release.yml` | runs in `release.yml` for every release |
| SEC-010 | `player` and `agent` users with fixed UIDs. systemd sandboxing: the full set on the agent; a partial set on the players (no system call filter), on the health check and on provisioning from a USB stick; none on the display session (Weston, as `player`) and on the other root helpers (provisioning at boot, firewall, outputs, `data` setup). polkit limits the agent to rebooting and restarting the session/players; D-Bus policy limits the agent to RAUC's installer interface. Electron: `contextIsolation`, `sandbox`, no Node.js in renderers, navigation allowlist, permissions denied by default. | `castmill-base`, unit files, `player/app` | built / tested (player policy) |

## Reliability

| ID | Status | Where | Verified |
|---|---|---|---|
| REL-001 | GRUB boot counting (3 attempts) + `castmill-health` mark-bad → fallback; a rolled-back version is not installed again on that device. Boot-loop guard: after 4 boots in a row that ended within 5 minutes, the health check of the 5th rejects a committed slot when the other one is good; on the Pi it can't help when the slot fails before the health check runs ([spec 05](specs/05-reliability.md)). A slot whose kernel GRUB can't load boots the other slot in the same run (the failed attempt counts; GRUB never marks a slot bad itself), and with no slot left to try GRUB restarts, alternating the slots ([ADR-0011](adr/0011-dm-verity.md), decision 4). Only on devices installed from a release with this `grub.cfg`: earlier installations stop at the GRUB prompt in that case. | `castmill-grub.cfg.in`, `agent/internal/health`, `agent/internal/updater` | tested (logic); built (boot); boot-loop guard in the UEFI VM; the GRUB fallback in the UEFI VM with a GRUB 2.12 build of the same modules (the image's GRUB 2.14 not yet); not on hardware: no rollback has run on a real device |
| REL-002 | Trial boot detection; commit only when the critical units, `/data`, an output, frames on every connected output and the backend all pass within 10 min; otherwise roll back. What that means in practice: **a network outage avoids a rollback only when the device has no link or no default route.** With the link up and Castmill out of reach for 10 minutes (DNS, the internet connection, Castmill itself, a proxy), a good update is rolled back, and its version is not installed again on that device until a factory reset. The same happens when no screen is connected during the trial, unless the device schedule put the screens in standby. The other way round, an update that breaks the network adapter looks like "no link" and is committed. | `agent/internal/health`, `agent/internal/updater` | tested (logic); not on hardware |
| REL-003 | `RuntimeWatchdogSec=30s`; watchdog drivers in the kernel config (x86-64: `iTCO_wdt` as a module); the VM gets an emulated `i6300esb`. Agent (`WatchdogSec=60`) and session (Weston `systemd-notify`) are watched by systemd. Whether the Intel PC has a working watchdog device is not checked; without one systemd skips the hardware watchdog. | `system.conf`, `castmill.cfg`, `castmill-x86.cfg`, `run-vm.sh` | built; not on hardware |
| REL-004 | Frame heartbeat → reload → restart player; `Restart=always`; player crash loop → session restart; session crash loop → reboot. | `agent/internal/agent` (frame watchdog), unit files | partly tested; not on hardware |
| REL-005 | Updates write only the inactive slot; `activate-installed=false` so a power cut can't activate an update early; atomic writes (fsync + rename) for all agent state. | `system.conf` (RAUC), `config.WriteFileAtomic` | tested (logic); a power cut during installation: not tried |
| REL-006 | Volatile logs + 16 MB persistent journal on `/data`; zram swap; `noatime`, `commit=30`. | `castmill-base` | built |
| REL-007 | A `factory-reset` file on the boot partition: `/data` is recreated at boot. No factory reset from Castmill: the boot-time script honours a reset flag from the agent, but nothing sets it (no bridge method, no command). An owner can't take back a device that someone else paired without going to it ([Factory reset](operate/factory-reset.md)). | `castmill-data-setup`, `agent/internal/system` | built |
| REL-008 | Agent reconnects with back-off; NetworkManager retries forever; clock from the HTTPS `Date` header when NTP is blocked; activation postponed until time is trusted; DRM hotplug starts/stops players. | agent, `castmill-outputs`, udev rule | partly tested |

## Updates

| ID | Status | Where | Verified |
|---|---|---|---|
| UPD-001 | RAUC A/B (ext4 slots): GRUB with boot counting on UEFI targets; on the Raspberry Pi 5 the firmware's tryboot with one boot partition per slot ([ADR-0009](adr/0009-raspberry-pi-tryboot.md)). A bundle holds the root filesystem only. On UEFI targets the boot partition (GRUB, `grub.cfg`) is written at install and never updated. | `rauc-conf.bbappend`, wks files, `castmill-tryboot` | built; Intel PC: boot from the installed slot only. An update and the switch to the other slot: not on hardware. Pi backend tested (`scripts/test-tryboot.sh`); nothing has run on a Pi |
| UPD-002 | Installation streams into the inactive slot in the background; the player keeps running. RAUC downloads the bundle itself and doesn't get the proxy settings of `castmill.conf`: where a proxy is the only way out, the device pairs and plays but can't update (read from the unit files, not tried). | updater, `rauc.conf` (drop-in) | tested (logic); not on hardware |
| UPD-003 | The agent handles maintenance windows (per day, crossing midnight, device time zone), "update now" and a 24 h security policy. **Nothing can set the window or the security policy:** no message from Castmill, no bridge method and no `castmill.conf` key. Every device activates updates between 03:00 and 05:00 in its time zone, and the time zone comes only from `castmill.conf`; without it the device runs on UTC. "Update now" from Castmill works. | `agent/internal/maintenance`, `agent/internal/agent` | tested (logic) |
| UPD-004 / 005 | – Release channels, staged percentage rollouts and automatic pausing on failures: not started. In place and deployed on Castmill (ADR-0010): releases imported from the release manifest, an organization policy and per-device override for the target version, update status and progress on the device page; `castmill-agent update` on the device for tests. | [Castmill integration](castmill-integration.md#os-updates) | – |
| UPD-006 | Bundles stream over plain HTTPS from the GitHub release, without a client certificate (ADR-0008 dropped device certificates); adaptive updates (`block-hash-index`). The agent doesn't check the `sha256` and `size` that Castmill sends with a target: RAUC's signature check is what protects the bundle. | bundle recipe, agent, `scripts/release-manifest.py` | built; not on hardware |

## Display and media

| ID | Status | Where | Verified |
|---|---|---|---|
| MED-001 | Weston kiosk-shell on KMS/DRM, Electron as a native Wayland client. | `castmill-session`, `weston_%.bbappend` | Intel PC (playback) |
| MED-002 / 003 / 004 | Intel: Mesa `iris` for GPU rendering (CSS, WebGL, compositing) and the Intel media driver (iHD, from `meta-intel`) for VA-API video decoding; Chromium flags per platform. Each player reports hardware or software rendering and the formats it decodes in hardware (`castmill-agent status`, journal). Raspberry Pi 5: the decoder path is not confirmed. Benchmark matrix pending. | `mesa.bbappend`, `kas/x86-64.yml`, `castmill-player` recipe, `player/app/gpu.js` | tested (report); not on hardware: VA-API and the GPU report are not checked on the Intel PC |
| MED-005 | One player process per output, pinned by app ID. Mode, rotation and scale per output: the agent can write them into the compositor configuration, but nothing sets them. `setDisplays` from Castmill carries walls only and the device has no command for them. Castmill's orientation setting rotates the content with CSS in the device app. | `agent/internal/session`, `castmill-player@.service` | tested (config generation); Intel PC (several outputs as separate players) |
| MED-006 | Castmill's device schedule: the device app blanks the screen; the agent puts the display in standby over HDMI-CEC or DDC/CI and wakes it. Saved on `/data`, applied offline, accepted by the health check while displays are in standby. | `agent/internal/display`, `agent/internal/agent/display.go`, `player/app/bridge.js` | tested (schedule, encoding); VM (without CEC/DDC); not on hardware: CEC and DDC/CI not tried on real displays |
| MED-007 | Device info (OS, Electron, Chromium versions) goes to Castmill through the bridge. Hardware details (CPU, memory, GPU, graphics acceleration, hardware-decoded formats, display mode) go to Castmill through `getHardwareInfo`, shown in the device details, and to `castmill-agent status`. | `player/app/bridge.js` | tested |
| MED-008 | Video walls: one player across a grid of outputs (`display wall`), with bezel gaps; a kiosk-shell patch adds output positions and windows spanning several outputs ([ADR-0012](adr/0012-video-walls.md)). Set up from the Screens tab of the Castmill dashboard, which shows a PC's outputs (`getDisplays`, `setDisplays` on trial with automatic revert, `identifyDisplays`; [ADR-0013](adr/0013-video-walls-from-castmill.md); one organization per PC), or on the device. | `agent/internal/session/wall.go`, `agent/internal/agent/displays.go`, `weston_%.bbappend` (patch), `castmill-outputs` | tested (layout, trial); Intel PC: walls created from the dashboard, first use. Trial and revert, unplugging a screen and refresh pinning: not on hardware |

## Device management

| ID | Status | Where | Verified |
|---|---|---|---|
| MGT-001 | Through Castmill's device app and dashboard: restart app, reboot device (bridge → agent), refresh, clear cache, telemetry. Screenshots and log upload: not started, neither on the device (no bridge method) nor in Castmill. A release image has no SSH or console login, so its logs can't be read. | `player/app/bridge.js`, agent | tested (bridge) |
| MGT-002 | – (after 1.0) | | |
| MGT-003 | The agent is a separate service; the frame watchdog reloads and restarts a hung player. Every command from Castmill goes through the device app inside the player: while the player is down there is no remote access, only the restart and reboot chain of REL-004. | agent | tested (watchdog) |
| MGT-004 | CPU usage and load, memory, `/data` usage, temperatures, network type, IP and Wi-Fi signal, uptime, in Castmill's `TelemetryData` format. Pi throttling, storage wear and dropped frames are not collected. | `agent/internal/telemetry` | tested |

## Installation and provisioning

| ID | Status | Where | Verified |
|---|---|---|---|
| PRV-001 | x86 USB installer stick: automatic disk choice with countdown, menu, progress, `castmill.conf` copy, power off. Secure Boot has to be off; the installer doesn't set the boot order. | `castmill-os-installer.bb`, `castmill-installer` | shellcheck; Intel PC (installation, boot from the internal disk) |
| PRV-002 | Pi image as `wic.zst` + `bmap` (flashable with bmaptool). No Raspberry Pi Imager entry. | `kas/rpi5.yml` | built; nothing has run on a Pi |
| PRV-003 | Castmill's pincode and QR code on screen (Castmill device app). Zero-touch bulk enrollment with an organization token: not started; `castmill.conf` accepts the `[enrollment]` keys and nothing uses them. | Castmill device app | Intel PC (pairing) |
| PRV-004 | – | | |
| PRV-005 | `castmill.conf`: Wi-Fi, proxy (+ CA), NTP, time zone; moved into `/data` and deleted from the boot partition. From a USB stick (udev, `provision-usb`) and the on-screen Wi-Fi setup of the status page and of the device menu (`getWifiStatus`/`connectWifi` bridge calls), all only while offline ([Wi-Fi on site](setup/wifi.md)). Wi-Fi country (`wifi_country`, else the time zone's country) as a cfg80211 module option and `iw reg set`, with `wireless-regdb`. Proxy: the agent and the players use it; RAUC doesn't (UPD-002). The proxy's CA certificate is saved and nothing uses it, so a proxy that inspects TLS doesn't work. Wi-Fi is open or WPA-PSK (no WPA-Enterprise), with DHCP only (no static address). | `agent/internal/provision`, `agent/internal/wifi`, `player/app/status.js`, `player/app/bridge.js` | tested; Intel PC: Wi-Fi from the status page and from `castmill.conf` on a USB stick. Not on hardware: the device menu, Wi-Fi country, a proxy |

## Development

| ID | Status | Verified |
|---|---|---|
| DEV-001 / 002 | `scripts/run-vm.sh` (2 outputs, watchdog); pairing with castmill.net or a local Castmill backend; `castmill-agent update` for update and rollback tests. | booted on an Apple Silicon Mac (QEMU): pairing, playback, telemetry |
| DEV-003 | `release.yml` runs on every push to `main`: when the commits since the last release need one (`feat`, `fix` and the like), it builds all targets, re-signs the bundles after a maintainer's approval, creates the tag and publishes the release. `build.yml` also builds on demand. No test gate between build and signing (QEMU tests are planned as the last step before 1.0, [roadmap](specs/11-roadmap.md)). | runs for every release and on demand |
| DEV-004 | `kas/dev.yml` → `castmill-dev` (SSH firewall rule), backend override allowed only there, red "DEVELOPMENT IMAGE" badge on screen. The `vm-arm64` image of a release is a development image (SSH, root login) built with the production keyring, and its bundle is re-signed with the production key like the others. | built |

## Licensing

| ID | Status | Where | Verified |
|---|---|---|---|
| LIC-001 | `REUSE.toml` + `LICENSES/`. `reuse lint` is run by hand; it is not in CI. | `REUSE.toml` | by hand, not in CI |
| LIC-002 | – `INCOMPATIBLE_LICENSE` is not set, so nothing keeps GPLv3 packages out of the image, and which ones are in it is not known. | | |
| LIC-003 | – A release publishes images, bundles, SBOMs, CVE reports and checksums. It has no license manifest, no source archive for the GPL/LGPL packages and no written source offer. | `build.yml`, `release.yml` | |

## Known gaps and decisions to make

What is planned for each of these is in the [roadmap](specs/11-roadmap.md).

- **Hardware**: one Intel PC is the only real device anything has run on (see the note at the top). Nothing has run on a Raspberry Pi 5.
- **Updates on real devices**: no device has yet taken an update from the dashboard end to end, and no rollback has run on one.
- **dm-verity** and erofs: designed, not built (SEC-001). Secure Boot, TPM, encrypted `/data`: not started, to decide before 1.0.
- **Boot partition on x86-64**: GRUB and `grub.cfg` are written at install and no update replaces them. A change to the boot setup needs a reinstall. Devices installed from releases before the GRUB fallback and the initial `grubenv` don't get either without one (dm-verity needs a reinstall too).
- **Time zone and maintenance window**: not settable from Castmill (UPD-003). A device set up without `castmill.conf` runs its schedule and its update window on UTC.
- **Taking a device back**: a screen belongs to whoever enters its pincode first. Its owner can only take it back at the device (REL-007).
- **Proxies**: updates don't go through the proxy, and the proxy's CA certificate is not used (UPD-002, PRV-005). No real proxy has been tried.
- **License checksums for Go modules**: licensing is decided ([ADR-0007](adr/0007-licensing.md)); the agent recipe still needs per-module `LIC_FILES_CHKSUM` entries for its Go dependencies.
- **Backend**: devices load Castmill's device app from `https://castmill.net`, with the native integration (`CastmillOSMachine`: OS updates, device details, the Screens tab) deployed there. The server is built into the image; `castmill.conf` can change it on development images only. The backend CA isn't pinned (system roots).
- **Device location**: devices register without one (`getLocation` returns nothing). The plan is to set it in the Castmill dashboard, which already stores `loc_lat` and `loc_long`. GPS for moving screens comes later ([Castmill integration](castmill-integration.md#location)).
- **OS updates from Castmill**: release import, policy, device override, status and progress are in place. Channels, staged rollouts and the automatic halt on rollbacks are not started (UPD-004 / 005).
- **Fallback screen** when the player can't start: the status page is part of the player process; a native fallback (spec 07) is still to do.
