# Video walls

A device can combine several of its outputs into one display: one player shows one picture across a grid of screens, for example four 1080p screens in a 2×2 grid showing a 4K video. The device's other outputs keep their own players. See [ADR-0012](../adr/0012-video-walls.md) for the design.

## Layouts

A wall is a grid of `COLUMNSxROWS`, 1 to 4 each, with at least two screens: `2x1` and `3x1` side by side, `1x2` and `1x3` stacked, `2x2`, and so on. Each screen of the wall is a different output of the device, so a device's outputs are its limit: a Raspberry Pi 5 can do `2x1` or `1x2`.

All screens of a wall need the same resolution, refresh rate and rotation, at scale 1. Modes set by hand need the same refresh rate on every screen, or none on all. A wall is at most 8192 pixels wide and high (four 1080p screens in a row, or a 2×2 grid of 4K screens, fit).

## Setting up a wall

On the device, as root (SSH on development images, or the console):

```sh
castmill-agent display wall 2x2 HDMI-A-1 HDMI-A-2 HDMI-A-3 HDMI-A-4 --bezel 40,40
```

- The outputs fill the grid row by row, starting at the top left. The output names are those of `castmill-agent status` (`outputs`).
- `--bezel H,V` is the gap between screens, in pixels: horizontal, then vertical. Set it to the width of the screens' frames, in pixels of the screens, and lines crossing two screens stay straight. Default `0,0`.
- Outputs without a mode get the mode their displays prefer now, with its refresh rate (for example `1920x1080@60`); outputs not connected now get the same mode as the others. The wall then keeps its size whichever screens are on when the device starts.
- The display session restarts to apply it: the screens go black for a few seconds.

The wall shows the player of its first output, and that output's Castmill device. Pair that one in Castmill; the other outputs of the wall show no player of their own. Content for the wall should have its resolution, for example 3840×2160 for 2×2 1080p screens, or 3840×1080 (32:9) for 2×1.

To go back to one player per output:

```sh
castmill-agent display wall clear
```

## From Castmill

The device side of setting up walls from the Castmill dashboard is in place ([ADR-0013](../adr/0013-video-walls-from-castmill.md)); the dashboard's Screens section is not yet. A layout from Castmill runs on trial: if a player it starts hasn't loaded the Castmill app within 90 seconds, the device goes back to the layout it had, also after a reboot during those 90 seconds.

## Checking a wall

`castmill-agent status` lists the walls the display session runs and, under `walls.errors`, any wall that was ignored and why (for example screens with different resolutions). An ignored wall's outputs work as independent outputs.

## Behaviour

- **One player:** one decoder and one renderer for the whole wall, so every screen shows the same frame. A wall uses less memory than a player per screen.
- **A screen unplugged:** the wall keeps its layout; that part of the picture is just not shown. The player keeps running while any of the wall's screens is connected.
- **Device schedule:** the wall's schedule switches all of its screens.
- **Seams:** the screens are not refresh-locked, so fast motion can be up to one refresh apart where two screens meet.
- **Audio:** from the first output.
