# Introduction

Castmill OS is an open source **appliance operating system** for digital signage. It turns an Intel mini PC or a Raspberry Pi 5 into a [Castmill](https://castmill.io) player that runs unattended, 24/7, for years.

## Why another operating system?

For years Castmill players have run on general-purpose operating systems: Android, stock Linux distributions, Windows and iOS. None of them were made for screens that nobody looks after, and the same problems keep coming back:

- updates that break the player, or stop halfway and leave the device unbootable
- filesystem corruption after power cuts
- configuration drift between devices that should be identical
- screens that need a person on site to recover
- large attack surfaces and slow security patching
- video acceleration that works on one OS release and silently stops on the next

Castmill OS fixes these by design. It is one signed image, built for a single job, that updates itself safely and repairs itself.

## Design principles

| Principle | What it means on the device |
|---|---|
| **Immutable and atomic** | The root filesystem is read-only. Updates replace the whole root filesystem in an inactive A/B slot and switch to it atomically (on PCs the bootloader is written at install and not updated). The system isn't integrity-checked yet (dm-verity is planned). |
| **Never needs a human on site** | Health-checked boots, automatic rollback, systemd and hardware watchdogs, and all writable state on one partition. Rollback and the watchdog work in the VM and aren't verified on hardware yet. |
| **Secure by default** | Signed updates, no inbound ports, an outbound firewall, a sandboxed agent and partly sandboxed players. Verified boot and disk encryption are on the [roadmap](../specs/11-roadmap.md). |
| **Fast media** | GPU rendering, several outputs and video walls. Hardware video decoding and 4K playback aren't measured on hardware yet. |
| **Installs at scale** | Install from a USB stick or flash in minutes, configure Wi-Fi and proxies with one file, pair with a pincode. |
| **Small** | Only what a signage player needs: no desktop, no package manager on the device. |

## What's in the box

- **Castmill's own device app** on every screen, loaded from castmill.net. On the production images for PCs and the Raspberry Pi that server is built in; the development VM image accepts another one in `castmill.conf`. It pairs, plays content and reports to the dashboard exactly like the other Castmill players.
- **A kiosk shell** (Electron), one process per screen, that gives the device app native OS access through the `castmillOS` bridge.
- **`castmill-agent`**, a small Go service for the OS side: device identity, telemetry, A/B updates, health checks and provisioning.
- **OS updates from the Castmill dashboard**: Castmill chooses the version each device runs and shows the progress of an update.
- **Video walls**: several outputs of one PC show one picture with one player. They are set up in the Screens tab of the Castmill dashboard, which lists the PC's outputs, or on the device. A PC belongs to one organization. See [Video walls](../operate/video-walls.md).
- **Wi-Fi setup on site**: on the screen (the status page, or the device app's menu on a paired device), or with a `castmill.conf` on a USB stick, while the device is offline. See [Wi-Fi on site](../setup/wifi.md).
- **A USB installer** for Intel PCs.
- **Weston** (Wayland) as the display server, **RAUC** for updates, **systemd**, **NetworkManager** and **nftables**, built with the **Yocto Project** (6.0 "Wrynose" LTS).

Read [How it works](./how-it-works.md) for the details.

## Supported hardware

| Tier | Hardware | Status |
|---|---|---|
| 1 | Intel mini PCs (x86-64, UEFI; reference: N100/N150/N200 and Core i3/i5 12th gen and newer) | Verified on one PC (Core i3-1315U, four HDMI outputs): USB installer, boot from the internal disk, Wi-Fi setup, pairing, playback, one player per output, video walls from the dashboard (first use). Not verified on hardware: OS updates and rollback, VA-API video decoding, display power over HDMI-CEC and DDC/CI |
| 1 | Raspberry Pi 5 / Compute Module 5 | Image builds; A/B updates with the firmware's tryboot. Boot and playback verified on Raspberry Pi 5 with v0.4.0; updates and Compute Module 5 remain unverified |
| dev | arm64 virtual machine (QEMU on Apple Silicon Macs, arm64 Linux) | Development image: boots, pairs, plays content, updates and rolls back |
| 2 | Raspberry Pi 4, AMD mini PCs, Rockchip RK3588 | Later |

See [Hardware support](../specs/09-hardware-support.md) for requirements and the qualification checklist.

## Project status

Castmill OS is in pre-releases for testing until 1.0; the newest is on the [releases page](https://github.com/castmill/castmill-os/releases). Releases are made automatically from the changes merged to `main` and are signed with the production key.

- **Works in the virtual machine:** the image, A/B updates with rollback, Castmill pairing, the native bridge, OS updates chosen in Castmill.
- **Verified on one Intel mini PC** (Core i3-1315U, four HDMI outputs): the USB installer and boot from the internal disk, Wi-Fi from the status page and from `castmill.conf` on a USB stick, pairing and playing content, each output as its own player, and creating a video wall from the dashboard's Screens tab (first use, without a detailed pass).
- **Not verified on real hardware:** an OS update from the dashboard end to end, rollback after a bad update, the egress firewall as a built image, Intel VA-API decoding and the GPU report, display power over HDMI-CEC and DDC/CI, IPv6, an HTTP proxy, and on a Raspberry Pi 5 everything but booting and playing content (v0.4.0).
- **Not built:** integrity checking of the system partition (dm-verity), Secure Boot and encryption of `data`. The system is a read-only ext4 today.
- **Since 0.6.0:** the firewall for outgoing connections, not yet verified on real hardware. See [Network requirements](../operate/network.md).

A device installed from a release image of v0.3.0-rc.2 to v0.4.0 can't receive updates: those images trust the development keyring and reject every release bundle. Reinstall it once from 0.5.0 or later.

[Implementation status](../implementation-status.md) lists every requirement and how far it's verified, and the [roadmap](../specs/11-roadmap.md) shows what is planned before 1.0.

## Next steps

- [Try it in a virtual machine on your Mac](./quick-start.md) in about five minutes.
- [Install it on an Intel mini PC](../install/intel-x86-64.md), the hardware it is verified on, or [on a Raspberry Pi 5](../install/raspberry-pi-5.md) (only boot and playback verified).
- [Pair it with Castmill](../setup/pairing.md).
