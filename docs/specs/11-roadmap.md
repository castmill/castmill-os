# 11 — Roadmap

Status: v0.7.0 released · Updated 2026-12-13 · No dates: each stage is done when its items are done.

Castmill OS moves to 1.0 in stages. Releases are numbered automatically from the commits on `main`, so a stage is not a version number: it is a list of work, and the release that completes it gets whatever number comes next. Each release is a GitHub pre-release that can be installed and tested. What exists today, requirement by requirement, is in the [implementation status](../implementation-status.md).

## Done

**v0.1 (first test release)**

- [x] Yocto 6.0 "Wrynose" build with kas for `x86-64`, `rpi5` and `vm-arm64`; `meta-castmill` layer; CI (`checks.yml`, `build.yml`, `release.yml`) on standard GitHub runners
- [x] A/B updates with RAUC: GRUB boot counting on UEFI, `castmill-health` commit and rollback, maintenance windows, read-only root filesystem, everything writable on `data`
- [x] Castmill's device stack ([ADR-0008](../adr/0008-reuse-castmill-device-stack.md)): kiosk shell runs Castmill's device app, `castmillOS` bridge, `CastmillOSMachine` in Castmill
- [x] Weston kiosk-shell with one kiosk shell per output ([ADR-0004](../adr/0004-sway-kiosk-compositor.md))
- [x] `castmill.conf` provisioning, factory reset, telemetry, device schedule with display power over HDMI-CEC / DDC/CI
- [x] Development VM for Apple Silicon Macs; documentation site

**v0.2**

- [x] Intel x86-64 USB installer
- [x] Intel GPU rendering (Mesa `iris`) and hardware video decoding (VA-API, Intel media driver)
- [x] Hardware details for Castmill's device page (CPU, memory, GPU, acceleration, decoding, display)
- [x] Raspberry Pi 5 A/B updates with the firmware's tryboot ([ADR-0009](../adr/0009-raspberry-pi-tryboot.md))
- [x] HTML-in-canvas for widgets

**v0.3 (managed from Castmill)**

- [x] OS updates from Castmill ([ADR-0010](../adr/0010-os-updates-from-castmill.md)): release manifest, agent and bridge (Castmill OS); release import, organization policy, device override, update status on the device page (Castmill #618)
- [x] Wi-Fi on site: on-screen setup on the status page and `castmill.conf` from a USB stick, both only while offline
- [x] Wi-Fi in the player menu, for paired devices that play from their cache while offline (Castmill #627); Wi-Fi country from `castmill.conf` or the time zone
- [x] Production signing: offline root CA, signing key in a protected, approval-gated release job ([Release signing](../release-signing.md))
- [x] Layer versions pinned (`kas/*.lock.yml`, updated with `scripts/lock-layers.py`)
- [x] CVE report published with each release (`sbom-cve-check` on each image's SBOM)
- [x] Castmill dashboard: set a device's location; live online status when the dashboard opens; versioned device-app files (content-hashed and `immutable`; the page that loads them is never cached)
- [x] Video walls on one device, configured on site: one player across a grid of outputs ([ADR-0012](../adr/0012-video-walls.md))
- [x] Boot-loop guard: a committed slot that keeps rebooting is rejected ([spec 05](05-reliability.md)); `castmill-agent verity` for the update handlers, the first part of dm-verity ([ADR-0011](../adr/0011-dm-verity.md))
- [x] Releases made automatically from the commits on `main`; release candidates `v0.3.0-rc.2` (first production-signed release) to `rc.5`. Devices flashed with an earlier or a development image trust the development key and can't update to v0.3: flash them once with a release ([Release signing](../release-signing.md))

**v0.4 and v0.5 (video walls from Castmill, first devices in use)**

- [x] Video walls set up from the Castmill dashboard ([ADR-0013](../adr/0013-video-walls-from-castmill.md)): the agent reports a PC's outputs, a layout runs on trial and reverts by itself unless the player comes back on it; the Screens tab in the dashboard (Castmill #679); one organization per PC
- [x] Device details say which PC an output is on and how many outputs the PC has
- [x] Update progress on the device page (Castmill #681)
- [x] Release images trust the production keyring (v0.5.0). The images of v0.3.0-rc.2 to v0.4.0 carried the development keyring by mistake: a device installed from one of them can't verify release bundles and has to be installed again from v0.5.0 or later
- [x] Status page stays on screen while Castmill can't be reached; the player starts within seconds of the network coming up; Wi-Fi from `castmill.conf` with special characters
- [x] On an Intel mini PC with four HDMI outputs: installer, boot from the internal disk, Wi-Fi on site, pairing, playback, several players on one PC, walls from the dashboard

**v0.6**

- [x] Outbound firewall: only what a player needs gets out, and nothing to the local network ([Network](../operate/network.md))

## To 1.0

Five stages, in this order. The first two come first because they decide what is written to a device at install time: on x86-64 an update replaces the system slot only, so GRUB, `grub.cfg` and the partition layout stay as installed for the life of the device.

### 1. Updates that can be trusted

Fixes to the update path, then the first update on real hardware.

- [x] RAUC downloads bundles through the configured proxy
- [x] The trial boot tells a bad release from a bad night: Castmill unreachable, or a screen that is off, no longer rolls back a good release and bans its version ([ADR-0014](../adr/0014-trial-boot-verdicts.md))
- [x] A release that drops a network adapter's driver is rolled back, not committed (one that only loses the link waits for the trial's end)
- [x] The trial boot has a deadline outside the agent and the health check under test (`castmill-trial-guard`; a slot broken below them is left to the kernel's panic reboot, the hardware watchdog and the boot counting, [ADR-0014](../adr/0014-trial-boot-verdicts.md))
- [ ] No downgrade below a floor; the agent checks the size and SHA-256 Castmill sends with a target
- [x] GRUB: the initial `grubenv` is on the boot partition; a slot whose kernel can't be loaded falls back to the other slot, also with a damaged `grubenv` (only for a kernel that can't be loaded: GRUB can't count boots with a damaged `grubenv`, which the agent now rewrites); a kernel that doesn't find its root partition restarts; `grub.cfg` loads per-slot files for dm-verity ([ADR-0011](../adr/0011-dm-verity.md))
- [x] The agent repairs a damaged `grubenv`, and notices when GRUB skips the committed slot (early power cuts, a kernel that failed to load) instead of running the older version silently; a skipped version is installed again, not banned ([ADR-0015](../adr/0015-damaged-grubenv-and-skipped-slots.md))
- [ ] On the Intel mini PC: an update from the dashboard end to end, a deliberately broken release (rollback), a power cut during installation, the firewall as a built image (also behind a proxy and on IPv6), a full pass on video walls

### 2. The final boot layout

- [ ] dm-verity on the system slots ([ADR-0011](../adr/0011-dm-verity.md)): verity images, boot setup on UEFI, the system mounted through it. The agent's part is done. Devices installed before this need one reinstall.
- [ ] **To decide:** UEFI Secure Boot with signed kernels, the disk key in the TPM and an encrypted `data` partition. All three need the boot and disk layout, so they are either done here or moved after 1.0 with the consequence written down (secrets on `data` are plain text until then).
- [ ] **To decide:** Raspberry Pi 5 in 1.0, or x86-64 only. v0.4.0 boots and plays content on a Pi 5; tryboot updates and rollback, and hardware video decoding still need a test (on a Pi flashed with v0.5.0 or later: the v0.4.0 image can't take release updates), and dm-verity needs its Pi boot setup.

### 3. Manageable in the field

What an operator needs when the device is on a wall somewhere else.

- [ ] Time zone and maintenance window set from Castmill (today: the window is 03:00–05:00 in the device's time zone, and the time zone can be set only in `castmill.conf`; without it the device runs on UTC)
- [ ] Logs and a screenshot from a release device, on request from Castmill
- [ ] Persistent device identity ([ADR-0016](../adr/0016-persistent-device-identity.md)): each output logs in to Castmill with a key derived from a secret held in the hardware, so a reinstall keeps every screen's record; algorithms and key storage can be improved later by OTA
- [ ] Factory reset from Castmill, and a way for an owner to take back a device paired to another account (needs an ADR; no reset that anyone with a USB stick can do on an online device)
- [ ] The device menu on a paired device can be locked
- [ ] Staged rollouts and channels in Castmill, automatic halt when devices roll back
- [ ] Allowed domains per organization, enforced in the player, with blocked requests reported to Castmill (needs an ADR; the second layer above the firewall)
- [ ] Rotation and mode per output from Castmill; the proxy's CA certificate given to the player
- [ ] A message on screen when `castmill.conf` has an error, and when the player can't start

### 4. Ready to be distributed

- [ ] License compliance in every release: license texts and manifest, corresponding source for GPL/LGPL packages; GPLv3 kept out of the image by configuration; REUSE lint in CI
- [ ] `SECURITY.md` and an advisory process; Electron/Chromium in the CVE report and a way to hear of its security releases; who triages the CVE report and how fast a fix ships
- [ ] Release numbering for 1.0 and after: release candidates that are not published as final, and how a fix for 1.0 ships without everything else on `main`
- [ ] Signing: the certificate's expiry is watched; what happens to devices if the key leaks is tested once
- [ ] RAM, image size, boot time and the video benchmark measured against the targets in [spec 01](01-vision-and-requirements.md) and [spec 06](06-display-and-media.md); Intel VA-API and display power over HDMI-CEC / DDC/CI checked on real screens
- [ ] **To decide:** each MUST in [spec 01](01-vision-and-requirements.md) that 1.0 will not have is either built or given a lower level, so that 1.0 can be declared against the spec
- [ ] **To decide:** release images work with castmill.net only (the server is built in, and the firewall refuses a server on the local network). Self-hosted Castmill: in 1.0 or after

**Feature complete (FC)** is the release that finishes stages 1 to 4.

### 5. Quality gates

After FC, no new features:

- [ ] Automated QEMU tests in CI (`qemu-test.yml`): boot, health check, update, rollback, a failed slot; required before a release is signed. Added after FC, as the last step before 1.0.
- [ ] Provenance attestations and signatures for all release files, not only the bundles
- [ ] Pilot on real screens and a 30-day soak without incidents
- [ ] **v1.0 release**

## After 1.0

- [ ] Native video path (`castmill-videod`) if measurements show it's needed
- [ ] Video walls built from several devices, kept in sync
- [ ] Tier 2 hardware: Pi 4, AMD, RK3588; Pi 5 / CM5 signed boot; Raspberry Pi Imager entry; bulk provisioning
- [ ] Network-boot installation; LTE modems
- [ ] GPS/GNSS location for moving screens ([Castmill integration](../castmill-integration.md#location))
- [ ] Remote shell with auditing; live remote view (WebRTC)
- [ ] Audio output choice; Wi-Fi beyond WPA-PSK with DHCP (enterprise, static addresses); trademark policy for the Castmill™ name and logo
- [ ] Hardware lab driven from CI ([spec 10](10-build-release-testing.md)); power-cut and network chaos tests
- [ ] Production signing key in a cloud KMS/HSM
