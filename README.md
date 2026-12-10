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

> Status: **early test releases; the latest is 0.5.2, a pre-release**. Nothing here is production-ready yet. The specifications in [`docs/specs`](docs/specs) describe what we intend to build and are open for discussion; [implementation status](docs/implementation-status.md) tracks what exists today, and the [roadmap](docs/specs/11-roadmap.md) what is planned before 1.0.

## Why

For years we have run Castmill players on general-purpose operating systems such as Android, stock Linux distributions (Arch, Debian, Ubuntu), Windows and iOS. Those systems weren't designed for unattended screens running 24/7, and the same problems keep coming back:

- updates that break the player, or stop halfway and leave the device unbootable
- filesystem corruption after power cuts
- configuration drift between devices that should be identical
- screens that need a person on site to recover
- large attack surfaces and slow security patching
- video acceleration that works on one OS release and silently stops on the next

Castmill OS is an **appliance OS**: one signed image, built for a single job, which updates itself safely and repairs itself.

## Design principles

1. **Immutable and atomic.** The root filesystem is read-only and verified. Updates replace the whole system image in an inactive A/B slot and switch to it atomically. A device is always running a known, tested image.
2. **Never needs a human on site.** Health-checked boots, automatic rollback, watchdogs at every layer, and storage that survives power loss.
3. **Secure by default.** Verified boot chain, signed updates, no inbound ports, per-device identity, automatic security updates.
4. **Fast media.** Hardware-accelerated graphics and video decoding, 4K content, multiple outputs.
5. **Installs at scale.** Flash or install in minutes, then zero-touch enrollment into Castmill.
6. **Small.** Only what a signage player needs. No desktop, no package manager on the device.

These are the goals, and not all of them are built. Today the system partition is a read-only ext4 without integrity checking: dm-verity, Secure Boot and encryption of `data` are planned ([roadmap](docs/specs/11-roadmap.md)). Devices identify themselves to Castmill with the device token from pairing.

## Supported hardware (initial targets)

| Tier | Hardware | Notes |
|---|---|---|
| 1 | Intel N100/N150-class mini PCs (x86-64, UEFI) | VA-API video, several outputs, TPM 2.0 |
| 1 | Raspberry Pi 5 / Compute Module 5 | 2× 4K outputs, HEVC hardware decoding |
| 2 | Raspberry Pi 4, AMD mini PCs, Rockchip RK3588 | Later |
| dev | arm64 virtual machine (QEMU/UTM on Apple Silicon Macs) | Functional testing during development |

See [Hardware support](docs/specs/09-hardware-support.md).

What is verified on real hardware, on one Intel mini PC (Core i3-1315U, four HDMI outputs):

- the USB installer and booting from the internal disk
- Wi-Fi from the on-screen status page and from `castmill.conf` on a USB stick
- pairing with Castmill and playing content, with each output registered as its own player
- the Screens tab of the Castmill dashboard showing the PC's outputs, and creating a video wall from it (first use only)

Not verified on real hardware: an OS update from the dashboard end to end, rollback after a bad update, the egress firewall as a built image, Intel VA-API video decoding and the GPU report, display power over HDMI-CEC and DDC/CI, IPv6, an HTTP proxy, and everything on a Raspberry Pi 5. These work in the development VM or in automated tests only as far as the [implementation status](docs/implementation-status.md) says.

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
 Disk (GPT):  [ boot ] [ rootfs_a ] [ rootfs_b ] [ data ]
               ESP,     read-only    inactive     writable state, grown to
               grubenv  system       slot         the disk (encryption: planned)
```

- **Build system:** Yocto Project 6.0 "Wrynose" LTS, configured with kas; layer [`meta-castmill`](layers/meta-castmill). Dependencies are kept to the minimum the player needs (no X server, Vulkan, LLVM on the device, Rust, initramfs or package manager).
- **Updates:** signed RAUC bundles streamed over HTTPS with adaptive downloads, installed into the inactive slot in the background. The agent activates them only inside the device's maintenance window; `castmill-health` commits the new slot or the bootloader rolls back. The version a device runs is chosen in the Castmill dashboard, which shows the progress ([ADR-0010](docs/adr/0010-os-updates-from-castmill.md)). A device installed from a release image of v0.3.0-rc.2 to v0.4.0 trusts the development keyring and rejects every release bundle: reinstall it once from 0.5.0 or later.
- **Castmill integration:** each screen runs Castmill's own device app from the backend (`https://castmill.net`), which pairs with a pincode and QR code and handles content, commands and telemetry like on every other Castmill platform. The kiosk shell gives it native OS access (device ID, device info, telemetry, reboot) through the `castmillOS` bridge, served by [`castmill-agent`](agent) (Go, single binary). See [Castmill integration](docs/castmill-integration.md) and [ADR-0008](docs/adr/0008-reuse-castmill-device-stack.md).
- **Display:** Weston kiosk-shell; one Electron process per output, pinned to it by Wayland app ID, started on hotplug. Several outputs of one PC can form a video wall with one player, set up in the Screens tab of the Castmill dashboard or on the device ([Video walls](docs/operate/video-walls.md)). Castmill rotates content in the device app; an output's mode and rotation are set on the device (from Castmill: planned).
- **Provisioning:** a USB installer for x86-64 PCs; `castmill.conf` on the boot partition or a USB stick for Wi-Fi, proxy, NTP and time zone; Wi-Fi setup on the screen while the device is offline (the status page, or the device app's menu on a paired device).
- **Network:** no inbound ports. On `main`, and not in a release yet, the firewall also limits outgoing connections to the web, DNS, NTP and DHCP, and refuses everything else to the local network except a configured proxy ([Network requirements](docs/operate/network.md)).
- **Versions:** [SemVer](https://semver.org/) (`vX.Y.Z` tags); commits follow [Conventional Commits](https://www.conventionalcommits.org/) ([CONTRIBUTING](CONTRIBUTING.md#commit-messages)).
- **CI/CD:** GitHub Actions: fast checks on every pull request and every push to `main` (lint, agent and player tests, configuration), and image builds for releases and on demand. A merge to `main` with commits that change the images (`feat`, `fix`, `perf`, `build`, `revert`) is released automatically as a pre-release; a protected job re-signs its bundles with the production key after a maintainer approves ([Release signing](docs/release-signing.md)). Standard GitHub-hosted runners for now; larger runners and QEMU and hardware-lab tests are planned ([spec 10](docs/specs/10-build-release-testing.md)).

## Quick start (development)

GitHub Actions builds the images for every release, published as a [GitHub pre-release](https://github.com/castmill/castmill-os/releases), and on demand. To try the development VM image on an Apple Silicon Mac:

```sh
brew install qemu zstd gh
scripts/run-vm.sh fetch v0.5.2   # download the vm-arm64 image of a release (without a version: the newest on-demand build)
scripts/run-vm.sh run            # boot it in QEMU with hardware virtualization
```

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

Releases are automatic: `release.yml` runs on every push to `main`, and the commit types since the last release decide the next version ([CONTRIBUTING](CONTRIBUTING.md#versioning)). The tag is created when the release is published.

```sh
scripts/version.sh                           # version of the current commit, e.g. 0.5.3-dev.3.g1a2b3c4
scripts/next-version.sh                      # version the next release gets, or nothing if no release is due
```

## Documentation

**[os.castmill.com](https://os.castmill.com/)**: installation guides for the Raspberry Pi 5, Intel mini PCs and the development VM, configuration, operations, and the specifications below. The site is built from [`docs/`](docs) with VitePress (`cd docs && npm ci && npm run dev` to preview it).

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
│   ├── workflows/      # checks.yml, build.yml, release.yml, docs.yml (planned: qemu-test, nightly, cve-watch)
│   ├── CODEOWNERS
│   └── dependabot.yml
├── docs/               # documentation site (VitePress): guides, reference, specs, ADRs
│   ├── guide/, install/, setup/, operate/, reference/  # user documentation
│   ├── specs/          # specifications
│   ├── adr/            # architecture decision records
│   ├── castmill-integration.md # device app, castmillOS bridge, agent socket
│   ├── testing.md      # trying a test release
│   ├── implementation-status.md
│   ├── release-signing.md # production signing keys and the release job
│   └── development.md  # development guide
├── kas/                # build configurations: x86-64, rpi5, vm-arm64, dev overlay, layer locks
├── layers/
│   └── meta-castmill/  # distro, image, USB installer (x86-64), RAUC bundle, A/B boot,
│                       # firewall, system integration, recipes, boot logo (files/branding)
├── agent/              # castmill-agent (Go): bridge native side, updates, health, provisioning
├── player/             # Electron kiosk shell running Castmill's device app
├── scripts/
│   ├── run-vm.sh       # run the development VM on a Mac
│   ├── gen-dev-keys.sh # development signing keys
│   ├── gen-prod-keys.sh # production signing keys (offline root CA)
│   ├── version.sh      # SemVer version of the current commit
│   ├── next-version.sh # version of the next release, from the commits (release.yml)
│   ├── release-manifest.py # release manifest for Castmill's OS updates
│   ├── cve-report.sh   # CVE report from an image's SBOM
│   ├── lock-layers.py  # pin the layer versions (kas/*.lock.yml)
│   ├── test-tryboot.sh, test-verity.sh # tests of the Pi tryboot and verity helpers
│   ├── check-commits.sh # Conventional Commits + DCO check (CI)
│   └── check-go-mods.sh # Go module pins of the Yocto recipe
```

The USB installer for x86-64 PCs is part of `meta-castmill` (`recipes-castmill/castmill-installer`, `recipes-core/images/castmill-os-installer.bb`). QEMU and hardware-lab tests are planned; there is no `tests/` directory yet.

## Contributing

The project is at the prototype stage. Issues and pull requests on GitHub are very welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). Every commit follows Conventional Commits and carries a DCO sign-off (`git commit -s`). Larger decisions go in an ADR (see [`docs/adr/README.md`](docs/adr/README.md)).

Every pull request runs fast automated checks on GitHub Actions. Image builds take hours: a maintainer starts one when a change needs an image to test, after review for pull requests from forks (see [Build, release and testing](docs/specs/10-build-release-testing.md#public-repository-safety-rules)).

## License

Castmill OS uses permissive licenses so integrators and OEMs can adopt it easily ([ADR-0007](docs/adr/0007-licensing.md)):

- build metadata, layers, recipes, scripts and CI: [MIT](LICENSE)
- Castmill software running on the device (`agent/`, `player/`): [Apache-2.0](LICENSES/Apache-2.0.txt)
- documentation and specifications: [CC BY 4.0](LICENSES/CC-BY-4.0.txt)

Per-file licensing is declared in [`REUSE.toml`](REUSE.toml). Images also contain third-party packages under their own licenses. Every release publishes an SBOM (SPDX) and a CVE report for each image. The license manifest and the corresponding source of the copyleft packages are not published yet; both are planned before 1.0 ([roadmap](docs/specs/11-roadmap.md)). "Castmill™" and the Castmill logo are trademarks and aren't covered by these licenses.

Contributions are welcome under the [DCO](CONTRIBUTING.md#developer-certificate-of-origin-dco); see [CONTRIBUTING.md](CONTRIBUTING.md).
