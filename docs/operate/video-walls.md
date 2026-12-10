# Video walls

A device can combine several of its outputs into one display: one player shows one picture across a grid of screens, for example four 1080p screens in a 2×2 grid showing a 4K video. The device's other outputs keep their own players. See [ADR-0012](../adr/0012-video-walls.md) for the design.

## Layouts

A wall is a grid of `COLUMNSxROWS`, 1 to 4 each, with at least two screens: `2x1` and `3x1` side by side, `1x2` and `1x3` stacked, `2x2`, and so on. Each screen of the wall is a different output of the device, so a device's outputs are its limit: a Raspberry Pi 5 can do `2x1` or `1x2`.

All screens of a wall need the same resolution, refresh rate and rotation, at scale 1. Modes set by hand need the same refresh rate on every screen, or none on all. A wall is at most 8192 pixels wide and high (four 1080p screens in a row, or a 2×2 grid of 4K screens, fit).

## Setting up a wall in Castmill

Walls are set up in the Castmill dashboard, on the page of a device, in its **Screens** tab ([ADR-0013](../adr/0013-video-walls-from-castmill.md)):

1. Pair one screen of the PC, as usual ([Pair with Castmill](../setup/pairing.md)).
2. Open that device's **Screens** tab. It lists every output of the PC: whether a screen is connected, its resolution, and the Castmill device on it.
3. **Identify** shows a large number on every screen of the PC for 30 seconds, so you can tell which is which.
4. Enable the video wall on the device, choose the grid, place the numbered screens in its cells, set the bezel gap, and apply.

The device you enable the wall on becomes the wall: it keeps its pairing, name and content and now has the wall's resolution. The devices on the wall's other outputs are part of the wall and show no player of their own; disabling the wall brings them back. Content for the wall should have its resolution, for example 3840×2160 for 2×2 1080p screens, or 3840×1080 (32:9) for 2×1.

- **Trial with automatic revert.** A new layout runs on trial. Every player it starts has 90 seconds to load the Castmill app; if one doesn't, the device goes back to the layout it had and reports why. A reboot during those 90 seconds also brings the last confirmed layout back. The screens go black for a few seconds when a layout is applied and when it is undone.
- **One organization per PC.** As soon as screens of one PC are registered in two organizations, Castmill doesn't change that PC's walls or identify its screens; the Screens tab only shows what the PC reports. Inside an organization, changing a layout needs permission to update devices.
- **Errors** (for example screens with different resolutions) are refused before anything changes and shown next to the grid.

Setting up a wall from the dashboard is verified on one Intel PC with four outputs, as a first use. The automatic revert, unplugging a screen of a wall, and the modes fixed for screens that are off are not verified on hardware yet.

## Setting up a wall on the device

On development images, as root over SSH, a wall can be set without Castmill. Release images for Intel PCs and the Raspberry Pi have no SSH or console, so there the dashboard is the only way.

```sh
castmill-agent display wall 2x2 HDMI-A-1 HDMI-A-2 HDMI-A-3 HDMI-A-4 --bezel 40,40
```

- The outputs fill the grid row by row, starting at the top left. The output names are those of `castmill-agent status` (`outputs`).
- `--bezel H,V` is the gap between screens, in pixels: horizontal, then vertical. Set it to the width of the screens' frames, in pixels of the screens, and lines crossing two screens stay straight. Default `0,0`.
- Outputs without a mode get the mode their displays prefer now, with its refresh rate (for example `1920x1080@60`); outputs not connected now get the same mode as the others. The wall then keeps its size whichever screens are on when the device starts. The dashboard does the same.
- The display session restarts to apply it: the screens go black for a few seconds. There is no trial: the layout stays until you change it.

The wall shows the player of its first output, and that output's Castmill device. Pair that one in Castmill; the other outputs of the wall show no player of their own.

To go back to one player per output:

```sh
castmill-agent display wall clear
```

A layout sent later from the dashboard replaces the walls set here.

## Checking a wall

The Screens tab in the dashboard shows the walls the PC runs and the errors it reports. On a development image, `castmill-agent status` lists the walls the display session runs and, under `walls.errors`, any wall that was ignored and why (for example screens with different resolutions). An ignored wall's outputs work as independent outputs.

## Behaviour

- **One player:** one decoder and one renderer for the whole wall, so every screen shows the same frame. A wall uses less memory than a player per screen.
- **A screen unplugged:** the wall keeps its layout; that part of the picture is just not shown. The player keeps running while any of the wall's screens is connected.
- **Device schedule:** the wall's schedule switches all of its screens.
- **Seams:** the screens are not refresh-locked, so fast motion can be up to one refresh apart where two screens meet.
- **Audio:** the image doesn't choose an audio output per screen or per wall. Players use the system's default sound device, which may not be the HDMI output of the wall. Sound is not verified on hardware.
