# Results

Everything here was produced by `hack/e2e.sh runc crun runsc` (N=20) and `hack/density.sh <runtime> 6` on
2026-11-29, in the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB, Debian 13,
kernel 6.12.115. Raw data per runtime in `results/<runtime>/`.

## Checks

| runtime | demo (`demo/demo.json`) | isolation (`verify.json`) | host uids (`host-uids.txt`) | cgroups left (`cgroups-left.txt`) |
|---|---|---|---|---|
| runc | 10/10 | 18/18 | no sandbox process is host root | 0 |
| crun | 10/10 | 18/18 | no sandbox process is host root | 0 |
| runsc (gVisor, systrap) | 10/10 | 18/18 | no sandbox process is host root | 0 |

`demo` is the scripted driver: open the stand-in page, look until the text box is painted, click, type, confirm the
page received the text, reload (cookie set), navigate to a host off the allowlist (refused), reset, confirm the fresh
browser has no cookie. Screenshots `01-page.png` ... `05-after-reset.png` are in each `demo/`.

`verify` runs probes in a sandbox. Allowlisted host through the proxy gives 200. A host off the list gives 403, and so
do CONNECT to it and the allowed host on another port. The netns has loopback only, a direct connection to the VM
fails, and there is no DNS. The session credential is not in the sandbox's writable state. PID 1 runs as uid 1000
with no capabilities and no_new_privs. Seccomp blocks new user and network namespaces. The rootfs is read-only and
the memory limit is 1 GiB. Reset removes files written before it, and the new sandbox gets a live credential.

## Timings

"create/reset to first page request" is from the API call until the stand-in receives the new browser's request for
the session's URL: a fresh sandbox plus a browser that has already started fetching the page. "sandbox swap" is the
part spent getting a ready sandbox (taking one from the pool, or booting one). "navigate keystrokes" is ctrl+L, typing
the URL and Return through XTEST. Pool 1 waits for the pool to refill before each create and reset; pool 0 boots
every sandbox on demand.

| runtime | pool | measurement | n | p50 ms | p95 ms | min | max |
|---|---|---|---|---|---|---|---|
| crun | 0 | create to first page request | 20 | 421.94 | 458.55 | 334.70 | 458.55 |
| crun | 0 | reset to first page request | 20 | 430.46 | 492.05 | 364.87 | 492.05 |
| crun | 0 | reset: sandbox swap | 20 | 201.38 | 264.22 | 144.16 | 264.22 |
| crun | 0 | reset: navigate keystrokes | 20 | 170.64 | 185.70 | 166.19 | 185.70 |
| crun | 0 | screenshot (1280x800 PNG) | 20 | 17.22 | 22.17 | 10.61 | 22.17 |
| crun | 1 | create to first page request | 20 | 229.80 | 282.75 | 221.99 | 282.75 |
| crun | 1 | reset to first page request | 20 | 236.44 | 264.26 | 227.57 | 264.26 |
| crun | 1 | reset: sandbox swap | 20 | 0.00 | 0.00 | 0.00 | 0.00 |
| crun | 1 | reset: navigate keystrokes | 20 | 182.17 | 198.47 | 171.14 | 198.47 |
| crun | 1 | screenshot (1280x800 PNG) | 20 | 28.53 | 52.57 | 14.95 | 52.57 |
| runc | 0 | create to first page request | 20 | 460.71 | 540.77 | 392.97 | 540.77 |
| runc | 0 | reset to first page request | 20 | 444.84 | 559.85 | 396.96 | 559.85 |
| runc | 0 | reset: sandbox swap | 20 | 218.01 | 327.01 | 177.26 | 327.01 |
| runc | 0 | reset: navigate keystrokes | 20 | 170.93 | 183.30 | 163.56 | 183.30 |
| runc | 0 | screenshot (1280x800 PNG) | 20 | 17.12 | 26.58 | 11.62 | 26.58 |
| runc | 1 | create to first page request | 20 | 231.90 | 314.65 | 223.77 | 314.65 |
| runc | 1 | reset to first page request | 20 | 240.77 | 347.30 | 223.79 | 347.30 |
| runc | 1 | reset: sandbox swap | 20 | 0.00 | 0.00 | 0.00 | 0.00 |
| runc | 1 | reset: navigate keystrokes | 20 | 183.04 | 293.26 | 171.21 | 293.26 |
| runc | 1 | screenshot (1280x800 PNG) | 20 | 34.34 | 56.93 | 19.46 | 56.93 |
| runsc | 0 | create to first page request | 20 | 1106.99 | 2110.80 | 762.41 | 2110.80 |
| runsc | 0 | reset to first page request | 20 | 1634.40 | 2491.61 | 1107.51 | 2491.61 |
| runsc | 0 | reset: sandbox swap | 20 | 1352.33 | 2224.40 | 794.16 | 2224.40 |
| runsc | 0 | reset: navigate keystrokes | 20 | 227.71 | 339.38 | 191.25 | 339.38 |
| runsc | 0 | screenshot (1280x800 PNG) | 20 | 37.89 | 57.36 | 23.47 | 57.36 |
| runsc | 1 | create to first page request | 20 | 363.48 | 4007.61 | 288.77 | 4007.61 |
| runsc | 1 | reset to first page request | 20 | 477.00 | 7317.62 | 299.98 | 7317.62 |
| runsc | 1 | reset: sandbox swap | 20 | 0.00 | 0.02 | 0.00 | 0.02 |
| runsc | 1 | reset: navigate keystrokes | 20 | 320.71 | 1919.76 | 246.81 | 1919.76 |
| runsc | 1 | screenshot (1280x800 PNG) | 20 | 57.17 | 2014.81 | 33.13 | 2014.81 |

Reading the numbers:

- With a warm pool, the sandbox swap costs microseconds (a channel receive). Reset to page is about 240 ms on runc
  and crun, and nearly all of it is the keystroke navigation: a 100 ms pause after ctrl+L plus 2 ms per character.
  A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel the browser exposes
  instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 200 ms. gVisor takes
  about 1.35 s: chromium starting under systrap is the cost.
- gVisor's warm-pool p95 (4-7 s) comes from the pool refilling in the background while the session's browser loads:
  both compete for the VM's 4 vCPUs, and a booting chromium under gVisor is CPU-heavy. Pacing refills behind active
  sessions is on the list.
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

## Density (`<runtime>/density.txt`)

Six sessions, each with the stand-in page open:

| runtime | memory.current per sandbox | VM memory used per session |
|---|---|---|
| runc | 204 MiB | 197 MiB |
| runsc | 261 MiB | 261 MiB |

The rootfs is shared read-only, so pages of chromium's binary and libraries are shared between runc sandboxes through
the page cache. gVisor's gofer serves files to the Sentry, which keeps its own copies.
