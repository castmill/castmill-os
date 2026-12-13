# Castmill integration

How a Castmill OS device works with the Castmill platform ([ADR-0008](adr/0008-reuse-castmill-device-stack.md)). Castmill OS is a Castmill platform like the Electron, Android and webOS players: Castmill's own device app does pairing, content, commands and telemetry, and Castmill OS provides the native side.

```
 Castmill backend (castmill.net)
   ▲  device app (HTTP)  ▲  /socket (Phoenix channels: pairing, commands, telemetry)
   │                     │
┌──┴─────────────────────┴──────────────────────────────┐
│ kiosk shell (Electron), one per output                 │
│   Castmill device app ── CastmillOSMachine             │
│                             │ window.castmillOS.call() │
│   preload ── main process (castmillOS bridge) ─────────┼─┐
└────────────────────────────────────────────────────────┘ │ Unix socket
┌──────────────────────────────────────────────────────────┴─┐
│ castmill-agent: machine ID, device info, telemetry, time    │
│ zone, reboot · A/B updates (RAUC) · health · provisioning   │
└─────────────────────────────────────────────────────────────┘
```

## Startup

1. `castmill-agent` writes the player URL, `<backend>/`, to `/data/castmill/config/agent/player.json` and sends it to every kiosk-shell process. The backend is `https://castmill.net` by default (`CASTMILL_BACKEND_URL`). Development images can override it with `[backend]` in `castmill.conf`.
2. Each kiosk-shell process (`castmill-player@<output>`) loads that URL: Castmill's device app.
3. The device app finds `window.castmillOS` and uses `CastmillOSMachine` instead of the browser machine.
4. The first time, it registers with Castmill: it shows a pincode and a QR code, and an operator claims the screen in the dashboard. Each output is a separate Castmill device, except in a [video wall](operate/video-walls.md), which is the device of its first output.
5. From then on the device app connects to Castmill as usual. When the backend can't be reached, the kiosk shell shows its local status page. It loads the device app again when the agent reports that Castmill answers, and tries on its own every 5 minutes (every 30 seconds while the agent reaches Castmill).

## The castmillOS bridge (version 1)

`window.castmillOS` is exposed by the kiosk shell's preload script:

```ts
interface CastmillOSBridge {
  readonly version: number; // 1; later versions stay backwards compatible
  call(method: string, ...args: unknown[]): Promise<unknown>;
}
```

The version is 1. Methods are added without changing it: a Castmill OS version that doesn't have a method answers the call with the error `unknown method`.

Every call is checked by the main process. It must come from the window's **main frame** on the **same origin as the player URL**. Plain `http` is accepted only for loopback, or for any host on development images. Other callers get an error, and preloads don't run in sub-frames, so iframes don't see the bridge at all.

| Method (`Machine`) | Arguments | Answered by | Result |
|---|---|---|---|
| `getSetting` | `key` | kiosk shell | value or `null`. Keys: `BASE_URL`, `TIMERS`, `TIMER_OFF`, `ORIENTATION` |
| `setSetting` | `key, value` | kiosk shell | stored in the output's profile on `/data` (string, ≤ 64 KiB). `TIMERS` is also sent to the agent ([Device schedule](#device-schedule)) |
| `storeCredentials` | `credentials` | kiosk shell | stored with mode 0600 in the output's profile |
| `getCredentials` | – | kiosk shell | string or `null` |
| `removeCredentials` | – | kiosk shell | – |
| `getMachineGUID` | – | agent | `<device id>-<output>`, stable until a factory reset |
| `getDeviceInfo` | – | agent + kiosk shell | `{appType: "Castmill OS", appVersion, os, hardware, environmentVersion, chromiumVersion, v8Version, nodeVersion}`; the device app adds `userAgent` |
| `getHardwareInfo` | – | agent + kiosk shell | `{cpu, memory, gpu, graphicsAcceleration: "hardware" \| "software", videoDecoding: ["H.264", …], display}`; `display` is the output, its mode and the PC it is on, for example `HDMI-A-2, 1920 × 1080, 60 Hz (2 of 4 outputs connected, castmill-os-1a2b3c4d)`; waits up to 20 s for the GPU probe. Separate from `getDeviceInfo` because Castmill servers reject device info with unknown keys: only a device app that knows these fields asks for them (Castmill's `CastmillOSMachine` merges them into its device info) |
| `setOsUpdate` | `target` | agent | The OS version Castmill wants: `{version, url, sha256, size, security, activate, override}`, or `{version: null}`. The `url` must be `https`; `activate` is `"window"` (default) or `"now"`. See [OS updates](#os-updates) |
| `getOsUpdateStatus` | – | agent | `{compatible, current_version, target_version, state, version, progress, last_error, updated}` |
| `getDisplays` | – | agent | The outputs of this PC and its video walls ([ADR-0013](adr/0013-video-walls-from-castmill.md)): `{host, revision, outputs: [{name, connected, mode, device}], walls: [{grid, outputs, bezel}], errors, trial, undone}` (`undone`: the revision of the last layout that was undone). The device app asks for it when it starts, registered or not: that confirms a layout on trial |
| `setDisplays` | `layout` | agent | The PC's video walls from Castmill: `{host, revision, walls}`. Refused for another `host`, a `revision` that isn't newer, or an invalid wall. Otherwise the display session restarts with the layout on trial; if a player it starts doesn't ask for `getDisplays` within 90 s, the last confirmed layout comes back |
| `identifyDisplays` | `outputs` | agent | `{"HDMI-A-1": 1, "HDMI-A-2": 2}`: those screens show their number for 30 s |
| `getTelemetry` | – | agent | Castmill `TelemetryData`: storage (the data partition), memory, CPU usage and load, temperatures, network, uptime |
| `getTimezone` | – | agent | IANA name, e.g. `Europe/Madrid`: the `timezone` of [`castmill.conf`](setup/castmill-conf.md), `UTC` without one |
| `reboot` | – | agent | reboots one second later |
| `restart` | – | kiosk shell | restarts this output's player |
| `clearCache` | – | kiosk shell | clears Chromium's HTTP cache |
| `getWifiStatus` | – | agent | `{available, online, current?: {ssid, signal, secure, active}, networks: [...], error?}`. `networks` (in range) only while offline. For the Wi-Fi entry of the device menu |
| `connectWifi` | `ssid, psk, hidden` | agent | joins the network (`psk` empty for open networks); refused while the device is online. Waits up to 35 s |

Not provided on purpose:
- `shutdown`: signage players stay on.
- `update`: the shell is part of the OS image.
- `updateFirmware`: OS updates go through `setOsUpdate` ([OS updates](#os-updates)).
- `setOrientation`: the device app rotates content with CSS.
- `getLocation`: see [Location](#location).

Not there yet (planned before 1.0, see the [roadmap](specs/11-roadmap.md)):
- Setting the time zone or the maintenance window from Castmill. The bridge has `getTimezone` but no setter. The agent reads windows and the security policy from `/data/castmill/config/agent/device.json`, and no bridge method, agent socket method or `castmill.conf` key writes that file, so the security policy can't be set either (the roadmap doesn't list it).
- Factory reset or unpairing from Castmill.
- Rotation and mode per output: `setDisplays` carries video walls only.
- Logs and screenshots.

Castmill's `@castmill/device` derives the device capabilities from the methods `CastmillOSMachine` implements.

Video walls use the device channel like OS updates do: Castmill sends `displays` (a layout, passed to `setDisplays`) and `identify` (passed to `identifyDisplays`), and the device app pushes `displays:report` (what `getDisplays` answers) and `displays:error` (why a layout was refused). The dashboard's Screens tab shows the outputs of each PC and creates the walls from them.

## Device schedule

Castmill's device schedule (on and off times per weekday) needs no Castmill change. `CastmillOSMachine` has no `setTimers`, so the device app uses its own timers, as on any platform without hardware timers:

1. The device app stores the schedule with `setSetting("TIMERS", …)` and blanks the screen and stops playback at the off times.
2. The kiosk shell sends every change of `TIMERS`, and the stored value whenever it connects, to the agent (`set_timers`).
3. The agent saves the schedule on `/data` and puts the display in standby at the off times and wakes it at the on times, over HDMI-CEC or DDC/CI ([Device schedule](operate/device-schedule.md)).

The agent evaluates the schedule itself, so a display whose player stopped (a TV that disconnects in standby) is still woken.

## Location

Castmill OS devices register **without a location**: `CastmillOSMachine.getLocation()` returns nothing. The browser's geolocation (`navigator.geolocation`, which Castmill's Electron player uses) doesn't work here. On Linux, Chromium resolves it through Google's location service, which needs an API key and sends data about nearby networks to Google.

Signage screens don't move, so the location is set **in the Castmill dashboard** instead:

- The device page has a **Location** card with the map picker that widget settings use. It saves the device's location (`loc_lat`, `loc_long`) in Castmill.
- Location widgets (weather and others) should default to the device's location. Today they default to London, United Kingdom, until a location is picked in the widget's settings.

This is Castmill work and needs no change to Castmill OS.

**Later: GPS.** Screens that move (buses, trains, taxis) need a live location. The agent can read it from a USB GNSS receiver or an LTE modem with GNSS (through `gpsd` or ModemManager) and report it with its telemetry. `getLocation` would then answer from it, and a live location would take precedence over the one set in the dashboard. Reporting a moving location would be opt-in per organisation. Planned for after 1.0 ([roadmap](specs/11-roadmap.md)).

## Agent socket

Between the kiosk shell and `castmill-agent`, local only: `/run/castmill-agent/player.sock`, accessible to the `castmill` group. One JSON object per line ([`agent/internal/playerlink`](../agent/internal/playerlink/playerlink.go)).

| Direction | Message |
|---|---|
| shell → agent | `{"type":"hello","output":"HDMI-A-1"}` |
| shell → agent | `{"type":"frame","output":"HDMI-A-1"}`: frame-rendered heartbeat (health check, watchdog) |
| shell → agent | `{"type":"call","id":"7","method":"telemetry"}`. Methods: `machine_id`, `device_info`, `hardware_info` (`{cpu, memory, host}`), `set_os_update`, `os_update_status`, `displays`, `set_displays` and `identify` (ADR-0013), `wifi_status` and `wifi_connect` (from the status page and the device menu; changes only while offline), `telemetry`, `timezone`, `reboot`, `set_timers` (`args: {"timers": "<TIMERS setting>"}`), `gpu_report` (`args: {"rendering": "hardware", "renderer": "…", "video_decode": ["H.264", …], "features": {…}}`, sent once the GPU process is up) |
| agent → shell | `{"type":"reply","id":"7","ok":true,"data":{…}}` or `{"type":"reply","id":"7","error":"…"}` |
| agent → shell | `{"type":"state","state":{"player_url","dev_image","os_version","device_name","online","backend_error"}}` |
| agent → shell | `{"type":"reload"}`: no frames for 30 s (recovery layer 1, spec 05) |
| agent → shell | `{"type":"identify","marks":[{"n":2,"x":1920,"y":0,"w":1920,"h":1080}]}`: numbers to draw for 30 s; `w` and `h` are 0 for the whole window, a video wall gets one mark per screen |

## OS updates

Castmill decides which Castmill OS version each device runs ([ADR-0010](adr/0010-os-updates-from-castmill.md)):

- **Releases** are imported from the GitHub releases of Castmill OS: every release has a `manifest.json` with the bundle URL, SHA-256 and size per hardware family (`compatible`).
- **Target version:** an organization chooses "latest", a fixed version or manual; a device can override it, including "update now". Castmill sends the target to the device app on the device channel (`os_update`), and the device app passes it to the agent (`setOsUpdate`).
- **On the device** the agent hands the bundle URL to RAUC, which checks the bundle's signature and installs it into the inactive slot. The agent activates it in the maintenance window, or right away for "update now", and `castmill-health` commits it or rolls it back. The agent refuses versions older than the running one unless they come from a device override.
- **Limits today:** the maintenance window is 03:00–05:00 in the device's time zone, which is UTC unless `castmill.conf` sets one; neither can be set from Castmill. A security release (`security: true`) waits for the window like any other: the agent's 24-hour security policy can't be switched on, and `manifest.json` marks no release as a security release. The agent doesn't check `sha256` and `size`; the bundle's signature is what protects the device. The window and time zone from Castmill, and the `sha256` and `size` checks, are planned before 1.0 ([roadmap](specs/11-roadmap.md)).
- **Status:** the device app reads `getOsUpdateStatus` and reports changes to Castmill (`os_update:report`), which shows them on the device page. When the committed version's slot didn't start and the device runs the previous one, the state stays `running` and `last_error` says so: "0.7.0 (slot B) didn't start; running 0.6.0 (slot A)", with `current_version` the running one. The agent installs the version again while Castmill targets it ([ADR-0015](adr/0015-damaged-grubenv-and-skipped-slots.md)).

For development, or with a Castmill backend that has no OS updates, request an update on the device (development images have a root shell):

```sh
castmill-agent update --now https://example.com/castmill-os-bundle-genericarm64.raucb 0.6.0
castmill-agent status
```

## Developing against a local Castmill

Run the Castmill backend from the [Castmill repository](https://github.com/castmill/castmill) (see its README). Point a development image at it with `castmill.conf` on the boot partition:

```toml
[backend]
url = "http://10.0.2.2:4000"   # the host as seen from the QEMU development VM
```

The kiosk shell can also run on a workstation against a local agent; see [`player/README.md`](../player/README.md).
