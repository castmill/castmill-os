# 11 — Roadmap

Status: v0.3 released · Updated 2026-12-06 · No dates: each release ships when its items are done.

Castmill OS moves to 1.0 in releases. Each one is a GitHub pre-release that can be installed and tested; what's missing on real hardware is tracked in the [implementation status](../implementation-status.md).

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

## v0.4: tamper-evident system

- [ ] dm-verity on the system partitions ([ADR-0011](../adr/0011-dm-verity.md)): verity images and boot setup on UEFI, then the Raspberry Pi; erofs
- [ ] Fixes from the hardware tests on an Intel mini PC and a Raspberry Pi 5: installer, GPU and video, Pi A/B updates, display power, Wi-Fi on site, OS updates from Castmill
- [ ] RAM, image size and boot time measured against the targets in [spec 01](01-vision-and-requirements.md)
- [ ] Video benchmark on both platforms ([spec 06](06-display-and-media.md))

## Feature complete (FC)

The last pre-1.0 release with new features. To be confirmed:

- [ ] UEFI Secure Boot with signed kernel images (x86-64); disk key in the TPM, encrypted `data`
- [ ] Pi 5 / CM5 signed boot: documentation and tooling (optional per customer)
- [ ] Multi-output: rotation and modes set from Castmill
- [ ] Video walls configured from Castmill ([ADR-0013](../adr/0013-video-walls-from-castmill.md); on site since v0.3)
- [ ] Screenshots and log upload as Castmill features
- [ ] Raspberry Pi Imager entry; bulk provisioning
- [ ] Staged rollouts and channels in Castmill, automatic halt on rollbacks
- [ ] `SECURITY.md`, advisory process, license compliance artifacts in releases (GPL/LGPL sources), trademark policy for the Castmill™ name and logo

## v1.0

Only quality gates after FC, no new features:

- [ ] Automated QEMU tests in CI (`qemu-test.yml`): boot, health check, update, rollback; required for every release. Added after FC, as the last step before 1.0.
- [ ] Provenance attestations for release files
- [ ] Pilot on real screens and a 30-day soak without incidents
- [ ] **v1.0 release**

## After 1.0

- [ ] Native video path (`castmill-videod`) if measurements show it's needed
- [ ] Video walls built from several devices, kept in sync (walls on one device: FC)
- [ ] Tier 2 hardware: Pi 4, AMD, RK3588
- [ ] Network-boot installation; LTE modems
- [ ] GPS/GNSS location for moving screens ([Castmill integration](../castmill-integration.md#location))
- [ ] Remote shell with auditing; live remote view (WebRTC)
- [ ] Hardware lab with self-hosted runners; power-cut and network chaos tests
- [ ] Production signing key in a cloud KMS/HSM
