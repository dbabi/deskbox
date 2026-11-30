# Results

The checks and timings were produced by `N=10 hack/e2e.sh runc crun runsc` on 2026-11-29, after the proxy changes
in #26 (allow rules match host names only, `bad_response`); its log is [`e2e.txt`](e2e.txt). Density was produced by
`hack/density.sh <runtime> 6` at v0, the same day. All of it ran in the deskbox Lima VM: vz with nested
virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB, Debian 13, kernel 6.12.115. Raw data per runtime in
`results/<runtime>/`.

## Checks

| runtime | demo (`demo/demo.json`) | isolation (`verify.json`) | host uids (`host-uids.txt`) | cgroups left (`cgroups-left.txt`) |
|---|---|---|---|---|
| runc | 10/10 | 18/18 | no sandbox process is host root | 0 |
| crun | 10/10 | 18/18 | no sandbox process is host root | 0 |
| runsc (gVisor, systrap) | 10/10 | 18/18 | no sandbox process is host root | 0 |

`demo` is the scripted driver: open the stand-in page, look until the text box is painted, click, type, confirm the
page received the text, reload (cookie set), navigate to a host off the allowlist (refused), reset, confirm the fresh
browser has no cookie. Screenshots `01-page.png` ... `05-after-reset.png` are in each `demo/`. In this run, runsc's
`03-reloaded.png` caught chromium mid-reload: the demo takes it a fixed 300 ms after the stand-in sees the reload.
The cookie check itself passed (`demo.json`).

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
| crun | 0 | create to first page request | 10 | 458.86 | 767.75 | 412.79 | 767.75 |
| crun | 0 | reset to first page request | 10 | 455.39 | 695.86 | 416.22 | 695.86 |
| crun | 0 | reset: sandbox swap | 10 | 220.68 | 469.80 | 194.32 | 469.80 |
| crun | 0 | reset: navigate keystrokes | 10 | 171.53 | 176.39 | 166.33 | 176.39 |
| crun | 0 | screenshot (1280x800 PNG) | 10 | 21.63 | 90.83 | 15.97 | 90.83 |
| crun | 1 | create to first page request | 10 | 253.78 | 433.19 | 235.99 | 433.19 |
| crun | 1 | reset to first page request | 10 | 270.52 | 300.39 | 238.07 | 300.39 |
| crun | 1 | reset: sandbox swap | 10 | 0.00 | 0.02 | 0.00 | 0.02 |
| crun | 1 | reset: navigate keystrokes | 10 | 200.24 | 241.08 | 178.32 | 241.08 |
| crun | 1 | screenshot (1280x800 PNG) | 10 | 40.67 | 56.16 | 30.85 | 56.16 |
| runc | 0 | create to first page request | 10 | 459.68 | 967.66 | 441.81 | 967.66 |
| runc | 0 | reset to first page request | 10 | 487.51 | 551.69 | 431.54 | 551.69 |
| runc | 0 | reset: sandbox swap | 10 | 252.69 | 327.51 | 206.27 | 327.51 |
| runc | 0 | reset: navigate keystrokes | 10 | 170.99 | 178.64 | 165.84 | 178.64 |
| runc | 0 | screenshot (1280x800 PNG) | 10 | 19.92 | 47.10 | 14.77 | 47.10 |
| runc | 1 | create to first page request | 10 | 360.62 | 427.82 | 232.64 | 427.82 |
| runc | 1 | reset to first page request | 10 | 371.05 | 548.21 | 255.39 | 548.21 |
| runc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runc | 1 | reset: navigate keystrokes | 10 | 242.40 | 339.60 | 191.11 | 339.60 |
| runc | 1 | screenshot (1280x800 PNG) | 10 | 61.92 | 122.22 | 21.21 | 122.22 |
| runsc | 0 | create to first page request | 10 | 1415.00 | 1602.62 | 1306.56 | 1602.62 |
| runsc | 0 | reset to first page request | 10 | 2054.57 | 2192.72 | 1945.31 | 2192.72 |
| runsc | 0 | reset: sandbox swap | 10 | 1702.98 | 1808.01 | 1604.62 | 1808.01 |
| runsc | 0 | reset: navigate keystrokes | 10 | 230.77 | 242.17 | 213.68 | 242.17 |
| runsc | 0 | screenshot (1280x800 PNG) | 10 | 40.75 | 50.24 | 30.38 | 50.24 |
| runsc | 1 | create to first page request | 10 | 424.97 | 453.41 | 340.20 | 453.41 |
| runsc | 1 | reset to first page request | 10 | 552.29 | 688.30 | 521.91 | 688.30 |
| runsc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runsc | 1 | reset: navigate keystrokes | 10 | 341.48 | 371.05 | 309.12 | 371.05 |
| runsc | 1 | screenshot (1280x800 PNG) | 10 | 62.89 | 77.66 | 48.36 | 77.66 |

Reading the numbers:

- With a warm pool, the sandbox swap costs microseconds (a channel receive). Reset to page is 271 ms on crun and
  371 ms on runc at p50, and most of it is the keystroke navigation (200 and 242 ms): a 100 ms pause after ctrl+L
  plus 2 ms per character. A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel
  the browser exposes instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 220-250 ms. gVisor
  takes about 1.7 s: chromium starting under systrap is the cost.
- This run is slower than v0's (N=20, warm reset to page p50 241 ms on runc, 236 ms on crun, 477 ms on gVisor:
  `git show 1da0262:results/README.md`). It shared the Mac with other VMs (load average about 20, end of `e2e.txt`).
  The extra time comes and goes from run to run, which points at the load, not the proxy change. In runc's warm
  runs 2-6, the keystrokes, which never touch the proxy, took 242-340 ms, and the page request reached the stand-in
  129-234 ms after them. In the other five runs the keystrokes took 191-231 ms and the request arrived 56-65 ms after
  them, as at v0 (53-67 ms; the bench polls the stand-in every 50 ms).
- v0's run had gVisor warm-pool p95s of 4-7 s; this one has 0.45 s (create) and 0.69 s (reset), so the spikes come
  and go. They look like the pool refilling in the background while the session's browser loads: both compete for
  the VM's 4 vCPUs, and a booting chromium under gVisor is CPU-heavy. Pacing refills behind active sessions is on
  the roadmap.
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

## Density (`<runtime>/density.txt`)

Six sessions, each with the stand-in page open:

| runtime | memory.current per sandbox | VM memory used per session |
|---|---|---|
| runc | 204 MiB | 197 MiB |
| runsc | 261 MiB | 261 MiB |

The rootfs is shared read-only, so pages of chromium's binary and libraries are shared between runc sandboxes through
the page cache. gVisor's gofer serves files to the Sentry, which keeps its own copies.
