# ADR-0013: Video walls set up from the Castmill dashboard

- Status: Proposed
- Date: 2026-12-08
- Follows: [ADR-0012](0012-video-walls.md) (walls on the device), [ADR-0010](0010-os-updates-from-castmill.md) (the same transport)

## Context

A device with several outputs can be used in two ways:

- **Independent screens:** one player per connected output, each its own Castmill device (MED-005).
- **A video wall:** some outputs combined into a grid that one player fills (MED-008, ADR-0012).

The wall exists only on the device. It is set with `castmill-agent display wall` as root, which the release images don't allow, and Castmill knows nothing about it: the wall is the Castmill device of its first output, and the devices of its other outputs go offline. Castmill also can't tell that two devices are outputs of the same PC.

Setting up a wall has to be something an operator does in the dashboard in a minute, without a keyboard on the device.

## Decision

### What the operator sees

1. They pair one screen of a PC, as today.
2. The device page has a **Screens** section: every output of the PC, whether a screen is connected, its resolution, and the Castmill device on it (or "not registered").
3. **Identify** shows a large number on every physical screen for 30 seconds.
4. They enable **Video wall** on a device, choose a grid, drag the numbered screens into its cells, set the bezel gap, and apply.
5. Within seconds the wall is live. The device they enabled it on now has the wall's resolution.

### A wall is a mode of a device

The wall stays the Castmill device of its first cell (ADR-0012). The dashboard therefore enables a wall **on a device**: that device's output becomes the first cell, and it keeps its pairing, name and content. Devices on the wall's other outputs are shown as "part of the wall of *device*" and not as offline; disabling the wall brings them back.

### Who may change a PC's layout

Every output has its own pairing and token, and a wall stops the players of the outputs it takes. Control of one screen must not give control of another one:

- Castmill groups devices by PC **inside one organization**. Devices of other organizations on the same PC are never shown, and their outputs appear as "in use".
- A layout change needs the operator's permission to manage every registered device whose output it takes or releases, not only the device the wall is enabled on.
- An output with a device of another organization, or one the operator may not manage, can't be put in a wall.
- A device's PC is the machine ID in the hardware ID it registered with (`<machine ID>-<output>`), which can't change without registering again. The `host` in a later report is not used to group: a report with another `host` than the registered one is ignored.
- A layout names the PC it is for (`host`, the machine ID), and the agent applies it only if that is its own machine ID, read from its own disk, and every output exists on the PC. A device that registered with another PC's machine ID is shown with that PC, inside its own organization, but a layout that reaches it is refused by its agent: the two machines' IDs differ.

### The device describes the PC

Each player reports the PC it runs on, on the device channel (`displays:report`, on join and when it changes):

```json
{
  "host": "1a2b3c4d5e6f…",
  "revision": 12,
  "outputs": [
    {"name": "HDMI-A-1", "connected": true, "mode": "1920x1080@60", "device": true},
    {"name": "HDMI-A-2", "connected": true, "mode": "1920x1080@60", "device": true},
    {"name": "HDMI-A-3", "connected": false}
  ],
  "walls": [{"grid": "2x1", "outputs": ["HDMI-A-1", "HDMI-A-2"], "bezel": [40, 0]}],
  "errors": []
}
```

- `host` is the PC's machine ID, the same on every output. A player's Castmill hardware ID is already `<machine ID>-<output>`: Castmill groups devices by the machine ID they registered with and matches each to its output (see "Who may change a PC's layout").
- `walls` is what the display session runs now; `errors` lists walls it refused and why (ADR-0012's rules, for example screens with different resolutions). The dashboard shows them next to the grid.
- The bridge gets `getDisplays`; the agent already has all of it (`castmill-agent status`).

### Castmill sends the layout

Castmill keeps each organization's walls on the PC and always sends the PC all of its walls: the organization's own, plus the walls the PC itself reports with outputs of other organizations. What another organization stored in Castmill is never part of it, so a device that registered with this PC's machine ID elsewhere can't change what the PC is told. The message is `displays` on the device channel, `{host, revision: 12, walls: [{grid, outputs, bezel}, …]}`, with every wall the PC should have. The dashboard changes one wall at a time, the one a device shows, and Castmill merges it into the organization's walls; the list then has only that wall changed, so a PC with two 2×1 walls keeps the other one. `{walls: []}` means no walls at all. The message goes to a device of the PC that is online; the device app passes it to the bridge (`setDisplays`). The agent:

1. refuses a layout for another `host` or with a revision that isn't new (below);
2. fixes the mode of every wall output that has none, as `display wall` does (ADR-0012): the mode its display prefers now, or the mode of the wall's other outputs if it isn't connected. The wall's size then doesn't depend on which screens are on at a later start;
3. validates the result with ADR-0012's rules and refuses an invalid layout without changing anything;
4. saves the `display.json` it has (walls and per-output settings) as the last good one, marks the new one as on trial, writes it and restarts the display session (a few seconds of black);
5. reports the result with `displays:report`.

A layout the agent refuses is answered with the reason; the device app passes it to Castmill (`displays:error` with the revision), and the dashboard shows it next to the grid.

Every output of a PC shares one `display.json`: the list replaces all of its walls.

`revision` is a number Castmill raises with every change to a PC's layout. The agent keeps the highest revision it has accepted in its own file on `/data` and ignores a message whose revision isn't higher. That number never goes down: not when a trial fails and the last good layout comes back, and not after a reboot. So a message that arrives late through another output's channel can't undo a newer change. `displays:report` carries the revision of the layout the device runs (`"revision": 12`), which after a revert is lower than the highest accepted one; the dashboard shows a change as pending until the report has it.

### Automatic revert

A wrong layout must never leave a screen nobody can reach. After a change, every player the new layout starts has 90 seconds to load the device app. The sign is local: the device app asks the bridge for `getDisplays` when it starts, registered or not, so an output that shows a registration code counts too, and no answer from Castmill is needed. If one doesn't, the agent restores the last good layout, restarts the session and reports the failure in `errors`. A layout that passes is confirmed: the trial mark is removed.

The last good layout and the trial mark are files on `/data`, written before the session restarts. If the agent restarts or the device reboots during a trial, the layout was never confirmed: the agent restores the last good one before the display session starts.

The last good layout changes only when a trial is confirmed. A newer revision that arrives during a trial replaces the layout on trial and starts the 90 seconds again; a failure still goes back to the last confirmed layout, never to another unconfirmed one.

### Identify

`identify` on the device channel (bridge `identifyDisplays`), with the outputs to mark: `{outputs: {"HDMI-A-1": 1, "HDMI-A-2": 2}}`. The agent has the players of those outputs draw their number over their content for 30 seconds, and touches no other output. On a running wall the number is drawn once per cell.

Castmill lists only outputs the operator may change under "Who may change a PC's layout": those of devices they may manage in this organization, and connected outputs without a registered device. The numbers are the ones the Screens section shows.

### Stages

| Stage | Contents |
|---|---|
| 1 | Report and grouping by PC, the Screens section, Identify, walls with bezel gap, revert |
| 2 | Rotation and mode per output from the same section (FC "Multi-output: rotation and modes set from Castmill") |
| 3 | Registering the other outputs of an already paired PC without a code each |

Stage 3 lets a paired device vouch for others, so it needs its own security design.

## Alternatives considered

- **A wall as a new Castmill device.** Cleaner in the data model, but every wall needs pairing and content set up again, and ADR-0012's device-side identity would have to change.
- **Free positions instead of a grid.** Screens of mixed sizes at any offset. The device side supports grids of equal screens only (ADR-0012), which covers the walls people build; free positions would also leave holes in the window.
- **A "Screens" entry in the device's on-screen menu** (ADR-0012's next step). It needs a keyboard or mouse at the device. It can come later on top of the same agent calls; the dashboard comes first.
- **Castmill writes `display.json` through a generic "set file" call.** No validation and no revert.

## Consequences

- **Agent:** `displays` and `set_displays` on the player socket, the kept layout and the revert timer, `identify`.
- **Kiosk shell:** bridge methods `getDisplays`, `setDisplays`, `identifyDisplays`; the number overlay.
- **Castmill (PR):** `host` on devices, `displays` / `displays:report` / `identify` on the device channel, the Screens section on the device page, "part of a wall" state for absorbed devices, `CastmillOSMachine` support.
- The `display` line with the PC's name ([castmill-integration](../castmill-integration.md), `getHardwareInfo`) stays for older Castmill servers.
- `castmill-agent display wall` stays for development and for devices without Castmill.
- **Testing:** Go tests for the revert and the report; the VM with 4 outputs for apply, refuse and revert; then the Intel mini PC with four outputs.
