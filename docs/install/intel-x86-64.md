# Intel mini PCs (x86-64)

Install Castmill OS on an Intel or other x86-64 mini PC with UEFI firmware.

## What you need

| Part | Requirement |
|---|---|
| **CPU** | Intel N100, N150, N200 or Core i3/i5 12th gen and newer (reference hardware) |
| **Firmware** | UEFI. Legacy BIOS boot isn't supported. |
| **RAM** | 4 GB; 8 GB recommended for three screens |
| **Storage** | 32 GB or more: eMMC, NVMe or SSD. Barebone kits (many Intel NUCs) come without a disk or RAM: add an NVMe SSD. |
| **Screens** | HDMI and DisplayPort, up to four outputs depending on the model |
| **Wi-Fi** (optional) | Intel cards (AX200, AX201, AX210, AX211, BE200 and older) and Realtek PCIe cards (RTL8821CE, RTL8822BE/CE, RTL8851BE, RTL8852AE/BE/CE). Other cards, MediaTek and USB adapters included, have no driver in the image: use Ethernet. |
| **USB stick** | 2 GB or more, for the installer. It's only needed during installation and can install any number of PCs. |

Other x86-64 machines with Intel or AMD graphics usually work too, but only the reference hardware is tested. See [Hardware support](../specs/09-hardware-support.md).

::: info What has been verified on a PC
On one mini PC with a Core i3-1315U and four HDMI outputs: the installer stick, boot from the internal disk, Wi-Fi set up on the screen and from a USB stick, pairing, playback, one player per output, and video walls set up from the Castmill dashboard. Updates, rollback, hardware video decoding and display power are not verified on a PC yet: see [Known limitations](#known-limitations).
:::

## 1. Prepare the firmware

Open the firmware setup (usually <kbd>Del</kbd>, <kbd>F2</kbd> or <kbd>Esc</kbd> at power-on) and set:

- **Secure Boot: disabled.** Castmill OS isn't signed for Secure Boot yet.
- **Boot mode: UEFI only.**
- **Restore on AC power loss: Power On.** The player starts by itself after a power cut. Strongly recommended for signage.

## 2. Make the installer stick

Download `castmill-os-installer-genericx86-64.img.xz` from the [releases page](https://github.com/castmill/castmill-os/releases) and write it to a USB stick. Everything on the stick is erased.

::: code-group

```text [Windows / macOS / Linux]
Raspberry Pi Imager → Choose OS → Use custom → the .img.xz file
→ Choose storage → the USB stick → Write

(balenaEtcher and Rufus work too.)
```

```sh [Linux (bmaptool)]
lsblk                                            # find the stick, e.g. /dev/sdb
sudo bmaptool copy castmill-os-installer-genericx86-64.img.xz /dev/sdX
```

:::

After writing, your computer shows a drive called **CASTMILL**. Need Wi-Fi, a proxy or a time zone? Copy `castmill.conf.example` to `castmill.conf` on that drive and edit it ([reference](../setup/castmill-conf.md)). On Windows, check that the name doesn't end in `.txt`. The installer copies it to every PC it installs.

## 3. Install

1. Plug the stick into the PC and power it on. Open the boot menu (usually <kbd>F7</kbd>, <kbd>F10</kbd>, <kbd>F11</kbd> or <kbd>F12</kbd>; on Intel NUCs <kbd>F10</kbd>) and choose the USB stick.
2. The installer shows the internal disk it will use, with its model and size, and starts after **10 seconds**. **Everything on that disk is erased**, including any Windows installation.
   - To use another disk, or to cancel, press any key during the countdown. A menu lists the disks.
   - With a single disk there's nothing to do: no keyboard is needed.
3. It writes Castmill OS (a progress percentage shows) and copies `castmill.conf`. That takes one to three minutes.
4. The PC powers off. **Remove the stick.** If it stays in and the firmware boots from USB first, the next power-on installs again and erases the device, its pairing included.

The same stick installs any number of PCs.

::: details Which disk does the installer pick?
NVMe first, then eMMC, then SATA, and the largest disk of the best kind. It never picks the stick itself or other USB disks. If the PC has no internal disk, the menu lets you install to a USB SSD instead. A cheap USB stick isn't a good place to run Castmill OS: playing 24/7 wears it out.
:::

::: details Without the installer
You can also write the disk image `castmill-os-image-genericx86-64.rootfs.wic.zst` to the internal disk directly: take the SSD out and flash it with a USB adapter, or boot a live Linux on the PC and use `bmaptool copy` on the internal disk.
:::

## 4. Boot

Power on (without the stick). You'll see the Castmill OS logo in GRUB and on the console, with the version and the active slot, then Castmill's pairing screen on every connected screen. The first boot grows the `data` partition to fill the disk.

## 5. Pair

Claim each screen in the Castmill dashboard. See [Pair with Castmill](../setup/pairing.md).

## Updates

Intel devices have A/B updates: a new version is installed in the background into the inactive slot and activated in the maintenance window, with automatic rollback if it doesn't come up healthy. You start them from the Castmill dashboard. They are tested in the virtual machine; an update and a rollback on an Intel PC are not verified yet. See [Updates and rollback](../operate/updates.md).

A PC installed from v0.4.0 or an earlier release, or from a development image, can't install release updates: install it again with the stick of v0.5.0 or later ([Devices that need a reinstall](../operate/updates.md#devices-that-need-a-reinstall)).

## Known limitations

- **Updates and rollback are not verified on an Intel PC yet**, and neither are HDMI-CEC and DDC/CI [display power](../operate/device-schedule.md).
- **Secure Boot, TPM-based disk encryption and dm-verity are planned**, not available. The system partition is read-only, but its contents aren't integrity-checked: a change made to the disk from outside the running system isn't detected. dm-verity ([ADR-0011](../adr/0011-dm-verity.md)) changes what the installer writes, so devices installed before it need one reinstall to get it.
- **The installer doesn't check what is on the disk** and doesn't set the firmware's boot order. It erases the disk it picks after the countdown, also when that disk already runs Castmill OS.
- **GPU acceleration is not yet verified on Intel hardware.** The image has Intel's GPU driver (Mesa `iris`) for rendering and CSS effects, and the Intel media driver for hardware video decoding (H.264, HEVC, VP9, AV1, depending on the GPU). On a development image, `castmill-agent status` shows per screen whether it renders on the GPU and which formats it decodes in hardware.

See the [roadmap](../specs/11-roadmap.md) for what is planned before 1.0.
