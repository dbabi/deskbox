#!/usr/bin/env python3
"""Draws Dex, the deskbox mascot, and writes every mascot file from code (stdlib only).

Run from the repo root: python3 -I mascot/build.py
The 32 grid master is drawn here, not hand-edited: shapes in, grid JSON out, then tools/px.py renders it.
"""
import json, os, sys
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "tools"))
import px  # noqa: E402

M = os.path.dirname(os.path.abspath(__file__))
PALETTE = {
    "o": "#1f2335",  # Ink: outline, cable
    "h": "#fff7e6",  # Highlight: lit edges, glints
    "b": "#f2e4c4",  # Body: front face
    "B": "#d8c39a",  # Body shade: right column, stand
    "s": "#ad966b",  # Shade: side face, vents, feet underside
    "k": "#163a40",  # Screen: the dark glass
    "c": "#35d0b4",  # Glow: the face on the screen
    "C": "#a8f7e8",  # Glint: screen corner glint, bright glow
    "p": "#ff8fa8",  # Blush
    "g": "#ffcb4a",  # Gold: the unplugged plug
    "G": "#d9902c",  # Gold shade
    "m": "#7cf5a0",  # Power LED
    ".": "transparent",
}


class Canvas:
    def __init__(self, w, h):
        self.w, self.h = w, h
        self.g = [["."] * w for _ in range(h)]

    def px(self, x, y, c):
        if 0 <= x < self.w and 0 <= y < self.h:
            self.g[y][x] = c

    def rect(self, x0, y0, x1, y1, c):
        for y in range(y0, y1 + 1):
            for x in range(x0, x1 + 1):
                self.px(x, y, c)

    def box(self, x0, y0, x1, y1, fill, line="o", round_=True):
        """Filled rectangle with a 1 px outline; round_ cuts the four corner pixels."""
        self.rect(x0, y0, x1, y1, line)
        self.rect(x0 + 1, y0 + 1, x1 - 1, y1 - 1, fill)
        if round_:
            for x, y in ((x0, y0), (x1, y0), (x0, y1), (x1, y1)):
                self.px(x, y, ".")
            for x, y in ((x0 + 1, y0 + 1), (x1 - 1, y0 + 1), (x0 + 1, y1 - 1), (x1 - 1, y1 - 1)):
                self.px(x, y, line)

    def blit(self, other, ox, oy):
        for y, row in enumerate(other.g):
            for x, c in enumerate(row):
                if c != ".":
                    self.px(ox + x, oy + y, c)

    def rows(self):
        return ["".join(r) for r in self.g]


def body(screen=True, led="m"):
    """Dex without a face: a little CRT with a stand, feet, and its network cable unplugged."""
    c = Canvas(32, 32)
    # side face (depth), behind the front, offset right
    c.box(7, 2, 27, 21, "s")
    # front face
    c.box(4, 3, 25, 22, "b")
    c.rect(6, 4, 23, 4, "h")       # lit top edge
    c.rect(5, 5, 5, 20, "h")       # lit left edge
    c.rect(24, 5, 24, 21, "B")     # shaded right column
    c.rect(6, 21, 23, 21, "B")     # shaded bottom row
    # screen bezel and glass
    c.box(7, 6, 22, 16, "k")
    if screen:
        c.px(8, 7, "C"); c.px(9, 7, "C"); c.px(8, 8, "C")  # glint, top left corner of the glass
    # chin: vents and the power LED
    for x in (8, 10, 12):
        c.px(x, 18, "s"); c.px(x, 19, "s")
    c.px(20, 18, "o"); c.px(21, 18, "o"); c.px(20, 19, "o"); c.px(21, 19, "o")
    c.px(20, 18, led)
    c.px(21, 19, led if led != "m" else "C")
    c.rect(20, 18, 21, 19, led)
    # neck and base
    c.box(12, 22, 17, 24, "B", round_=False)
    c.box(9, 24, 20, 26, "B")
    c.rect(10, 25, 19, 25, "B")
    c.rect(11, 25, 12, 25, "b")
    # feet
    c.box(8, 26, 12, 28, "s")
    c.box(17, 26, 21, 28, "s")
    c.rect(9, 27, 10, 27, "B"); c.rect(18, 27, 19, 27, "B")
    # the network cable, out of the back and unplugged: no network in the box
    for x, y in ((26, 22), (27, 23), (27, 24), (27, 25), (28, 26)):
        c.px(x, y, "o")
    c.box(27, 26, 30, 29, "g", round_=False)
    c.rect(29, 27, 29, 28, "G")
    c.px(28, 27, "h")
    c.px(28, 30, "o"); c.px(30, 30, "o")  # prongs, touching nothing
    return c


def face(c, kind):
    """Draws the face on the screen (glass is x 8..21, y 7..15)."""
    g = "c"
    if kind in ("happy", "idle"):
        c.rect(11, 9, 11, 11, g); c.rect(18, 9, 18, 11, g)               # eyes
        for x, y in ((12, 13), (13, 14), (14, 14), (15, 14), (16, 14), (17, 13)):
            c.px(x, y, g)                                                # smile
        c.px(9, 13, "p"); c.px(20, 13, "p")                              # blush
    elif kind == "blink":
        c.rect(10, 11, 12, 11, g); c.rect(17, 11, 19, 11, g)
        for x, y in ((12, 13), (13, 14), (14, 14), (15, 14), (16, 14), (17, 13)):
            c.px(x, y, g)
        c.px(9, 13, "p"); c.px(20, 13, "p")
    elif kind == "resetting":
        # a refresh arrow going round: the reset pose
        ring = [(13, 8), (14, 8), (15, 8), (16, 8), (17, 9), (18, 10), (18, 11), (18, 12), (17, 13),
                (16, 14), (15, 14), (14, 14), (13, 14), (12, 13), (11, 12), (11, 11), (11, 10)]
        for x, y in ring:
            c.px(x, y, g)
        for x, y in ((11, 7), (11, 8), (11, 9), (12, 8)):               # arrow head, pointing along the ring
            c.px(x, y, "C")
    elif kind == "blocked":
        # brows down, a firm mouth, and a no-entry sign: the egress pose
        c.px(10, 9, g); c.px(11, 10, g); c.px(12, 10, g)
        c.px(19, 9, g); c.px(18, 10, g); c.px(17, 10, g)
        c.rect(11, 11, 11, 12, g); c.rect(18, 11, 18, 12, g)
        c.rect(12, 14, 17, 14, g)
    elif kind == "sleeping":
        c.rect(10, 12, 12, 12, "s"); c.rect(15, 12, 17, 12, "s")          # shut eyes
        c.rect(12, 14, 15, 14, "s")
        for x, y in ((18, 7), (19, 7), (20, 7), (21, 7), (20, 8), (19, 9), (18, 10), (19, 10), (20, 10), (21, 10)):
            c.px(x, y, "s")                                              # Z
    else:
        raise SystemExit(f"unknown face {kind}")


def dex(kind):
    asleep = kind == "sleeping"
    c = body(screen=not asleep, led="s" if asleep else "m")
    face(c, kind)
    if kind == "blocked":
        # a small no-entry sign held up beside it
        sign = Canvas(7, 7)
        sign.box(0, 0, 6, 6, "p")
        sign.rect(2, 3, 4, 3, "h")
        c.blit(sign, 1, 14)
    return c


# 5x7 lowercase for the wordmark, 3x5 caps for the tagline. "#" is ink.
BIG = {
    "d": ["....#", "....#", ".####", "#...#", "#...#", "#...#", ".####"],
    "e": [".....", ".....", ".###.", "#...#", "#####", "#....", ".####"],
    "s": [".....", ".....", ".####", "#....", ".###.", "....#", "####."],
    "k": ["#....", "#....", "#..#.", "#.#..", "##...", "#.#..", "#..#."],
    "b": ["#....", "#....", "####.", "#...#", "#...#", "#...#", "####."],
    "o": [".....", ".....", ".###.", "#...#", "#...#", "#...#", ".###."],
    "x": [".....", ".....", "#...#", ".#.#.", "..#..", ".#.#.", "#...#"],
}
SMALL = {
    "A": [".#.", "#.#", "###", "#.#", "#.#"], "B": ["##.", "#.#", "##.", "#.#", "##."],
    "C": [".##", "#..", "#..", "#..", ".##"], "D": ["##.", "#.#", "#.#", "#.#", "##."],
    "E": ["###", "#..", "##.", "#..", "###"], "F": ["###", "#..", "##.", "#..", "#.."],
    "G": [".##", "#..", "#.#", "#.#", ".##"], "I": ["###", ".#.", ".#.", ".#.", "###"],
    "K": ["#.#", "#.#", "##.", "#.#", "#.#"], "L": ["#..", "#..", "#..", "#..", "###"],
    "M": ["#...#", "##.##", "#.#.#", "#...#", "#...#"], "N": ["#..#", "##.#", "#.##", "#..#", "#..#"],
    "O": [".#.", "#.#", "#.#", "#.#", ".#."], "P": ["##.", "#.#", "##.", "#..", "#.."],
    "R": ["##.", "#.#", "##.", "#.#", "#.#"], "S": [".##", "#..", ".#.", "..#", "##."],
    "T": ["###", ".#.", ".#.", ".#.", ".#."], "U": ["#.#", "#.#", "#.#", "#.#", "###"],
    "W": ["#...#", "#...#", "#.#.#", "##.##", "#...#"], "H": ["#.#", "#.#", "###", "#.#", "#.#"],
    "Y": ["#.#", "#.#", ".#.", ".#.", ".#."], "X": ["#.#", "#.#", ".#.", "#.#", "#.#"],
    "0": ["###", "#.#", "#.#", "#.#", "###"], "2": ["##.", "..#", ".#.", "#..", "###"],
    "4": ["#.#", "#.#", "###", "..#", "..#"],
    "-": ["...", "...", "###", "...", "..."], " ": ["...", "...", "...", "...", "..."],
}


def text(c, s, x, y, font, color, scale=1, gap=1):
    for ch in s:
        glyph = font[ch]
        for gy, row in enumerate(glyph):
            for gx, v in enumerate(row):
                if v == "#":
                    c.rect(x + gx * scale, y + gy * scale, x + gx * scale + scale - 1, y + gy * scale + scale - 1, color)
        x += (len(glyph[0]) + gap) * scale
    return x


def wordmark(c, x, y, scale=2):
    text(c, "deskbox", x + 1, y + 1, BIG, "B", scale)  # drop shadow
    return text(c, "deskbox", x, y, BIG, "k", scale)


def card(w, h, rounded):
    c = Canvas(w, h)
    c.rect(0, 0, w - 1, h - 1, "h")
    if rounded:
        for x, y in ((0, 0), (1, 0), (0, 1), (w - 1, 0), (w - 2, 0), (w - 1, 1),
                     (0, h - 1), (1, h - 1), (0, h - 2), (w - 1, h - 1), (w - 2, h - 1), (w - 1, h - 2)):
            c.px(x, y, ".")
    return c


def banner():
    c = card(160, 40, rounded=True)
    c.blit(dex("happy"), 3, 4)
    end = wordmark(c, 40, 5)
    assert end <= 156, end
    assert text(c, "DISPOSABLE DESKTOPS", 41, 23, SMALL, "s") <= 156
    assert text(c, "FOR COMPUTER-USE AGENTS", 41, 30, SMALL, "s") <= 156
    return c


def social():
    c = card(160, 80, rounded=False)
    c.rect(0, 0, 159, 1, "B"); c.rect(0, 78, 159, 79, "B"); c.rect(0, 0, 1, 79, "B"); c.rect(158, 0, 159, 79, "B")
    big = dex("happy")
    for y, row in enumerate(big.g):  # the mascot at 2x
        for x, ch in enumerate(row):
            if ch != ".":
                c.rect(5 + 2 * x, 8 + 2 * y, 6 + 2 * x, 9 + 2 * y, ch)
    lines = [("DISPOSABLE DESKTOPS", 37, "s"), ("FOR AI AGENTS", 44, "s"),
             ("EGRESS ALLOWLIST", 55, "c"), ("NO KEYS IN THE BOX", 62, "c"), ("RESET IN 240 MS", 69, "c")]
    end = wordmark(c, 72, 16)
    assert end <= 156, end
    for t, y, col in lines:
        assert text(c, t, 73, y, SMALL, col) <= 156, t
    return c


def favicon16():
    c = Canvas(16, 16)
    c.box(1, 1, 14, 11, "b")
    c.rect(2, 2, 13, 2, "h")
    c.rect(13, 3, 13, 10, "B")
    c.box(3, 3, 12, 8, "k", round_=False)
    c.rect(5, 5, 5, 6, "c"); c.rect(10, 5, 10, 6, "c")
    c.rect(6, 7, 9, 7, "c")
    c.px(11, 10, "m")
    c.box(5, 11, 10, 13, "B", round_=False)
    c.rect(4, 13, 6, 14, "o"); c.rect(9, 13, 11, 14, "o")
    c.px(5, 13, "s"); c.px(10, 13, "s")
    return c


def write(name, canvas_or_rows, scale=16, frames=None, ms=None):
    spec = {"palette": PALETTE}
    if frames:
        spec["frames"], spec["ms"] = frames, ms
    else:
        spec["rows"] = canvas_or_rows.rows() if isinstance(canvas_or_rows, Canvas) else canvas_or_rows
    path = os.path.join(M, name)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    json.dump(spec, open(path + ".json", "w"), indent=1)
    pal = spec["palette"]
    fr = frames or [spec["rows"]]
    px.png(path + ".png", pal, fr[0], scale)
    for i, f in enumerate(fr[1:], 1):
        px.png(f"{path}-f{i}.png", pal, f, scale)
    px.svg(path + ".svg", pal, fr, ms or 400)
    return spec


def sheet(poses, gap=2, scale=8):
    """Review aid: the poses in a row on a light background."""
    grids = [dex(p).rows() for p in poses]
    w = len(grids) * (32 + gap) + gap
    rows = []
    for y in range(32 + 2 * gap):
        line = ""
        for gr in grids:
            line += "h" * gap + (gr[y - gap] if gap <= y < 32 + gap else "h" * 32).replace(".", "h")
        rows.append(line + "h" * gap)
    px.png(os.path.join(M, "poses/sheet.png"), PALETTE, rows, scale)


def lint(name, rows):
    """Every art pixel uses the palette, and a 1 px empty margin rings the 32 grid."""
    assert all(len(r) == len(rows[0]) for r in rows), name
    for r in rows:
        for ch in r:
            assert ch in PALETTE, f"{name}: {ch!r}"
    if len(rows) == 32:
        edge = rows[0] + rows[-1] + "".join(r[0] + r[-1] for r in rows)
        assert set(edge) == {"."}, f"{name}: art touches the edge"


if __name__ == "__main__":
    for pose in ("happy", "resetting", "blocked", "sleeping"):
        rows = dex(pose).rows()
        lint(pose, rows)
        write(f"poses/{pose}", rows)
    happy = dex("happy").rows()
    write("deskbox-mascot", happy)
    # idle loop: rest, rest, blink, rest
    frames = [dex("happy").rows(), dex("happy").rows(), dex("blink").rows(), dex("happy").rows()]
    write("anim/idle", None, frames=frames, ms=600)
    os.makedirs(os.path.join(M, "icons"), exist_ok=True)
    for size in (64, 128, 256):
        px.png(os.path.join(M, f"icons/icon-{size}.png"), PALETTE, happy, size // 32)
    px.png(os.path.join(M, "icons/favicon-32.png"), PALETTE, happy, 1)
    fav = favicon16().rows()
    lint("favicon-16", fav)
    px.png(os.path.join(M, "icons/favicon-16.png"), PALETTE, fav, 1)
    write("banner", banner(), scale=8)
    soc = social()
    write("social-preview", soc, scale=8)
    assert "." not in "".join(soc.rows()), "social preview must be opaque"
    sheet(["happy", "resetting", "blocked", "sleeping"])
    print("mascot: poses, deskbox-mascot, anim/idle, icons written")
