# 02 — System architecture

Status: describes what is built on `main`; items marked *planned* are not implemented yet ([implementation status](../implementation-status.md)).

## Overview

Castmill OS is built with the Yocto Project as a set of complete, signed system images, one per hardware family. Devices have no package manager. The whole operating system, including the Electron runtime and the Castmill player, is one versioned artifact that is tested as a unit and installed atomically.

```
┌───────────────────────── user space ─────────────────────────┐
│  Kiosk shell (Electron, user: player) → Castmill device app  │
│  castmill-agent  (user: agent; RAUC, NetworkManager, CEC)    │
│  castmill-videod (optional native video path, later)         │
├──────────────────────────────────────────────────────────────┤
│  Weston kiosk-shell (ADR-0004)                               │
│  Mesa (iris / v3d) · libva + Intel media driver (iHD)        │
├──────────────────────────────────────────────────────────────┤
│  systemd · NetworkManager · RAUC · nftables · timesyncd      │
│  journald (volatile + small persistent ring buffer)          │
├──────────────────────────────────────────────────────────────┤
│  Linux kernel (LTS; Raspberry Pi kernel fork on Pi)          │
└──────────────────────────────────────────────────────────────┘
```

## Build system

- **Yocto Project 6.0 "Wrynose" LTS** with one project layer, `meta-castmill`: distro configuration (`DISTRO = "castmill"`), images, the update bundle, the installer, agent, kiosk shell, session, boot configuration (GRUB on UEFI, firmware tryboot on the Pi) and kernel configuration fragments. Platform differences are machine overrides, not separate layers.
- Upstream layers: `bitbake`, `openembedded-core`, `meta-yocto` (generic machines only), `meta-openembedded`, `meta-rauc`, `meta-raspberrypi` (Pi 5), `meta-intel` (x86-64, Intel media driver only). Electron is the prebuilt release (`electron-bin` recipe). Layer versions are pinned per target (`kas/*.lock.yml`). *To evaluate:* `meta-security`.
- Builds are described with **kas** files so they are reproducible on any CI runner.
- See [10](10-build-release-testing.md).

## Image types

| Image | Contents | Use |
|---|---|---|
| `castmill-os-image` | Production rootfs | Installed into A/B slots |
| `castmill-os-bundle` | RAUC bundle of the rootfs | OTA updates |
| `castmill-os-installer` (x86) | USB stick that writes the disk image to the internal disk | Installing Intel PCs |
| Development image | `castmill-os-image` with SSH, root login and a "DEVELOPMENT IMAGE" badge (`kas/dev.yml`) | Development only |

### Build targets

| Target | Machine | Purpose |
|---|---|---|
| `x86-64` | `genericx86-64` | Intel/AMD mini PCs |
| `rpi5` | `raspberrypi5` | Raspberry Pi 5 / CM5 |
| `vm-arm64` | `genericarm64` (UEFI) | Development VM for Apple Silicon Macs (QEMU/UTM); see [development guide](../development.md) |

## Disk layout

| Partition | Size (initial) | Filesystem | Mount | Notes |
|---|---|---|---|---|
| `boot` / ESP | 256 MB (UEFI), 64 MB (Pi) | vfat | `/boot` | GRUB and its A/B state (UEFI); `autoboot.txt` (Pi); `castmill.conf`, `factory-reset` |
| `boot_a`, `boot_b` | 128 MB each | vfat | – | Pi only: kernel, device trees, `config.txt` per slot ([ADR-0009](../adr/0009-raspberry-pi-tryboot.md)) |
| `rootfs_a` | 1.5 GB | ext4, read-only, not integrity-checked (*planned:* dm-verity, [ADR-0011](../adr/0011-dm-verity.md)) | `/` | System, slot A |
| `rootfs_b` | 1.5 GB | ext4, read-only, not integrity-checked (*planned:* dm-verity, [ADR-0011](../adr/0011-dm-verity.md)) | `/` | System, slot B |
| `data` | rest | ext4, not encrypted (LUKS2 with the key in the TPM is not decided, see the [roadmap](11-roadmap.md)) | `/data` | Player profiles and cache, agent state, configuration, logs; grown on first boot |

Slot size leaves room for the image to grow. A slot is overwritten as a whole on update.

### Writable state

Everything writable lives under `/data`. Bind mounts and `systemd-tmpfiles` map it into place:

- `/data/castmill/player`: the kiosk shell's profiles (one per output: Castmill credentials, settings, cache)
- `/data/castmill/identity` (root only, 0700): the disk copy of the device's identity root ([ADR-0016](../adr/0016-persistent-device-identity.md)); only `castmill-identity.service` reads it
- `/data/castmill/state`: the device ID (`machine-id`), update state, device schedule
- `/data/castmill/config`: provisioning results, NetworkManager connections, per-device configuration
- `/data/log`: small persistent log ring buffer
- `/etc` is read-only. The few settings that change (for example NetworkManager connections, time servers and the time zone) are kept under `/data` and linked or bind-mounted into place.

**Factory reset** reformats `data`. On the next boot the device is a fresh, unpaired player with a new device ID.

## Boot flow

1. Firmware → bootloader with A/B slot selection and boot counting (GRUB boot counting on x86-64, the firmware's `tryboot` on Pi, [ADR-0009](../adr/0009-raspberry-pi-tryboot.md)).
2. Kernel, straight from the slot, with no initramfs. The root filesystem is mounted as plain read-only ext4. *Planned:* the kernel sets up dm-verity itself, still without an initramfs ([ADR-0011](../adr/0011-dm-verity.md)). Secure Boot and a TPM unlock of `data` are not decided ([roadmap](11-roadmap.md)).
3. systemd → network, time sync, compositor, player, agent.
4. **Health check** (`castmill-health.service`, see [05](05-reliability.md)) → `rauc status mark-good` → boot counter reset.

## Runtime components

| Component | Responsibility | User |
|---|---|---|
| Weston kiosk-shell (`castmill-session`) | Wayland compositor; each kiosk shell's window fullscreen on its output; no shortcuts or launcher | `player` |
| Kiosk shell (`castmill-player@<output>`) | Electron, one process per output; loads Castmill's device app and offers it the `castmillOS` bridge; local status page | `player` |
| `castmill-agent` | Native side of the bridge, OS updates (RAUC D-Bus, maintenance windows, targets from Castmill), health, telemetry, provisioning, display layout and video walls, display power (CEC/DDC), on-site Wi-Fi | `agent` (limited capabilities) |
| `castmill-health` | Post-boot and periodic health checks; commits or rejects slots | `root` (oneshot) |
| `rauc` | Installs and verifies bundles; manages slots | `root` |
| NetworkManager | Ethernet, Wi-Fi, (later) LTE; profiles from `/data` | `root` |

The player and the agent are deliberately separate, so the agent can detect a hung or crashed player and restart it (REL-004). Every command from Castmill goes through the device app inside the player, so while the player is down there is no remote access; MGT-003 is not met yet ([implementation status](../implementation-status.md)).

## Player delivery

The Electron runtime and the kiosk shell are part of the OS image; Castmill's device app is loaded from the Castmill server ([ADR-0008](../adr/0008-reuse-castmill-device-stack.md)). One image version = one tested combination. Electron's own auto-updater is disabled.

Trade-off: a player hotfix needs an OS release. Adaptive/streamed RAUC updates keep that cheap, and the release pipeline has to support fast patch releases. To revisit if the player's release pace requires it.

## Interfaces

- **Device ↔ Castmill:** Castmill's device app over its device channel (pairing, content, commands, telemetry, OS update targets and status); the agent only probes reachability, and RAUC streams update bundles over HTTPS. See [Castmill integration](../castmill-integration.md).
- **Kiosk shell ↔ agent:** local Unix socket (`/run/castmill-agent/player.sock`: state, bridge calls, frame heartbeat, GPU report).
- **Agent ↔ system:** D-Bus to RAUC, systemd/logind and NetworkManager.
- **Session:** the agent writes the Weston configuration (outputs, video walls) and restarts the session; screenshots are *planned*.
