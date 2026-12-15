# castmill-agent

`castmill-agent` is the Castmill OS device agent: a single Go binary with several roles. Most of them are started by systemd; `status`, `update` and `display` are useful by hand on development images, which have a root shell over SSH. Release images for Intel PCs and the Raspberry Pi have no shell.

```text
castmill-agent <command> [options]
```

## Commands

| Command | Run by | Purpose |
|---|---|---|
| `run` | `castmill-agent.service` (user `agent`) | The agent daemon: the native side of the `castmillOS` bridge, player supervision, updates |
| `health` | `castmill-health.service` (root) | Post-boot health check: commits a trial slot or rolls it back |
| `health --report-only` | `castmill-health-report.timer` | Periodic check that never changes slots or reboots |
| `provision` | `castmill-provision.service` (root) | Applies [`castmill.conf`](../setup/castmill-conf.md) from the boot partition |
| `identity` | `castmill-identity.service` (root) | The device identity service ([ADR-0016](../adr/0016-persistent-device-identity.md)): holds the identity root, derives the keys and signs for the agent over `/run/castmill-identity/socket` |
| `provision-usb DEVICE` | `castmill-usb-provision@.service`, started by udev for each partition of a USB stick | Applies `castmill.conf` from a USB stick, only while the device is offline ([Wi-Fi on site](../setup/wifi.md)) |
| `firewall-proxy` | `castmill-firewall-proxy.service` (root) | Opens the [firewall](../operate/network.md) for the proxy of `castmill.conf` |
| `firewall-onlink` | `castmill-firewall-onlink.service` and its timer (root) | Tells the firewall which networks the device is attached to, so it treats them as the local network |
| `update [--now] URL VERSION` | you | Requests an OS update from a RAUC bundle URL. See [Updates](../operate/updates.md). |
| `session-config weston [LAYOUT]\|players` | the display session, `castmill-outputs` | Writes the compositor configuration (and records its layout in the file `LAYOUT`); lists the players to run |
| `display OUTPUT on\|off` | you (root) | Switches a display over HDMI-CEC or DDC/CI, to check a display model. The [device schedule](../operate/device-schedule.md) does this by itself |
| `display wall GRID OUTPUT... [--bezel H,V]`, `display wall clear` | you (root) | Combines outputs into a [video wall](../operate/video-walls.md), or removes the walls |
| `verity open NAME DEVICE ROOT_HASH SALT DATA_BLOCKS`, `verity close NAME` | nothing yet | Opens or closes a dm-verity device. Part of the dm-verity work ([ADR-0011](../adr/0011-dm-verity.md)); the images don't use dm-verity yet |
| `status` | you | Prints the agent state as JSON |
| `version` | you | Prints the agent version |

## Options

| Option | Effect |
|---|---|
| `--config FILE` | Agent configuration (default `/etc/castmill/agent.toml`) |
| `-v` | Debug logging |
| `--now` | `update`: activate as soon as it's installed, ignoring the maintenance window |
| `--report-only` | `health`: report only, never mark slots or reboot |

The options above go right after the command, before its arguments: `castmill-agent update --now URL VERSION`. An option after the arguments is ignored. The exception is `display wall --bezel H,V`, which goes after the grid and the outputs: `castmill-agent display wall 2x2 HDMI-A-1 HDMI-A-2 HDMI-A-3 HDMI-A-4 --bezel 40,40`.

## `status`

```sh
castmill-agent status
```

Prints the runtime state (under `agent`, or `not running` when the daemon isn't), the update state (`update`), the device identity (`identity`), the video walls (`walls`) and the last health check (`health`). The most useful fields:

| Field | Meaning |
|---|---|
| `agent.agent_version`, `agent.device_name` | Version and device name |
| `agent.backend_url`, `agent.backend_ok`, `agent.backend_error` | The Castmill server, when it last answered, and the last error |
| `agent.time_trusted` | Whether the clock has been set from NTP or HTTPS |
| `agent.outputs` | Each output: connected, player attached, time of the last rendered frame, and `gpu`: `rendering` (`hardware` or `software`), the GL `renderer` and `video_decode`, the formats decoded in hardware |
| `agent.display` | Each scheduled output: `power` (`on`/`off`), when it last changed, the `method` used (`cec`, `ddc` or `none`) and the last `error`. See [Device schedule](../operate/device-schedule.md) |
| `identity.pc_id` | The PC's identity, kept by the identity service. Not used for pairing yet: outputs still pair with the device ID in `/data/castmill/state/machine-id`, and `identity.pc_id_mismatch` says when the two differ |
| `identity.id_source`, `identity.id_source_error` | Where the identity comes from: `efi` (an EFI variable), `otp` (the Raspberry Pi's OTP memory), `data` (only `/data`: a reinstall loses it), `efi_recreated` (the EFI variable came from another PC: a new identity), `otp_damaged` (a write to OTP failed: `/data` for good); and why a store couldn't be used. When `castmill-identity.service` doesn't answer, `identity` is the error |
| `identity.outputs` | Each output's connector, `port_key` (the port plus a length-delimited encoding of its card's sysfs device path; for example, Intel `DP-DDI-B@10-pci0000:00.12-0000:00:02.0`) and `edid` (a hash of the display's EDID). A key is unchanged by another card merely appearing or disappearing if this card's sysfs path and port mapping stay the same. The path can vary across boots or topology changes (for example USB bus numbers and `virtio0` names); missing paths, unsupported label characters, or keys longer than 128 bytes produce an empty key. |
| `walls` | The [video walls](../operate/video-walls.md) the display session runs (`in_use`) and the ones it ignored, with the reason (`errors`). Only when walls are set |
| `update.state` | See [update states](../operate/updates.md#update-states) |
| `update.version`, `update.from_version`, `update.last_error` | The update and its outcome |
| `update.rejected` | Versions that were rolled back; they aren't installed again |
| `health` | The result of the last health check, check by check |

## Files

| Path | Contents |
|---|---|
| `/etc/castmill/agent.toml` | Agent configuration, part of the image |
| `/run/castmill-agent/player.sock` | Socket between the kiosk shells and the agent ([protocol](../castmill-integration.md#agent-socket)) |
| `/run/castmill-agent/state.json` | Runtime state (memory only) |
| `/run/castmill-identity/socket` | Socket of the identity service, for root and the agent (group `castmill-id`) |
| `/data/castmill/identity/` | The identity root's copy on `/data` (`root`; `root-dev` on development images), readable by root only |
| `/run/castmill-session/layout.json` | Layout the display session started with: which player shows which outputs (video walls) |
| `/data/castmill/state/` | Persistent state: device ID, update state, requested update, device schedule (`display-schedule.json`), the revision of the layout from Castmill (`display-revisions.json`) and a layout on trial (`display-trial.json`) |
| `/data/castmill/config/` | Provisioning results and per-device configuration; `agent/display.json`: output modes and video walls, from Castmill or from `display wall` |

The source is in [`agent/`](https://github.com/castmill/castmill-os/tree/main/agent).
