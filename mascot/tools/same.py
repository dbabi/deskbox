#!/usr/bin/env python3
"""Compares two copies of the mascot folder: PNGs by decoded pixels (zlib versions compress differently), every other
file by bytes. Exits 1 and lists the files that differ. Usage: same.py dirA dirB (stdlib only)"""
import os, struct, sys, zlib


def pixels(path):
    data = open(path, "rb").read()
    assert data[:8] == b"\x89PNG\r\n\x1a\n", path
    i, ihdr, idat = 8, None, b""
    while i < len(data):
        n = struct.unpack(">I", data[i:i + 4])[0]
        t, body = data[i + 4:i + 8], data[i + 8:i + 8 + n]
        if t == b"IHDR":
            ihdr = body
        elif t == b"IDAT":
            idat += body
        i += 12 + n
    return ihdr, zlib.decompress(idat)


def files(root):
    out = set()
    for d, _, fs in os.walk(root):
        for f in fs:
            if "__pycache__" not in d:
                out.add(os.path.relpath(os.path.join(d, f), root))
    return out


if __name__ == "__main__":
    a, b = sys.argv[1], sys.argv[2]
    bad = sorted(files(a) ^ files(b))
    for f in sorted(files(a) & files(b)):
        pa, pb = os.path.join(a, f), os.path.join(b, f)
        if f.endswith(".png"):
            same = pixels(pa) == pixels(pb)
        else:
            same = open(pa, "rb").read() == open(pb, "rb").read()
        if not same:
            bad.append(f)
    for f in bad:
        print("differs:", f)
    sys.exit(1 if bad else 0)
