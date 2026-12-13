# Castmill™ OS

```text
  \     /                       __            _ ____   ____  _____
   \ _ /       _________ ______/ /_____ ___  (_) / /  / __ \/ ___/
    (o)       / ___/ __ `/ ___/ __/ __ `__ \/ / / /  / / / /\__ \
   /| |\     / /__/ /_/ (__  ) /_/ / / / / / / / /  / /_/ /___/ /
  / | | \    \___/\__,_/____/\__/_/ /_/ /_/_/_/_/   \____//____/
   /___\
```

**An open source, immutable Linux operating system built for digital signage and the [Castmill](https://castmill.io) player.**

> Status: **pre-release, heading to 1.0.** The newest release is on the [releases page](https://github.com/castmill/castmill-os/releases). It installs and plays Castmill content on Intel mini PCs, verified on one PC so far, but it isn't ready for screens in production: OS updates, rollback and the firewall aren't verified on real hardware yet, and on a Raspberry Pi 5 only an older release (v0.4.0) has been run, to boot and play content. The [implementation status](docs/implementation-status.md) says what exists today and how far it is verified, the [roadmap](docs/specs/11-roadmap.md) what is left before 1.0, and the [specifications](docs/specs) the target.

## Why

For years we have run Castmill players on general-purpose operating systems such as Android, stock Linux distributions (Arch, Debian, Ubuntu), Windows and iOS. Those systems weren't designed for unattended screens running 24/7, and the same problems keep coming back:

- updates that break the player, or stop halfway and leave the device unbootable
- filesystem corruption after power cuts
- configuration drift between devices that should be identical
- screens that need a person on site to recover
- large attack surfaces and slow security patching
- video acceleration that works on one OS release and silently stops on the next

Castmill OS is meant to be an **appliance OS**: one image built for a single job, updated as a whole through signed bundles, and able to roll itself back.

## Design principles

These are the goals. Where a part isn't built yet, it says so.

1. **Immutable and atomic.** The system partition is read-only. Updates replace the whole root filesystem in an inactive A/B slot and switch to it atomically (on PCs the bootloader is written at install and not updated). *Planned:* integrity checking of the system with dm-verity.
2. **Never needs a human on site.** Health-checked boots and automatic rollback, the player and agent restarted by systemd, a hardware watchdog where the device has one, all writable state on one partition.
3. **Secure by default.** Signed updates, no inbound ports, and only the outgoing connections a player needs. Devices identify themselves to Castmill with the token from pairing. *To decide before 1.0:* Secure Boot, a disk key in the TPM and encryption of `data`.
4. **Fast media.** GPU rendering and hardware video decoding, several outputs per device, video walls across them.
5. **Installs at scale.** Install in minutes from a USB stick or a flashed card, configure with one file, pair with a code on screen. *Planned after 1.0:* zero-touch enrollment.
6. **Small.** Only what a signage player needs. No desktop, no package manager, no login on the release images for PCs and the Raspberry Pi.

## What a device does today

How far each item is verified varies. On real hardware, pairing, playback, Wi-Fi setup, one player per output and video walls are verified on one Intel PC; OS updates, screen power control and the firewall aren't verified on hardware yet ([Hardware](#hardware)). The development VM can't test screen power and doesn't apply the local-network rules. The [implementation status](docs/implementation-status.md) gives the level for each feature.

- Plays Castmill content: each screen runs Castmill's own device app from castmill.net, paired with a pincode or QR code, so you need a Castmill account ([pairing](docs/setup/pairing.md)). On the production images for PCs and the Raspberry Pi the Castmill server is built in and can't be changed, so using your own Castmill server needs your own images (the development VM image accepts another server in `castmill.conf`).
- One player per output, or one player across several outputs as a **video wall**, set up in the Screens tab of the Castmill dashboard ([video walls](docs/operate/video-walls.md)).
- **OS updates chosen in the Castmill dashboard**, with progress on the device page; installed in the background and activated in the maintenance window, or at once with "Update now" ([updates](docs/operate/updates.md)).
- Reports its hardware, outputs and health to Castmill; reboots and restarts from the dashboard.
- Turns screens off and on with the device schedule, over HDMI-CEC or DDC/CI ([device schedule](docs/operate/device-schedule.md)).
- Wi-Fi, proxy, NTP and time zone from a `castmill.conf` file, and Wi-Fi set up on the screen while offline ([castmill.conf](docs/setup/castmill-conf.md), [Wi-Fi](docs/setup/wifi.md)).
- Since 0.6.0, a firewall that lets out only the web (ports 80 and 443), DNS, NTP, DHCP, ping and a configured proxy, and nothing to the local network except DNS, NTP, DHCP and that proxy. Content served from a machine on the venue's network doesn't load ([network requirements](docs/operate/network.md)).
- Factory reset from a file on the boot partition ([factory reset](docs/operate/factory-reset.md)).

Known limits that matter today: updates are activated between 03:00 and 05:00 device time, and the time zone can only be set in `castmill.conf`, so without it the device runs on UTC; neither can be set from Castmill. Secure Boot must be off. An output's resolution and rotation can't be set (Castmill rotates the content). Wi-Fi is open or WPA-PSK with DHCP, with no WPA-Enterprise and no static address. A proxy that inspects TLS doesn't work, and up to 0.6.0 updates don't go through a proxy. Logs and screenshots can't be fetched from a release device, and there is no remote factory reset. Each is in the [roadmap](docs/specs/11-roadmap.md).

## Hardware

| Hardware | Status |
|---|---|
| Intel mini PCs (x86-64, UEFI; reference: N100/N150/N200 and Core i3/i5 12th gen and newer). 4 GB RAM (8 GB for three screens), 32 GB internal disk, Secure Boot off; Wi-Fi only with Intel and some Realtek PCIe cards, otherwise Ethernet ([what you need](docs/install/intel-x86-64.md#what-you-need)) | Verified on one Core i3-1315U PC with four HDMI outputs, see below |
| Raspberry Pi 5 | Images are built and released; v0.4.0 boots and plays content on a Pi 5. Updates and hardware video decoding are not verified |
| arm64 virtual machine (QEMU on an Apple Silicon Mac, or arm64 Linux with KVM) | Development and functional tests; no hardware video decoding |
| Raspberry Pi 4, AMD mini PCs, Rockchip RK3588 | Later |

Verified on the Intel PC: the USB installer and booting from the internal disk, Wi-Fi from the status page and from `castmill.conf` on a USB stick, pairing and playing content with each output as its own player, and creating a video wall from the dashboard (not yet checked: undoing a wall that doesn't look right, unplugging a screen from a wall, and keeping each screen's refresh rate in a wall).

Not verified on real hardware yet: an OS update from the dashboard end to end, rollback after a bad update, a power cut during an update, the hardware watchdog, the firewall, Intel VA-API decoding and the GPU report, display power over HDMI-CEC and DDC/CI, IPv6, an HTTP proxy, and on a Raspberry Pi everything but booting and playing content (v0.4.0). See [Hardware support](docs/specs/09-hardware-support.md) and the [implementation status](docs/implementation-status.md).

## Architecture at a glance

```
┌───────────────────────────────────────────────────────────────────┐
│ castmill-player@<output>          castmill-agent  (+ health check) │
│ kiosk shell, one per screen,      native side of the device app ·  │
│ runs Castmill's device app        A/B updates · provisioning       │
├───────────────────────────────────────────────────────────────────┤
│ Weston kiosk-shell (Wayland) · Mesa / KMS                          │
├───────────────────────────────────────────────────────────────────┤
│ systemd · NetworkManager · RAUC · nftables · journald · zram       │
├───────────────────────────────────────────────────────────────────┤
│ Linux kernel · read-only rootfs (dm-verity: planned)               │
├───────────────────────────────────────────────────────────────────┤
│ GRUB A/B with boot counting (UEFI) · Pi firmware tryboot A/B       │
│ Secure Boot / Pi signed boot: planned                              │
└───────────────────────────────────────────────────────────────────┘
 Disk (GPT, UEFI):  [ boot ] [ rootfs_a ] [ rootfs_b ] [ data ]
                     ESP,     read-only    inactive     writable state, grown to
                     grubenv  system       slot         the disk (encryption: to decide)
```

On the Raspberry Pi 5 the disk has a small boot partition that selects the slot, one boot partition per slot (`boot_a`, `boot_b`), then the same `rootfs_a`, `rootfs_b` and `data`.

- **Build system:** Yocto Project 6.0 "Wrynose" LTS, configured with kas; layer [`meta-castmill`](layers/meta-castmill). Dependencies are kept to the minimum the player needs (no X server, Vulkan, LLVM on the device, Rust, initramfs or package manager).
- **Updates:** signed RAUC bundles downloaded over HTTPS and installed into the inactive slot in the background. The version a device runs is chosen in the Castmill dashboard, which shows the progress ([ADR-0010](docs/adr/0010-os-updates-from-castmill.md)). The agent activates a new version in the device's maintenance window once its clock is trusted, or at once, whatever the clock, when "Update now" is chosen. On the first boot of the new slot `castmill-health` commits it, or the bootloader goes back to the previous one. A device installed from a release image of v0.3.0-rc.2 to v0.4.0 rejects release bundles: [reinstall it once](docs/operate/updates.md#devices-that-need-a-reinstall) from 0.5.0 or later.
- **Castmill integration:** each screen runs Castmill's own device app from the backend (`https://castmill.net`), which pairs with a pincode and QR code and handles content, commands and telemetry like on every other Castmill platform. The kiosk shell gives it native access through the `castmillOS` bridge: device ID and hardware details, telemetry, the time zone, OS updates, Wi-Fi, the outputs and video walls, reboot and restart. Most of it is served by [`castmill-agent`](agent) (Go, single binary). See [Castmill integration](docs/castmill-integration.md) and [ADR-0008](docs/adr/0008-reuse-castmill-device-stack.md).
- **Display:** Weston kiosk-shell; one Electron process per output, pinned to it by Wayland app ID, started on hotplug. Several outputs of one PC can form a video wall with one player, set up in the Screens tab of the Castmill dashboard (on development images also with `castmill-agent display wall`; [Video walls](docs/operate/video-walls.md)). Castmill rotates content in the device app; an output's own mode and rotation can't be set yet.
- **Provisioning:** a USB installer for x86-64 PCs, a flashed card for the Pi; `castmill.conf` for Wi-Fi (open or WPA-PSK), proxy, NTP and time zone, on the boot partition (applied at every boot) or on a USB stick (applied only while the device is offline); Wi-Fi set up on the screen while offline (the status page, or the device app's menu on a paired device).
- **Network:** no inbound ports on the release images for PCs and the Raspberry Pi. Since 0.6.0 outgoing connections are limited to the web, DNS, NTP, DHCP, ping and a configured proxy, with nothing to the local network but DNS, NTP, DHCP and a configured proxy ([Network requirements](docs/operate/network.md)). Development images, the release's vm-arm64 image among them, also allow SSH and the local network.
- **Versions:** [SemVer](https://semver.org/) (`vX.Y.Z` tags); commits follow [Conventional Commits](https://www.conventionalcommits.org/) ([CONTRIBUTING](CONTRIBUTING.md#commit-messages)).
- **CI/CD:** GitHub Actions: fast checks on every pull request and every push to `main` (lint, agent and player tests, configuration, links; commit messages on pull requests), and image builds for releases and on demand. A merge to `main` with commits that change the images (`feat`, `fix`, `perf`, `build`, `revert`, or any breaking change) is released automatically; until 1.0 every release is a pre-release. A protected job re-signs its bundles with the production key after a maintainer approves ([Release signing](docs/release-signing.md)). Builds run on standard GitHub-hosted runners, or on larger runners when the repository is set up for them; QEMU and hardware-lab tests are planned ([spec 10](docs/specs/10-build-release-testing.md)).

## Try it on a mini PC

You need an Intel x86-64 mini PC with UEFI ([Hardware](#hardware)), a USB stick of 2 GB or more, and a [Castmill](https://castmill.io) account to pair the screens with.

1. In the firmware setup, disable Secure Boot and set the boot mode to UEFI only.
2. Download `castmill-os-installer-genericx86-64.img.xz` from the newest release on the [releases page](https://github.com/castmill/castmill-os/releases) and write it to the stick with Raspberry Pi Imager, balenaEtcher or Rufus.
3. Optional: for Wi-Fi, a proxy or a time zone, copy `castmill.conf.example` to `castmill.conf` on the stick's CASTMILL drive and edit it.
4. Boot the PC from the stick. After a 10-second countdown the installer **erases the internal disk**, installs Castmill OS in one to three minutes and powers off. Remove the stick.
5. Power on. Every connected screen shows a pairing code; add each one in the Castmill dashboard.

The full steps are in [Install on an Intel mini PC](docs/install/intel-x86-64.md) and [Pair with Castmill](docs/setup/pairing.md).

## Quick start (development VM)

To try the development VM image without a spare PC, on an Apple Silicon Mac (or arm64 Linux with QEMU and KVM):

```sh
brew install qemu zstd gh
gh auth login                    # run-vm.sh downloads with gh
scripts/run-vm.sh fetch v0.6.0   # the VM image of release 0.6.0; use the newest tag on the releases page
scripts/run-vm.sh run            # boot it in QEMU with hardware virtualization
```

The [quick start](docs/guide/quick-start.md) goes on from there to pairing the VM with Castmill.

Building locally (Linux):

```sh
pipx install kas
scripts/gen-dev-keys.sh                      # development signing keys (once)
kas-container build kas/vm-arm64.yml:kas/dev.yml
```

Working on the agent or the player doesn't need Yocto:

```sh
cd agent && go test ./...                    # castmill-agent, incl. end-to-end bridge tests
cd ../player && npm run check                # kiosk shell and castmillOS bridge
```

See the [development guide](docs/development.md) for pairing with a local Castmill, update and rollback tests, real hardware, local builds and limitations.

To see the version of the current commit, and the version the next release gets, run `scripts/version.sh` and `scripts/next-version.sh` ([CONTRIBUTING](CONTRIBUTING.md#versioning)).

## Documentation

**[os.castmill.com](https://os.castmill.com/)**, built from [`docs/`](docs) with VitePress (`cd docs && npm ci && npm run dev` to preview it):

- **Install:** [Intel mini PCs](docs/install/intel-x86-64.md), [Raspberry Pi 5](docs/install/raspberry-pi-5.md) (only boot and playback verified), [virtual machine](docs/install/virtual-machine.md)
- **Set up:** [pairing](docs/setup/pairing.md), [`castmill.conf`](docs/setup/castmill-conf.md), [Wi-Fi](docs/setup/wifi.md)
- **Operate:** [updates](docs/operate/updates.md), [video walls](docs/operate/video-walls.md), [device schedule](docs/operate/device-schedule.md), [network requirements](docs/operate/network.md), [factory reset](docs/operate/factory-reset.md), [troubleshooting](docs/operate/troubleshooting.md)
- **Reference:** [`castmill-agent` commands](docs/reference/agent-cli.md)

Design documents:

| Spec | Topic |
|---|---|
| [01](docs/specs/01-vision-and-requirements.md) | Vision, scope and requirements |
| [02](docs/specs/02-system-architecture.md) | System architecture |
| [03](docs/specs/03-updates.md) | Updates and rollouts |
| [04](docs/specs/04-security.md) | Security |
| [05](docs/specs/05-reliability.md) | Reliability and self-healing |
| [06](docs/specs/06-display-and-media.md) | Display, graphics and media |
| [07](docs/specs/07-device-management.md) | Device management and remote access |
| [08](docs/specs/08-installation-and-provisioning.md) | Installation and provisioning |
| [09](docs/specs/09-hardware-support.md) | Hardware support |
| [10](docs/specs/10-build-release-testing.md) | Build, release and testing |
| [11](docs/specs/11-roadmap.md) | Roadmap |
| [Castmill integration](docs/castmill-integration.md) | How devices use Castmill's device app; the `castmillOS` bridge |
| [Status](docs/implementation-status.md) | What is implemented, per requirement |
| [Testing](docs/testing.md) | Trying a test release: VM, hardware, checklist |

Architecture decisions are recorded in [`docs/adr`](docs/adr). Day-to-day development is described in the [development guide](docs/development.md).

## Repository layout

```
castmill-os/
├── README.md
├── CONTRIBUTING.md     # commit conventions, DCO, licensing of contributions
├── LICENSE, LICENSES/, REUSE.toml
├── .github/
│   ├── workflows/      # checks.yml, build.yml, release.yml, docs.yml (planned: qemu-test, nightly, cve-watch, bump-deps)
│   ├── actionlint.yaml
│   ├── CODEOWNERS
│   └── dependabot.yml
├── docs/               # documentation site (VitePress): guides, reference, specs, ADRs
│   ├── .vitepress/, public/, index.md, package.json   # the site itself
│   ├── guide/, install/, setup/, operate/, reference/  # user documentation
│   ├── specs/          # specifications
│   ├── adr/            # architecture decision records
│   ├── castmill-integration.md # device app, castmillOS bridge, agent socket
│   ├── testing.md      # trying a test release
│   ├── implementation-status.md
│   ├── release-signing.md # production signing keys and the release job
│   └── development.md  # development guide
├── kas/                # build configurations: base, x86-64, rpi5, vm-arm64, dev overlay, layer locks
├── layers/
│   └── meta-castmill/  # distro, image, USB installer (x86-64), RAUC bundle, A/B boot,
│                       # firewall, system integration, recipes, boot logo (files/branding)
├── agent/              # castmill-agent (Go): bridge native side, updates, health, provisioning
├── player/             # Electron kiosk shell running Castmill's device app
├── scripts/
│   ├── run-vm.sh       # run the development VM (Apple Silicon Mac or arm64 Linux)
│   ├── gen-dev-keys.sh # development signing keys
│   ├── gen-prod-keys.sh # production signing keys (offline root CA)
│   ├── version.sh      # SemVer version of the current commit
│   ├── next-version.sh # version of the next release, from the commits (release.yml)
│   ├── release-manifest.py # release manifest for Castmill's OS updates
│   ├── cve-report.sh   # CVE report from an image's SBOM
│   ├── lock-layers.py  # pin the layer versions (kas/*.lock.yml)
│   ├── test-*.sh, test-*.py # tests of the tryboot and verity helpers, commit check, versioning, release manifest
│   ├── check-commits.sh # Conventional Commits + DCO check (CI)
│   └── check-go-mods.sh # Go module pins of the Yocto recipe
```

The USB installer for x86-64 PCs is part of `meta-castmill` (`recipes-castmill/castmill-installer`, `recipes-core/images/castmill-os-installer.bb`). QEMU and hardware-lab tests are planned; there is no `tests/` directory yet.

## Contributing

Issues and pull requests on GitHub are very welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). Every commit follows Conventional Commits and carries a DCO sign-off (`git commit -s`). Larger decisions go in an ADR (see [`docs/adr/README.md`](docs/adr/README.md)).

Please don't report security problems in a public issue. A security policy (`SECURITY.md`) with a private way to report them is planned before 1.0.

Every pull request runs fast automated checks on GitHub Actions. Image builds take hours: a maintainer starts one when a change needs an image to test, after review for pull requests from forks (see [Build, release and testing](docs/specs/10-build-release-testing.md#public-repository-safety-rules)).

## License

Castmill OS uses permissive licenses so integrators and OEMs can adopt it easily ([ADR-0007](docs/adr/0007-licensing.md)):

- build metadata, layers, recipes, scripts and CI: [MIT](LICENSE)
- Castmill software running on the device (`agent/`, `player/`): [Apache-2.0](LICENSES/Apache-2.0.txt)
- documentation and specifications: [CC BY 4.0](LICENSES/CC-BY-4.0.txt) (the documentation site's code and configuration: MIT)

Per-file licensing is declared in [`REUSE.toml`](REUSE.toml). Images also contain third-party packages under their own licenses. Every release publishes, for each system image, an SBOM (SPDX) and a CVE report from the release day, plus a `manifest.json` for Castmill's OS updates and `SHA256SUMS`. The installer image has no SBOM of its own. The license manifest and the corresponding source of the copyleft packages are not published yet; both are planned before 1.0 ([roadmap](docs/specs/11-roadmap.md)). "Castmill™" and the Castmill logo are trademarks and aren't covered by these licenses.

Contributions are welcome under the [DCO](CONTRIBUTING.md#developer-certificate-of-origin-dco); see [CONTRIBUTING.md](CONTRIBUTING.md).
