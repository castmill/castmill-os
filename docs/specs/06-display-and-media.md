# 06 — Display, graphics and media

Status: the design for 1.0; describes what is built on `main` where it says so ([implementation status](../implementation-status.md)) · Related: MED-*, [ADR-0003](../adr/0003-electron-player-runtime.md), [ADR-0004](../adr/0004-sway-kiosk-compositor.md)

## Graphics stack

- Kernel modesetting (KMS/DRM). **No X11.**
- Mesa: `iris` (Intel Gen8+) and `crocus` (Gen4–7), `v3d`/`vc4` (Raspberry Pi). Chromium renders pages, CSS effects, animations and WebGL on the GPU through Mesa (`--enable-gpu-rasterization`, `--ignore-gpu-blocklist`); without a working GPU driver it falls back to software rendering, which is much slower.
- Wayland compositor: **Weston kiosk-shell** in a locked-down configuration ([ADR-0004](../adr/0004-sway-kiosk-compositor.md)).
- Electron runs as a native Wayland client (`--ozone-platform=wayland`).

## Multiple outputs

- One kiosk shell process per output (`castmill-player@<output>`), each with one fullscreen window. Weston kiosk-shell pins it to its output by Wayland app ID (for example `castmill-output-HDMI-A-1`).
- Per output: mode (resolution and refresh rate), rotation (0/90/180/270), scaling, and a forced mode when the EDID is unreliable.
- Modes: **independent** (different content per screen) and **spanned** (one player across a grid of outputs: a video wall, [ADR-0012](../adr/0012-video-walls.md)).
- Configuration comes from Castmill through the agent, which writes the compositor configuration and restarts the display session, without a reboot. Video walls are set up from the Screens tab of the Castmill dashboard ([ADR-0013](../adr/0013-video-walls-from-castmill.md)) or on the device (`castmill-agent display wall`).

> **Not implemented yet:** setting mode, rotation, scaling or a forced mode per output. The agent can write them into the compositor configuration, but nothing sets them: Castmill sends video walls only, and the device has no command for them. Castmill's orientation setting rotates the content with CSS in the device app. Several outputs of the Intel PC run as separate players, and video walls were created from the Screens tab on it; reverting a trial layout, unplugging a screen of a wall and pinning the refresh rate are not checked on hardware yet.

## Video decoding

### Strategy

1. **v1: Chromium's own hardware decoding inside Electron.** Supported per platform after testing (table below).
2. **Per-device content profiles.** At enrollment and after each update, the device reports its decode capabilities (MED-007). The Castmill transcoder serves the best rendition for each device.
3. **Later, if needed: native video path** (`castmill-videod`). The player hands full-zone videos to a GStreamer pipeline (VA-API on Intel, V4L2 on Pi) that draws into a Wayland surface below a transparent Electron window. Trade-off: CSS transforms, rounded corners and blending don't apply to those videos, and transitions need coordination.

### Platform matrix (not verified on hardware)

| Platform | Decode API | H.264 | HEVC | VP9 | AV1 | Notes |
|---|---|---|---|---|---|---|
| Intel N100/N150 (Gen12) | VA-API (iHD) | HW 4K | HW 4K | HW 4K | HW 4K | Chromium VA-API on Linux needs flags (`VaapiVideoDecodeLinuxGL`) and isn't officially supported. Must be verified on every Electron upgrade. |
| Raspberry Pi 5 | V4L2 stateless (HEVC only) | CPU (fine at 1080p) | HW 4K60 | CPU | CPU | The Pi 5 has no H.264 hardware decoder. A manual test showed smooth Electron playback on a Pi (model, codec and decoder still to be confirmed). |
| Raspberry Pi 4 | V4L2 (stateful H.264, stateless HEVC) | HW 1080p | HW 4K | CPU | – | Tier 2 |

These are the expected results. On the Intel PC, content plays, but whether video is decoded in hardware (the GPU report, VA-API) is not checked yet. On a Raspberry Pi 5, v0.4.0 plays content; how video is decoded there is not checked.

### Verification method (for every platform and Electron version)

- `chrome://media-internals` → `video_decoder` name (hardware: `VaapiVideoDecoder` / `V4L2VideoDecoder`; software: `FFmpegVideoDecoder`, `Dav1dVideoDecoder`).
- The kiosk shell's GPU report (`castmill-agent status` → `outputs.<name>.gpu`): `rendering` (`hardware`/`software`), the GL `renderer`, and `video_decode`, the formats Chromium's Media Capabilities API reports as power-efficient (hardware-decoded): H.264 1080p, HEVC, VP9 and AV1 at 4K. (`app.getGPUInfo()` isn't used: Electron keeps only one of the decode profiles.)
- Decoder device in use by the GPU process (`lsof /dev/video*` / `/dev/dri/renderD*`).
- CPU use and `HTMLVideoElement.getVideoPlaybackQuality().droppedVideoFrames` during a 10-minute playback.

### Recommended content profiles (initial)

| Device profile | Video renditions |
|---|---|
| `intel-gen12` | H.264 or HEVC, up to 4K60 |
| `rpi5` | HEVC up to 4K60; H.264 up to 1080p60 |
| `rpi4` | H.264 up to 1080p; HEVC up to 4K30 |

## Electron configuration

- Flags are set by the OS per platform (in a generated `electron-flags.conf`), not hard-coded in the player.
- GPU blocklist overrides only where tested.
- Telemetry: GPU feature status and per-video dropped frames reported to the agent. *Today* the GPU report (rendering and hardware-decoded formats) reaches the agent and Castmill; dropped frames are not collected.

## Audio

- PipeWire with HDMI audio output per display. Selected output configurable from Castmill.

> **Not implemented yet:** the image has no PipeWire and nothing chooses an audio output per display. Audio over HDMI is not checked on hardware.

## Display power

- HDMI-CEC for on/off/standby and input switching, where the display supports it.
- DDC/CI (VCP power mode) for monitors that don't support CEC.
- Both through the kernel interfaces (`/dev/cec*`, `/dev/i2c-*`) from `castmill-agent`, with no extra tools in the image.
- Schedules come from Castmill (the device schedule). The device keeps running while the screen is off. See [Device schedule](../operate/device-schedule.md).
- Built. The schedule is tested in the VM, which has no CEC or DDC/CI; HDMI-CEC and DDC/CI are not tried on real displays yet.
