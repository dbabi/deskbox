# Dex, the deskbox mascot

<p align="center">
<img src="poses/happy.png" alt="Dex, the deskbox mascot: a small beige CRT monitor with a smiling teal face and an unplugged gold plug" width="128">
<img src="poses/resetting.png" alt="Dex resetting, a refresh arrow on its screen" width="128">
<img src="poses/blocked.png" alt="Dex blocking, brows down, holding a no-entry sign" width="128">
<img src="poses/sleeping.png" alt="Dex asleep, screen dim, power light off" width="128">
</p>

## Story

Dex (short for desktop) is a small CRT monitor on two feet. Every deskbox session gets a fresh Dex, and it forgets
everything when the session resets. Its network plug hangs loose at its side, because the box has no network: Dex
only talks through the one socket deskbox hands it, and the proxy on the other end decides what gets out. Whatever an
agent does on its screen, the keys stay outside the box.

## Poses

| Pose | Use |
|---|---|
| `happy` | The default. Same pixels as `deskbox-mascot.png`. |
| `resetting` | Reset, loading, restore. A refresh arrow goes round on the screen. |
| `blocked` | Egress denials, security pages. Brows down, a no-entry sign. |
| `sleeping` | Idle and empty states, and a warm-pool sandbox waiting to be claimed. Screen dim, power light off. |

`anim/idle.svg` is a 4-frame loop (600 ms a frame) with one blink. Use a still pose next to text.

## Palette

Twelve colors and transparent. The key is the character for the color in the grid JSON files.

| Key | Hex | Use |
|---|---|---|
| `o` | `#1f2335` | Ink: the 1 px outline, the cable, the plug's prongs. |
| `h` | `#fff7e6` | Highlight: lit top and left edges, plug glint, background of the banner and social preview. |
| `b` | `#f2e4c4` | Body: the front face. |
| `B` | `#d8c39a` | Body shade: right column, bottom row, stand, wordmark shadow. |
| `s` | `#ad966b` | Shade: side face, vents, feet, the tagline, the sleeping face. |
| `k` | `#163a40` | Screen: the glass, and the wordmark. |
| `c` | `#35d0b4` | Glow: the face on the screen, feature lines on the social preview. |
| `C` | `#a8f7e8` | Glint: corner of the glass, the refresh arrowhead. |
| `p` | `#ff8fa8` | Blush, and the no-entry sign. |
| `g` | `#ffcb4a` | Gold: the plug. |
| `G` | `#d9902c` | Gold shade. |
| `m` | `#7cf5a0` | Power light, on. |

Light comes from the top-left. The outline is Ink, never pure black.

## Sizes

Every art pixel must cover a whole number of screen pixels.

| Art | Show it at | Files |
|---|---|---|
| 16 × 16 grid | 16 px | `icons/favicon-16.png` |
| 32 × 32 grid | 32 px or a multiple: 64, 128, 256, 512 | `deskbox-mascot.png`, `poses/`, `anim/`, `icons/icon-*.png`, `icons/favicon-32.png` |
| Banner, 160 × 40 grid | 640 px wide in a README; the file is 1280 × 320 (8x) | `banner.png` |
| Social preview, 160 × 80 grid | Upload as is: 1280 × 640 (8x), fully opaque | `social-preview.png` |

The 512 px PNGs go in a GitHub README at `width` 256, 128, 64 or 32. With CSS, set `image-rendering: pixelated`.
Never shrink the 32 grid below 32 px; use the 16 px favicon.

## Change Dex

Every file here comes from `build.py`, which draws Dex from shapes and renders with `tools/px.py` (copied from
agentbox's mascot tools, Apache-2.0, same owner). Python 3, standard library only. From the repo root:

```
python3 -I mascot/build.py
```

It rewrites every PNG, SVG and grid JSON in this folder and checks that each grid uses only the palette, that the
32 grid keeps a 1 px empty margin, that text fits the banner and social preview, and that the social preview is
opaque. `poses/sheet.png` puts the four poses side by side for review. CI rebuilds and fails if the result differs
from what is committed, so commit the outputs with the change to `build.py`.
