#!/usr/bin/env python3
"""Draws a deskbox session trace as an SVG timeline (stdlib only).

    hack/trace-svg.py results/runc/trace-pool1.json -o results/runc/trace-pool1.svg
    hack/trace-svg.py trace.json --run 3          # a bench file holds every run; the default is the median one

Input is GET /v1/sessions/{id}/trace, or what `deskbox bench --trace` saves: {"label", "when", "runs": [trace...]}.
One panel per generation (the create, then each reset), one row per span. A warm sandbox booted in the pool before
the call, so its boot spans have negative offsets: the panel draws them on the left and cuts the idle time out.
"""
import argparse
import json
import math
import sys
from xml.sax.saxutils import escape, quoteattr

W, PAD, LABEL_W, VALUE_W = 960, 16, 140, 84
ROW, BAR, GAP_W = 22, 12, 32
PLOT_X0, PLOT_X1 = PAD + LABEL_W, W - PAD - VALUE_W
FONT = "system-ui, -apple-system, 'Segoe UI', sans-serif"
# The reference palette's first three categorical slots, light then dark; they validate as a set in both modes.
# Text never wears them: labels stay in the two inks, the colored mark beside a label carries identity.
LIGHT = {"surface": "#ffffff", "ink": "#191919", "ink2": "#666666", "grid": "#e7e7e7", "axis": "#c2c2c2",
         "call": "#c2c2c2", "host": "#257de0", "guest": "#f47230", "standin": "#00b894"}
DARK = {"surface": "#191919", "ink": "#efefef", "ink2": "#9c9c9c", "grid": "#303030", "axis": "#474747",
        "call": "#5c5c5c", "host": "#338ced", "guest": "#e76624", "standin": "#00a888"}
FILLS = ("surface", "ink", "ink2", "call", "host", "guest", "standin")
LEGEND = (("call", "the create or reset call"), ("host", "measured by deskboxd"),
          ("guest", "reported by the guest"), ("standin", "page request at the stand-in"))


def style():
    def rules(p):
        out = [f".{k}{{fill:{p[k]}}}" for k in FILLS]
        out += [f".grid{{stroke:{p['grid']}}}", f".axis{{stroke:{p['axis']}}}", f".ring{{stroke:{p['surface']}}}"]
        return "".join(out)
    return f"<style>{rules(LIGHT)}@media (prefers-color-scheme: dark){{{rules(DARK)}}}</style>"


def fmt_ms(v):
    a = abs(v)
    if a >= 1000:
        return f"{v / 1000:.2f} s"
    return f"{v:.3f} ms" if a < 1 else f"{v:.1f} ms" if a < 100 else f"{v:.0f} ms"


def nice_step(span, target):
    raw = max(span, 1e-6) / target
    mag = 10 ** math.floor(math.log10(raw))
    return next(m * mag for m in (1, 2, 5, 10) if raw <= m * mag)


def tick_label(v, step):
    return f"{v:.{max(0, -math.floor(math.log10(step)))}f}" if step < 1 else f"{v:.0f}"


class Svg:
    def __init__(self):
        self.parts = []

    def add(self, s):
        self.parts.append(s)

    def text(self, x, y, s, cls="ink", size=12, anchor="start", weight=None, extra=""):
        w = f' font-weight="{weight}"' if weight else ""
        self.add(f'<text x="{x:.1f}" y="{y:.1f}" class="{cls}" fill="{LIGHT[cls]}" font-size="{size}" '
                 f'text-anchor="{anchor}"{w}{extra}>{escape(s)}</text>')

    def line(self, x1, y1, x2, y2, cls):
        self.add(f'<line x1="{x1:.1f}" y1="{y1:.1f}" x2="{x2:.1f}" y2="{y2:.1f}" class="{cls}" '
                 f'stroke="{LIGHT[cls]}" stroke-width="1"/>')


def end(s):
    return s["start_ms"] + s["duration_ms"]


def kind(g, s):
    if s["name"] == g["op"]:
        return "call"
    return s.get("source") if s.get("source") in ("guest", "standin") else "host"


class Axis:
    """Maps offsets to x. With spans before the call, the left part is the boot and the idle gap is cut out."""

    def __init__(self, spans):
        pre = [s for s in spans if s["start_ms"] < 0]
        self.lo = min((s["start_ms"] for s in spans), default=0)
        self.hi = max(max((end(s) for s in spans), default=0), self.lo + 1e-3)
        self.split = bool(pre) and max(end(s) for s in pre) < 0 < self.hi
        if self.split:
            self.pre_hi = max(end(s) for s in pre)
            width = (self.pre_hi - self.lo) + self.hi
            self.k = (PLOT_X1 - PLOT_X0 - GAP_W) / width
        else:
            self.k = (PLOT_X1 - PLOT_X0) / (self.hi - self.lo)
        self.step = nice_step((self.pre_hi - self.lo + self.hi) if self.split else self.hi - self.lo, 7)

    def x(self, t):
        if not self.split:
            return PLOT_X0 + (t - self.lo) * self.k
        if t <= self.pre_hi:
            return PLOT_X0 + (t - self.lo) * self.k
        left = PLOT_X0 + (self.pre_hi - self.lo) * self.k
        if t < 0:  # inside the idle gap
            return left + GAP_W * (t - self.pre_hi) / -self.pre_hi
        return left + GAP_W + t * self.k

    def segments(self):
        """(first offset, last offset, offset that tick labels count from, caption) per drawn part of the axis."""
        if self.split:
            return [(self.lo, self.pre_hi, self.lo, "ms after the boot began"), (0, self.hi, 0, "ms after the call began")]
        return [(self.lo, self.hi, 0, "ms after the call began")]

    def origin(self, t):
        """The offset the axis under t counts from: the boot's start left of the cut, the call's start right of it."""
        return self.lo if self.split and t < 0 else 0


def text_w(s, size=12):
    return 0.56 * size * len(s)  # a sans's average advance: enough to keep labels apart without font metrics


def label_x(x, s, size=12):
    """x, or as far left as keeps s inside the canvas."""
    return min(x, W - PAD - text_w(s, size))


def panel(svg, g, y):
    spans = g.get("spans") or []
    ax = Axis(spans)
    call = next((s for s in spans if s["name"] == g["op"]), None)
    page = next((s for s in spans if s["name"] == "first_page_request"), None)
    facts = [("warm" if g.get("warm") else "cold") + f" sandbox {g.get('sandbox', '?')}"]
    if ax.split:
        facts[0] += f", ready {fmt_ms(-ax.pre_hi)} before the call"
    if call:
        facts.append(f"call {fmt_ms(call['duration_ms'])}")
    if page:
        facts.append(f"first page request at {fmt_ms(page['start_ms'])}")
    failed = " (failed)" if g.get("error") else ""  # a reset whose navigate failed: its sandbox is the session's anyway
    svg.text(PAD, y + 14, f"Generation {g.get('generation', '?')}: {g['op']}{failed}", size=13, weight=600)
    svg.text(PAD, y + 31, " · ".join(facts), cls="ink2")
    y += 44
    if ax.split:
        head = f"the {g['op']} call"
        svg.text(ax.x(ax.lo), y + 10, "sandbox boot, in the pool", cls="ink2")
        svg.text(label_x(ax.x(0), head), y + 10, head, cls="ink2")
        y += 16
    rows_top, rows_h = y, len(spans) * ROW
    axis_y = rows_top + rows_h + 4
    for lo, hi, origin, _ in ax.segments():
        n = int((hi - origin) / ax.step + 1e-9)
        first = math.ceil((lo - origin) / ax.step - 1e-9)
        for i in range(first, n + 1):
            t = origin + i * ax.step
            svg.line(ax.x(t), rows_top, ax.x(t), axis_y, "grid")
            svg.text(ax.x(t), axis_y + 14, tick_label(t - origin, ax.step), cls="ink2", size=11, anchor="middle",
                     extra=' style="font-variant-numeric:tabular-nums"')
        svg.line(ax.x(lo), axis_y, ax.x(hi), axis_y, "axis")
    # Captions sit at the plot's two ends, so a narrow segment can't push them into each other.
    for (lo, hi, _, caption), anchor in zip(ax.segments(), ("start", "end") if ax.split else ("end",)):
        svg.text(ax.x(lo if anchor == "start" else hi), axis_y + 30, caption, cls="ink2", size=11, anchor=anchor)
    if ax.split:  # the cut: two short slashes where the idle time was
        gx = ax.x(ax.pre_hi) + GAP_W / 2
        for dx in (-4, 4):
            svg.line(gx + dx - 3, axis_y + 5, gx + dx + 3, axis_y - 5, "axis")
    for i, s in enumerate(spans):
        mid = rows_top + i * ROW + ROW / 2
        k = kind(g, s)
        svg.text(PAD, mid + 4, s["name"])
        x0 = ax.x(s["start_ms"])
        tip = f"{s['name']} ({k}): {fmt_ms(s['duration_ms'])}, from {fmt_ms(s['start_ms'])} to {fmt_ms(end(s))}"
        if s["duration_ms"] <= 0:
            svg.add(f'<g><title>{escape(tip)}</title><circle cx="{x0:.1f}" cy="{mid:.1f}" r="4.5" class="{k} ring" '
                    f'fill="{LIGHT[k]}" stroke="{LIGHT["surface"]}" stroke-width="2" data-span={quoteattr(s["name"])}/></g>')
            svg.text(x0 + 9, mid + 4, f"at {fmt_ms(s['start_ms'] - ax.origin(s['start_ms']))}", cls="ink2", size=11)
            continue
        w = max(2.0, ax.x(end(s)) - x0)
        svg.add(f'<g><title>{escape(tip)}</title><rect x="{x0:.1f}" y="{mid - BAR / 2:.1f}" width="{w:.1f}" '
                f'height="{BAR}" rx="{min(3, w / 2):.1f}" class="{k}" fill="{LIGHT[k]}" '
                f'data-span={quoteattr(s["name"])}/></g>')
        svg.text(x0 + w + 6, mid + 4, fmt_ms(s["duration_ms"]), cls="ink2", size=11)
    return axis_y + 48


def pick(runs, want):
    """The run to draw, and how it was picked: the median by its last generation's first page request (or call)."""
    if want is not None:
        if not 0 <= want < len(runs):
            sys.exit(f"--run {want}: the file has runs 0 to {len(runs) - 1}")
        return want, f"run {want} of {len(runs)}"

    def last(i):
        return (runs[i].get("generations") or [{}])[-1]

    def took(i):
        g = last(i)
        page = [s["start_ms"] for s in g.get("spans", []) if s["name"] == "first_page_request"]
        call = [end(s) for s in g.get("spans", []) if s["name"] == g.get("op")]
        return (page or call or [math.inf])[0]

    order = sorted(range(len(runs)), key=took)
    i = order[len(order) // 2]
    return i, f"run {i}, the median of {len(runs)} by {last(i).get('op', 'call')} to first page request"


def draw(doc, run):
    if "runs" in doc:
        if not doc["runs"]:
            sys.exit("no runs in the file")
        i, how = pick(doc["runs"], run)
        trace, about = doc["runs"][i], f"bench {doc.get('label') or '(no label)'}, {how}"
    else:
        trace, about = doc, "one session"
    gens = trace.get("generations") or []
    if not gens:
        sys.exit("no generations in the trace")
    svg = Svg()
    title = f"deskbox trace: session {trace.get('session', '?')}"
    svg.text(PAD, 26, title, size=15, weight=600)
    svg.text(PAD, 44, about, cls="ink2")
    x = PAD
    for k, label in LEGEND:
        if k == "standin":
            svg.add(f'<circle cx="{x + 5}" cy="62" r="4.5" class="{k}" fill="{LIGHT[k]}"/>')
        else:
            svg.add(f'<rect x="{x}" y="57" width="10" height="10" rx="2" class="{k}" fill="{LIGHT[k]}"/>')
        svg.text(x + 16, 66, label)
        x += 16 + text_w(label) + 24
    y = 84
    for g in gens:
        y = panel(svg, g, y)
    desc = (f"One panel per create or reset, one row per step, bars from start to end on a millisecond axis. "
            f"{len(gens)} generation(s).")
    head = (f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{y}" viewBox="0 0 {W} {y}" role="img" '
            f'aria-labelledby="title desc" font-family="{FONT}">'
            f'<title id="title">{escape(title)}</title><desc id="desc">{escape(desc)}</desc>{style()}'
            f'<rect width="{W}" height="{y}" class="surface" fill="{LIGHT["surface"]}"/>')
    return head + "\n".join(svg.parts) + "</svg>\n"


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("trace", help="trace JSON: GET /v1/sessions/{id}/trace, or deskbox bench --trace output")
    ap.add_argument("--run", type=int, help="which run of a bench file, from 0 (default: the median)")
    ap.add_argument("-o", "--out", help="SVG file to write (default: stdout)")
    a = ap.parse_args()
    with open(a.trace) as f:
        out = draw(json.load(f), a.run)
    if a.out:
        with open(a.out, "w") as f:
            f.write(out)
    else:
        sys.stdout.write(out)


if __name__ == "__main__":
    main()
