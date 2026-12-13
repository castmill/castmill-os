# Updates and rollback

Castmill OS updates the whole system at once and can always go back. An update never leaves a device half-updated or unbootable.

::: info Platforms
A/B updates are built for **Intel x86-64** devices, the **virtual machine** and the **Raspberry Pi 5**. They are tested in the virtual machine. An update from the Castmill dashboard and a rollback are not verified on an Intel PC yet, and nothing is verified on a Raspberry Pi. See [Known limitations](#known-limitations).
:::

## How an update works

```text
 running slot A                      slot B (inactive)
 ─────────────                       ─────────────────
 1. download + verify signature  →   2. written in the background
                                        (content keeps playing)
 3. maintenance window: reboot   →   4. trial boot of slot B
                                     5. castmill-health checks the device
                                        ├─ healthy  → slot B committed
                                        └─ not      → back to slot A
```

1. **Download.** The agent streams a signed RAUC bundle over HTTPS. Bundles signed with other keys are rejected.
2. **Install.** RAUC writes the new system to the inactive slot while the screens keep playing. A power cut at this point does no harm: the running slot isn't touched and the new one isn't activated yet.
3. **Activate.** The device reboots into the new slot inside its **maintenance window** (03:00–05:00 device-local time by default), and only when Castmill answered in the last 10 minutes. Just before, it records what it has: network adapters, graphics cards, connected screens.
4. **Trial boot.** GRUB boots the new slot with a counter of three attempts; if it doesn't come up, GRUB goes back to the previous slot. The Raspberry Pi boots the new slot once (the firmware's tryboot): any reset during the trial boots the previous slot again.
5. **Health check.** `castmill-health` commits the new slot as soon as the system services run, `data` is mounted, every connected screen renders frames, nothing the device had before is missing and Castmill answers ([ADR-0014](../adr/0014-trial-boot-verdicts.md)):
   - **Rolled back after 10 minutes** of evidence on the device: a system service down, a screen without frames, a graphics card missing, or a network adapter missing while Castmill can't be reached.
   - **Waiting** when the only problem is that Castmill can't be reached (the internet connection, DNS, a proxy, Castmill itself) or that fewer screens are connected than before (a TV switched off at the wall). The trial commits as soon as that clears. If it never does, it ends at the start of the first maintenance window at least 12 hours after the activation, and after 30 hours at most: kept if Castmill was reached and only the screens were in doubt, rolled back otherwise.
   - `castmill-trial-guard`, a timer independent of the agent, rolls the trial back if the health check stops reporting or never starts.

A version that was rolled back is tried again from the next maintenance window, also under "Update now". After its third failed trial it isn't installed again on that device, whatever Castmill offers; only a [factory reset](./factory-reset.md) clears that.

## Reboot loops after an update

A committed version can still fail later, for example when the device restarts over and over. `castmill-health` counts the boots of a version that end within 5 minutes, and the boot it runs in. When four boots in a row ended that early, the health check of the fifth boot marks that slot bad and the device boots the other one, if that slot holds a good system. The rejected version isn't installed again.

Power cuts look the same: after four in a row within 5 minutes of a boot, the next boot goes back to the other version. A boot that lasts 5 minutes resets the count.

The count only advances when `castmill-health` runs. A committed version that fails earlier in the boot is handled by the bootloader: GRUB moves to the other slot after 3 attempts, but the Raspberry Pi's firmware keeps booting the same slot, so that Pi doesn't recover by itself ([ADR-0011](../adr/0011-dm-verity.md), decision 6).

## Who starts an update

**From Castmill.** Castmill imports the Castmill OS releases and decides which version each device runs. The device's page in the dashboard shows the running Castmill OS version and the update. There you set the policy of the organization:

| Policy | What devices do |
|---|---|
| Manual (default) | Stay on their version until you choose one |
| Latest | Update to each new release; pre-releases only if you allow them |
| Fixed version | Stay on the version you pick |

A device can override the policy, including "update now". Its page shows the state of the update and, while it downloads and installs, its progress in percent. Without "update now" the device installs at once and restarts in its maintenance window, 03:00–05:00 in its time zone, which is UTC unless [`castmill.conf`](../setup/castmill-conf.md#time) sets one. The window can't be changed from Castmill. Release channels and staged rollouts are not available ([roadmap](../specs/11-roadmap.md)). See [Castmill integration](../castmill-integration.md#os-updates).

**On the device.** On development images, which have a root shell over SSH, an update can be requested locally:

```sh
castmill-agent update https://example.com/castmill-os-bundle-genericx86-64.raucb 0.6.0
castmill-agent update --now https://example.com/castmill-os-bundle-genericx86-64.raucb 0.6.0
castmill-agent status
```

Without `--now`, the update is installed right away and activated in the next maintenance window. With `--now`, the device reboots into it as soon as it's installed. Put `--now` before the URL: after the version it is ignored.

## Update states

`castmill-agent status` shows the state of the last update:

| State | Meaning |
|---|---|
| `idle` | No update in progress |
| `installing` | Downloading and writing the inactive slot, with the progress in percent |
| `installed` | Written; waiting for the maintenance window |
| `activating` | Rebooting into the new slot, on trial |
| `running` | The new version passed its health check and is committed. If its slot later doesn't start and the previous version runs instead, `last_error` says so and the version is installed again while Castmill targets it |
| `rolled_back` | The new version failed; the device went back. The reason is in `last_error`. |
| `failed` | The download or the installation failed; the running system is unchanged |

## Devices that need a reinstall

These devices trust the development key, so they reject every update Castmill offers (the update ends as `failed` with a signature error):

- devices installed from the release images of **v0.3.0-rc.2 to v0.4.0**, which carry the development keyring by mistake;
- devices installed from older releases or from images of on-demand builds (*Run workflow* on `build.yml`, development images included).

Install them once from release **v0.5.0 or later**: with the [installer stick](../install/intel-x86-64.md) on an Intel PC, by flashing the SD card or SSD on a Pi. That erases the device, so pair its screens again. See [Release signing](../release-signing.md).

## Known limitations

- **Not verified on hardware:** an update from the dashboard on an Intel PC, a rollback, a power cut during an update, and any update on a Raspberry Pi. The update path is tested in the virtual machine.
- **Up to 0.6.0, updates don't go through a proxy.** RAUC downloads the bundle directly, so a device whose only way out is a [proxy](../setup/castmill-conf.md#proxy) can't update. Later releases use the proxy, but not a TLS-inspecting one.
- **A version that fails three trials is banned on that device** until a factory reset, also when the cause each time was outside it.
- **The maintenance window and the time zone can't be set from Castmill.**

## Try it

The [development guide](../development.md#test-an-update-and-a-rollback) explains how to test an update and a rollback in the virtual machine.
