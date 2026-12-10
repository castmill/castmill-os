# ADR-0012: Video walls: one player across several outputs

- Status: Accepted
- Date: 2026-12-01
- Resolves: MED-008 ([spec 01](../specs/01-vision-and-requirements.md))

## Context

Today a device runs one player per connected output (MED-005): `castmill-outputs` starts `castmill-player@<output>`, whose window has the app ID `castmill-output-<output>`, and Weston's kiosk-shell shows it full screen on that output (`app-ids=` in `weston.ini`, ADR-0004). Each output is a separate Castmill device.

Some installations need the opposite: several screens of one device showing **one** picture, for example four 1080p screens in a 2×2 grid showing one 4K video. A device must also be able to combine only some of its outputs (1×2, 1×3, 2×1, 3×1, 2×2) and keep the others independent.

Weston 15 (Yocto wrynose) can't do this through configuration. kiosk-shell sizes every window to a single output, and the frontend places outputs left to right; `weston.ini` has no position setting. libweston itself can: views live in one global coordinate space, every output paints the views that overlap it, and `weston_output_move` (exported) places an output anywhere in that space.

RAM, CPU and the amount of code we maintain matter more here than covering every possible wall.

## Decision

**1. One player renders the whole wall.** A wall is the player of its first cell (top left): the same unit, app ID, profile and Castmill device as that output has today. The other cells start no player. The player's window has the size of the wall, and Weston shows each output its part of it. With one decoder, one renderer and one clock, every screen shows the same frame without any synchronization protocol, and the device runs fewer players than with independent outputs, so a wall uses less RAM, not more.

**2. A small patch to kiosk-shell.** Carried in `weston_%.bbappend`, with no new dependencies, it adds two `weston.ini` settings:

- `[output] position=x,y`: the shell moves the output there when it is created (`weston_output_move`).
- A `[span]` section (one per wall): `app-ids=` and `area=x,y,width,height`. Windows with those app IDs are made full screen over `area` instead of over their output, and they are left alone when outputs move, resize or disconnect. Their geometry doesn't depend on any output, so unplugging a screen of the wall doesn't rearrange it.

The patch touches the few places where kiosk-shell sizes and positions full-screen windows. We offer it upstream, and drop it if Weston takes it.

**3. The agent computes the layout.** `display.json` (agent configuration on `/data`) gets a `walls` list next to the per-output settings:

```json
{
  "outputs": {"HDMI-A-1": {"mode": "1920x1080@60"}},
  "walls": [{"grid": "2x2", "outputs": ["HDMI-A-1", "HDMI-A-2", "HDMI-A-3", "HDMI-A-4"], "bezel": [40, 40]}]
}
```

`grid` is columns×rows, `outputs` fills it row by row, and `bezel` is the gap between screens in pixels (horizontal, vertical). The current format, a plain map of outputs, is still read. `castmill-agent session-config weston` writes a `position` for every output: walls first, then the independent outputs to their right, so nothing overlaps. It also writes a `[span]` per wall with an area of columns × width + (columns − 1) × horizontal gap, and the same for rows. The gaps fall behind the bezels, so a line crossing two screens stays straight. `castmill-outputs` starts players only for independent outputs and for each wall's first cell, and keeps a wall's player running while any of its screens is connected.

A wall is used only if it is valid; otherwise its outputs stay independent, and the reason is logged and shown in `castmill-agent status`:

- 1 to 4 columns and rows, at least 2 cells, and every cell a different connector of this device. A device's limit is therefore its own outputs: a Pi 5 can do 1×2 or 2×1, an Intel mini PC with four outputs anything up to 2×2 or 4×1.
- No connector in two walls. Walls are checked in order, and a wall that uses a connector of an earlier valid wall is not used. `display wall` replaces the walls a new one overlaps, so this only happens when `display.json` is edited by hand.
- The same mode (resolution and refresh rate) and rotation on every cell. Mixed sizes would leave holes, and the window's frames are paced by one of its outputs.
- Scale 1 on every cell. Then a cell's size in the compositor's coordinates is its mode in pixels, with width and height swapped when rotated by 90° or 270°. Positions, the span and the bezel gaps all use that size. At other scales screens of the same mode could have different sizes, and the window's pixels would no longer match the screens'.
- At most 8192 pixels wide and high. Both Chromium and Weston's GL renderer keep the whole window in one texture, so the limit stays well inside what GPUs support; the hardware tests can raise it. Four 1080p screens in a row, or 2×2 4K screens, fit.

**4. Configured on site first.** A wall is set with `castmill-agent display wall 2x2 HDMI-A-1 HDMI-A-2 HDMI-A-3 HDMI-A-4 [--bezel 40,40]` (`display wall clear` removes it). It also fixes the mode of outputs that have none to the mode their displays prefer at that moment, so the wall's size doesn't depend on which screens are on when the session starts. Next comes a "Screens" entry in the device menu (Castmill's device app, through the bridge): while it is open every screen shows its connector name, so the installer can place them in the grid. Applying a change restarts the display session (`castmill-session-restart`, a few seconds of black). Setting walls from Castmill comes with the FC item "Multi-output: rotation and modes set from Castmill".

**5. The rest follows the first cell.** The health check counts the first cell's rendered frames for every screen of the wall. The device schedule puts all of the wall's screens in standby and wakes them all. Audio goes to the first cell's HDMI output.

## Alternatives considered

- **A player per screen, each showing its part, kept in sync.** It needs frame-accurate sync between players and runs a decoder and a renderer per screen, so it costs more RAM and CPU. Only worth it for walls built from several devices (after 1.0).
- **A separate Weston module next to kiosk-shell** (`modules=`). It could place outputs, but window sizes are set by the shell, so the two would fight over every full-screen window.
- **Our own shell, forked from kiosk-shell** (about 1,800 lines). More code to keep up to date than a patch to a few functions.
- **Weston's lua-shell.** Scriptable, but it arrives with Weston 16 (wrynose has 15) and brings a Lua interpreter.
- **cage or sway** (alternatives in ADR-0004). cage spans one window over every output but can't run independent players; sway can do both but is much larger.
- **Chromium's off-screen rendering split into one window per screen.** It copies every frame through the CPU.

## Consequences

- **Performance:** each output repaints only its own part of the window. Where the display hardware can crop a plane, libweston's DRM backend shows each part straight from the player's buffer; otherwise the GL renderer copies one screen's worth per frame. The wall's buffers take as much GPU memory as one window per screen would.
- **Seams:** outputs are not refresh-locked (no genlock), so fast motion can be up to one refresh apart where two screens meet.
- **Content:** the device app sees the wall's resolution. A 2×1 wall of 16:9 screens is 32:9, and Castmill layouts must target that. The registration screen is centered on the wall and may cross a bezel.
- **Maintenance:** the kiosk-shell patch has to be rebased on Weston upgrades until it is upstream.
- **Spec:** a new requirement, MED-008, and an FC roadmap item.
- **Testing:**
  - Go tests for validation, positions and `weston.ini`.
  - The VM with 4 outputs (`CASTMILL_VM_OUTPUTS=4`, QEMU's `virtio-gpu-pci` with `max_outputs`): 2×2, 1×3, 3×1, a wall plus an independent output, and unplugging a cell.
  - Then an Intel mini PC with four outputs, and a Pi 5 with 2×1.
