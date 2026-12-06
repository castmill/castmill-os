# Updates and rollback

Castmill OS updates the whole system at once and can always go back. An update never leaves a device half-updated or unbootable.

::: info Platforms
A/B updates work on **Intel x86-64** devices, the **virtual machine** and the **Raspberry Pi 5** (new, not yet verified on a Pi). Pis flashed with v0.1.0 need to be flashed once with a newer image first.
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
3. **Activate.** The device reboots into the new slot inside its **maintenance window**: 03:00–05:00 device-local time by default.
4. **Trial boot.** GRUB boots the new slot with a counter of three attempts; if it doesn't come up, GRUB goes back to the previous slot. The Raspberry Pi boots the new slot once (the firmware's tryboot): any reset during the trial boots the previous slot again.
5. **Health check.** Within 10 minutes `castmill-health` must see the system services running, `data` mounted, every connected screen rendering frames and Castmill reachable. Then it commits the new slot. Otherwise it marks the slot bad and the device goes back to the previous version.

A version that was rolled back isn't installed again. A network outage during the trial boot never causes a rollback, so a broken network at the site can't undo a good update.

## Reboot loops after an update

A committed version can still fail later, for example when the device restarts over and over. `castmill-health` counts the boots of a version that end within 5 minutes, and the boot it runs in. When four boots in a row ended that early, the health check of the fifth boot marks that slot bad and the device boots the other one, if that slot holds a good system. The rejected version isn't installed again.

Power cuts look the same: after four in a row within 5 minutes of a boot, the next boot goes back to the other version. A boot that lasts 5 minutes resets the count.

The count only advances when `castmill-health` runs. A committed version that fails earlier in the boot is handled by the bootloader: GRUB moves to the other slot after 3 attempts, but the Raspberry Pi's firmware keeps booting the same slot, so that Pi doesn't recover by itself ([ADR-0011](../adr/0011-dm-verity.md), decision 6).

## Who starts an update

**From Castmill.** Castmill imports the Castmill OS releases and decides which version each device runs. In the device's OS update panel you set the policy of the organization:

| Policy | What devices do |
|---|---|
| Manual (default) | Stay on their version until you choose one |
| Latest | Update to each new release; pre-releases only if you allow them |
| Fixed version | Stay on the version you pick |

A device can override the policy, including "update now", and its page shows the update status. Channels and staged rollouts come later. See [Castmill integration](../castmill-integration.md#os-updates).

**On the device.** On development images, or with support access, an update can be requested locally:

```sh
castmill-agent update https://example.com/castmill-os-bundle-genericx86-64.raucb 0.2.0
castmill-agent update https://example.com/castmill-os-bundle-genericx86-64.raucb 0.2.0 --now
castmill-agent status
```

Without `--now`, the update is installed right away and activated in the next maintenance window. With `--now`, the device reboots into it as soon as it's installed.

## Update states

`castmill-agent status` shows the state of the last update:

| State | Meaning |
|---|---|
| `idle` | No update in progress |
| `installing` | Downloading and writing the inactive slot |
| `installed` | Written; waiting for the maintenance window |
| `activating` | Rebooting into the new slot, on trial |
| `running` | The new version passed its health check and is committed |
| `rolled_back` | The new version failed; the device went back. The reason is in `last_error`. |
| `failed` | The download or the installation failed; the running system is unchanged |

## Try it

The [development guide](../development.md#test-an-update-and-a-rollback) explains how to test an update and a rollback in the virtual machine.
