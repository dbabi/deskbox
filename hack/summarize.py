#!/usr/bin/env python3
"""Prints a markdown table of every results/<runtime>/bench-*.json."""
import glob
import json
import os
import sys

root = sys.argv[1] if len(sys.argv) > 1 else "results"
rows = [("create_to_page_request", "create to first page request"),
        ("reset_to_page_request", "reset to first page request"),
        ("reset_claim", "reset: sandbox swap"),
        ("reset_navigate", "reset: navigate keystrokes"),
        ("screenshot", "screenshot (1280x800 PNG)")]
print("| runtime | pool | measurement | n | p50 ms | p95 ms | min | max |")
print("|---|---|---|---|---|---|---|---|")
for f in sorted(glob.glob(os.path.join(root, "*", "bench-*.json"))):
    d = json.load(open(f))
    rt = os.path.basename(os.path.dirname(f))
    pool = d["label"].replace("pool", "")
    for key, name in rows:
        s = d.get(key)
        if not s or not s.get("n"):
            continue
        print(f"| {rt} | {pool} | {name} | {s['n']} | {s['p50_ms']:.2f} | {s['p95_ms']:.2f} | {s['min_ms']:.2f} | {s['max_ms']:.2f} |")
