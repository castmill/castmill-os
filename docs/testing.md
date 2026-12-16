# Testing a Castmill OS release

How to try a Castmill OS test release (`v0.x`) and what to check. Releases are on the [GitHub releases page](https://github.com/castmill/castmill-os/releases); each one has the images, the x86-64 installer, RAUC update bundles, SBOMs, CVE reports and a `SHA256SUMS` file.

> Every `v0.x` release is a **pre-release for testing**. Its update bundles are signed with the production key ([Release signing](release-signing.md)), and its images only install production-signed updates.
>
> Install from **0.5.0 or later**. The images of v0.3.0-rc.2 to v0.4.0 carry the development keyring: a device installed from one of them rejects every release bundle and has to be reinstalled to get updates.

## How pairing works

Castmill OS runs Castmill's own device app ([Castmill integration](castmill-integration.md)). Every screen shows a Castmill pincode and QR code; claim it in the Castmill dashboard like any other player. Each screen of a multi-screen device is a separate Castmill device.

- **Production images** (x86-64, Raspberry Pi 5) use `https://castmill.net`.
- **The development VM image** uses `https://castmill.net` too, but can be pointed at a local Castmill backend (see the [development guide](development.md#pair-the-device-with-castmill)).

Native features on Castmill OS need the `CastmillOSMachine` support in Castmill's device app: a stable device ID, OS info and telemetry, reboot and restart from the dashboard, OS updates with progress, the outputs of each PC and video walls from the Screens tab. `castmill.net` has it. On a Castmill backend without it (an older local one, for example), devices still pair and play, but as plain web players.

## Development VM

Requirements: an Apple Silicon Mac (or arm64 Linux), `brew install qemu zstd gh`, and a clone of this repository.

```sh
gh release download v0.6.0 -R castmill/castmill-os -p '*genericarm64*' -D .vm/download
scripts/run-vm.sh run .vm/download/castmill-os-image-genericarm64.rootfs.wic.zst
```

Use the newest release instead of `v0.6.0` if there is one. The VM image of a release is a development image (root login, SSH) that trusts the production keyring, so it installs release bundles.

A QEMU window opens (the VM has two virtual screens) and the serial console stays in your terminal. You should see the Castmill OS logo in the console, then Castmill's pairing screen. `scripts/run-vm.sh reset` starts again from a fresh, unpaired device.

## Hardware (x86-64 mini PC, Raspberry Pi 5)

x86-64: write the [installer stick](install/intel-x86-64.md) and install, or write the image itself to a USB 3 stick of 8 GB or more and boot the PC from it: it runs from the stick and leaves the internal disk alone. Don't boot such a stick on a PC that already has Castmill OS installed (both disks would have the same partition IDs). Pi 5: an SD card or NVMe drive. Check the device name first:

```sh
sudo bmaptool copy castmill-os-image-<machine>.rootfs.wic.zst /dev/<disk>
```

For a root shell (`castmill-agent status`, video walls from the command line), use a [development image](development.md#development-images-for-hardware).

Wi-Fi: pick the network on the status page that an offline device shows, plug in a USB stick with a `castmill.conf`, or put a `castmill.conf` with a `[network.wifi]` section on the boot partition before the first boot (see [Wi-Fi on site](setup/wifi.md) and [spec 08](specs/08-installation-and-provisioning.md)). Ethernet works without configuration.

## Checklist

A mark means the check applies to that target, not that it has passed. What has been verified, and where, is in the [implementation status](implementation-status.md).

| Check | VM | x86-64 | Pi 5 |
|---|---|---|---|
| Boot logo in GRUB / on the console, version and slot in the banner | ✓ | ✓ | console only |
| Castmill pairing screen on every connected output | ✓ | ✓ | ✓ |
| Claim in the dashboard; content plays on each screen | ✓ | ✓ | ✓ |
| Dashboard: device info shows "Castmill OS", telemetry works* | ✓ | ✓ | ✓ |
| Dashboard: restart app and reboot device* | ✓ | ✓ | ✓ |
| Ethernet works without configuration | ✓ | ✓ | ✓ |
| Wi-Fi from `castmill.conf` on the boot partition | – | ✓ | ✓ |
| Wi-Fi from the on-screen status page and from `castmill.conf` on a USB stick, while offline | – | ✓ | ✓ |
| Unplug the network: content keeps playing, the device recovers when it's back | ✓ | ✓ | ✓ |
| Display hotplug: unplug and replug a screen | – | ✓ | ✓ |
| One pincode per physical screen, none for virtual outputs (`Writeback-N` on the Pi 5) | ✓ | ✓ | ✓ |
| Several screens switched on at once: each gets a player | ✓ | ✓ | – |
| [Video walls](operate/video-walls.md): 2×2, 2×1 next to independent screens, a cell unplugged and replugged | ✓ | ✓ | – |
| Clock without NTP (UDP 123 blocked): the device sets it from Castmill and connects | ✓ | ✓ | ✓ |
| Power cut during boot: the device comes back | ✓ | ✓ | ✓ |
| Firewall (production images since 0.6.0): content from the web plays; a server on the local network, or on a port other than 80 and 443, is refused ([network requirements](operate/network.md)) | – | ✓ | ✓ |
| Update and rollback ([development guide](development.md#test-an-update-and-a-rollback)) | ✓ | ✓ | – |
| Device identity ([ADR-0016](adr/0016-persistent-device-identity.md)): `scripts/test-identity-image.sh` passes, run as root on the device (`ssh -p 2222 root@localhost sh -s < scripts/test-identity-image.sh` on the VM) | ✓ | ✓ | ✓ |
| Dashboard: an OS update with its progress on the device page* ([Updates](operate/updates.md)) | ✓ | ✓ | – |
| Dashboard: the PC's outputs in the Screens tab; a video wall created from it* | ✓ | ✓ | – |

\* Needs `CastmillOSMachine` on the Castmill backend; `castmill.net` has it.

**Release gate for device identity.** A release that changes the identity service, its sandbox, efivarfs handling, `/dev/vcio` access or data setup isn't published until the device identity row above passes on the VM, an x86-64 PC and a Raspberry Pi 5. That includes `scripts/test-identity-image.sh` as root and a reinstall that keeps the PC's ID. CI runs the unit and fake-store tests; these on-target checks cover what they can't: systemd isolation, EFI variable and OTP permissions, and recovery.

Report problems as GitHub issues with the release version (shown in the console banner), the image, what you did and, if possible, `castmill-agent status` output (development VM: over SSH, `ssh -p 2222 root@localhost`).
