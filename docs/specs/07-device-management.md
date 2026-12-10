# 07 — Device management and remote access

> **Revised by [ADR-0008](../adr/0008-reuse-castmill-device-stack.md):** Castmill OS uses Castmill's own device app and device protocol (pincode pairing, device token, `/socket` channels, commands, telemetry). `castmill-agent` doesn't enroll or hold a connection to the backend (it only checks that the backend answers); it serves the native side of the device app through the `castmillOS` bridge and handles OS updates, health and provisioning. See [Castmill integration](../castmill-integration.md). Sections below that describe the agent's own enrollment, WebSocket and commands are superseded; screenshots, log upload and remote shell become Castmill platform features.

Status: the design for 1.0, with notes on what is built today · Related: MGT-*

## castmill-agent

A small daemon in Go (a single static binary with little memory use), separate from the player.

### Responsibilities

- **Enrollment:** show the pairing code (through the player, or a fallback screen when the player is down), get the device certificate.
- **Connection:** persistent outbound WebSocket to the Castmill backend over mutual TLS, with exponential back-off.
- **Updates:** carry out [03](03-updates.md) through RAUC D-Bus; enforce maintenance windows; report status.
- **Configuration:** network, display layout, display power schedules, time zone, proxy; applied atomically and stored under `/data`.
- **Telemetry:** CPU, memory, temperature, throttling, storage use and wear, uptime, versions, player health, dropped video frames.
- **Commands:** reboot, restart player, screenshot (per output, via `grim`), collect logs (journal ring buffer, compressed upload), factory reset (needs confirmation in the UI).
- **Remote shell** (below).

**Built today** ([implementation status](../implementation-status.md)):

- Enrollment: Castmill's device app shows the pincode and QR code. No device certificate.
- Connection: Castmill's device app holds the channel to the backend, inside the player.
- Updates: as in [03](03-updates.md); maintenance windows are fixed at 03:00–05:00 in the device's time zone.
- Configuration: Wi-Fi, proxy, time servers and time zone from `castmill.conf`, and Wi-Fi from the on-screen setup; video walls and the display power schedule from Castmill. Mode and rotation per output, the time zone and the maintenance window can't be set from Castmill.
- Telemetry: CPU, memory, temperatures, `data` usage, network, uptime, versions and the GPU report. Not collected: throttling, storage wear, dropped video frames.
- Commands from Castmill: reboot, restart the app, refresh, clear the cache, update now. **Not implemented yet:** screenshots, log collection and upload, factory reset from Castmill.
- Remote shell: not started; planned after 1.0 ([roadmap](11-roadmap.md)).

### Fallback screen

If the player can't start (for example a broken update before rollback, or failed enrollment), the agent shows a minimal native status screen: device ID, network state, pairing code, error. This means a support conversation is always possible.

> **Not implemented yet:** there is no fallback screen. The status page is part of the player. Every command from Castmill goes through the device app inside the player, so while the player is down there is no remote access, only the automatic restart and reboot chain of [05](05-reliability.md) (MGT-003 is not met yet).

## Remote shell

Not started; planned after 1.0.

- **Off by default.** Opened only when an operator with the right Castmill permission asks for it, for a single device.
- Carried over the agent's existing outbound connection (WebSocket-tunnelled PTY), so no inbound ports or VPN are needed.
- **Time-limited** (for example 30 minutes, extendable) and closes automatically.
- Every session is **audited**: who, when, and optionally a full session recording kept in Castmill.
- Runs as a restricted `support` user. Getting root needs a second confirmation step. (To be decided: whether root is allowed at all on production devices.)
- An organization can disable remote shell entirely.

## Remote view (later)

- Live view of a screen through periodic screenshots. Real-time WebRTC streaming (GStreamer `webrtcbin`) MAY come later.
- *Not implemented yet:* screenshots (no bridge method, nothing in Castmill).

## Logs

- Structured logs from agent, player and system go to the journal.
- Uploaded on request or automatically after a rollback or crash loop. *Not implemented yet:* there is no log upload, and a release image has no SSH or console login, so its logs can't be read.
- Sensitive data (tokens, Wi-Fi keys) is never logged.

## Backend counterpart (Castmill)

- Device view: OS version, slot status, health, last rollback reason, telemetry graphs.
- Fleet view: versions by channel, rollout progress, failure rates.
- Actions: reboot, screenshot, logs, shell, force update, pin version, factory reset.

*Built in Castmill today:* the device page shows the OS version, update status and progress, and the device details with the PC's outputs; an organization policy and a per-device override choose the OS version, with "update now"; reboot. The Screens tab shows a PC's outputs and sets up video walls. Not built: the fleet view by channel and rollout, and the screenshot, logs, shell and factory reset actions. See [Castmill integration](../castmill-integration.md).
