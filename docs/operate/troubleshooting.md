# Troubleshooting

## Where to look

| Where | What you get |
|---|---|
| **Console banner** | At boot: the Castmill OS version, the machine and the active slot. Include it in bug reports. |
| **Status page** | Shown on a screen while Castmill's device app can't be loaded: device name, output, version and the connection error. |
| **Castmill dashboard** | For paired screens: online state, device info, telemetry. |
| **`castmill-agent status`** | Development images, over SSH: the agent's view of the device, as JSON. |

On development images, connect with `ssh root@<device-ip>` (or `ssh -p 2222 root@localhost` for the VM). Production images have no SSH or console login.

```sh
castmill-agent status                       # outputs, backend, clock, update state
journalctl -b -u castmill-agent             # the agent
journalctl -b -u castmill-provision         # castmill.conf
journalctl -b -u castmill-health            # trial boots and rollbacks
journalctl -b -u castmill-session           # the display session (Weston)
journalctl -b -u 'castmill-player@*'        # the kiosk shells, one per output
```

## Common problems

### The screens stay black

- Check that the screen was connected and on before the device booted. Screens plugged in later should start on hotplug; if one doesn't, reboot.
- Raspberry Pi: use the official power supply. Undervoltage makes the Pi throttle or reset.
- If the console banner shows and then nothing else, the display session isn't starting: check `castmill-session` in the journal.

### The device restarts a few times, then shows a message about the display

"Castmill OS: the display can't start on this device" on a text screen means the display session failed again after 3 restarts in a row. Castmill OS stops restarting so the device stays reachable, and Castmill shows the failed session in the device's health report. The usual cause is a graphics chip the image has no driver for: Castmill OS drives Intel graphics on x86-64 PCs, not AMD or NVIDIA ([Hardware support](../specs/09-hardware-support.md)). After a fix, a restart of the device tries again.

### The status page says Castmill isn't reachable

- **Ethernet:** check the cable and that the network gives out addresses with DHCP.
- **Wi-Fi:** set it up on the status page with a USB keyboard, or with a USB stick ([Wi-Fi on site](../setup/wifi.md)). With `castmill.conf` on the boot partition, check its `ssid` and `psk`: a file with an error stays on the boot partition and isn't applied.
- **Firewalls and proxies:** the device needs outgoing HTTPS (port 443) to the Castmill server; [Network requirements](network.md) has the full list. Behind a proxy, set [`[network.proxy]`](../setup/castmill-conf.md#proxy). A proxy that inspects TLS doesn't work: the device doesn't use its CA certificate yet.
- The device checks every few seconds while Castmill can't be reached and loads it as soon as it answers, so it recovers by itself once the network is fixed.

### `castmill.conf` wasn't applied

- It must be called exactly `castmill.conf` and sit in the root of the **boot** partition.
- If it's still on the boot partition after a boot, it has an error. Check `journalctl -u castmill-provision` on a development image, or compare it with the [reference](../setup/castmill-conf.md#reference): unknown keys are rejected.

### The time is wrong

The device needs the right time for HTTPS and schedules. It uses NTP and, when NTP is blocked, the time from Castmill's HTTPS responses. Set custom NTP servers and the time zone in [`[time]`](../setup/castmill-conf.md#time). Without a time zone the device runs on UTC: the clock is right, but schedules and the maintenance window follow UTC hours.

### The screen doesn't turn off on schedule

The screen goes black at the off time, but the display stays on: the display doesn't accept HDMI-CEC or DDC/CI. Enable CEC or DDC/CI in the display's settings, then check with `castmill-agent display <output> off`. See [Device schedule](./device-schedule.md).

### Animations stutter or video plays badly

Check whether the player renders on the GPU. On a development image, `castmill-agent status` shows it for each screen under `agent.outputs.<name>.gpu`, and the agent logs a warning when a player falls back to software rendering:

```json
"gpu": { "rendering": "hardware", "renderer": "Mesa Intel(R) Graphics (ADL-N)", "video_decode": ["H.264", "HEVC", "VP9", "AV1"] }
```

- `"rendering": "software"`: the GPU isn't used, so CSS effects, animations and video all run on the CPU. Report it with the hardware model.
- A format missing from `video_decode` is decoded by the CPU. Use a format the device decodes in hardware, or a lower resolution.

### A widget shows the wrong city

Weather and other location widgets show **London, United Kingdom** until you pick a location in the widget's settings in the Castmill dashboard. The device doesn't report where it is, and the widgets don't use the location set on the device's page yet; see [Location](../castmill-integration.md#location).

### An update was rolled back

`castmill-agent status` shows `rolled_back` with the reason in `last_error` (for example `failed trial 1 of 3`), and the device keeps running the previous version. It tries that version again from the next maintenance window, and after the third failed trial not at all. A trial that only waited for Castmill or the screens ends at the first maintenance window at least 12 hours after the activation (30 hours at most). See [Updates and rollback](./updates.md).

### An update fails with a signature error

The device trusts the development key: it was installed from a release between v0.3.0-rc.2 and v0.4.0, or from an older or development image. Install it once from v0.5.0 or later. See [Devices that need a reinstall](./updates.md#devices-that-need-a-reinstall).

### Start over

A [factory reset](./factory-reset.md) erases the pairing and all settings and starts the device as new.

## Reporting a problem

Open an [issue on GitHub](https://github.com/castmill/castmill-os/issues) with:

- the version from the console banner, and the hardware
- what you did and what happened
- on development images, the output of `castmill-agent status` and the relevant `journalctl` lines
