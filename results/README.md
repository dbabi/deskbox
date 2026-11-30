# Results

The checks and timings were produced by `N=10 hack/e2e.sh runc crun runsc` on 2026-11-29, after the egress caps in
#8 (a byte budget per session and a cap on requests in flight, both on at their defaults in every run), merged with
the fuzzing fixes in #26; its log is [`e2e.txt`](e2e.txt). Density was produced by `hack/density.sh <runtime> 6` at
v0, the same day. All of it ran in the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs,
6 GiB, Debian 13, kernel 6.12.115. Raw data per runtime in `results/<runtime>/`.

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

The default egress caps (64 requests and tunnels in flight per sandbox, 1 GiB per session) never refused anything in
this run: every egress event in each runtime's `demo/demo.json` and `verify.json` is `ok` or `not_allowlisted`, with
no `conn_limit` or `byte_limit`.

## Timings

"create/reset to first page request" is from the API call until the stand-in receives the new browser's request for
the session's URL: a fresh sandbox plus a browser that has already started fetching the page. "sandbox swap" is the
part spent getting a ready sandbox (taking one from the pool, or booting one). "navigate keystrokes" is ctrl+L, typing
the URL and Return through XTEST. Pool 1 waits for the pool to refill before each create and reset; pool 0 boots
every sandbox on demand.

| runtime | pool | measurement | n | p50 ms | p95 ms | min | max |
|---|---|---|---|---|---|---|---|
| crun | 0 | create to first page request | 10 | 447.47 | 501.84 | 391.06 | 501.84 |
| crun | 0 | reset to first page request | 10 | 441.96 | 495.48 | 369.02 | 495.48 |
| crun | 0 | reset: sandbox swap | 10 | 221.21 | 264.77 | 144.19 | 264.77 |
| crun | 0 | reset: navigate keystrokes | 10 | 175.64 | 180.65 | 165.41 | 180.65 |
| crun | 0 | screenshot (1280x800 PNG) | 10 | 20.07 | 31.12 | 14.57 | 31.12 |
| crun | 1 | create to first page request | 10 | 243.10 | 253.54 | 225.18 | 253.54 |
| crun | 1 | reset to first page request | 10 | 246.06 | 292.06 | 236.19 | 292.06 |
| crun | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| crun | 1 | reset: navigate keystrokes | 10 | 189.39 | 211.82 | 181.91 | 211.82 |
| crun | 1 | screenshot (1280x800 PNG) | 10 | 35.57 | 50.32 | 21.87 | 50.32 |
| runc | 0 | create to first page request | 10 | 473.71 | 492.50 | 450.25 | 492.50 |
| runc | 0 | reset to first page request | 10 | 470.53 | 503.69 | 456.27 | 503.69 |
| runc | 0 | reset: sandbox swap | 10 | 242.50 | 282.63 | 227.43 | 282.63 |
| runc | 0 | reset: navigate keystrokes | 10 | 173.72 | 175.54 | 167.98 | 175.54 |
| runc | 0 | screenshot (1280x800 PNG) | 10 | 17.92 | 22.24 | 15.91 | 22.24 |
| runc | 1 | create to first page request | 10 | 236.09 | 245.61 | 227.59 | 245.61 |
| runc | 1 | reset to first page request | 10 | 238.23 | 255.52 | 229.04 | 255.52 |
| runc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runc | 1 | reset: navigate keystrokes | 10 | 182.94 | 200.41 | 174.67 | 200.41 |
| runc | 1 | screenshot (1280x800 PNG) | 10 | 34.22 | 52.83 | 23.05 | 52.83 |
| runsc | 0 | create to first page request | 10 | 1640.91 | 2409.47 | 1463.13 | 2409.47 |
| runsc | 0 | reset to first page request | 10 | 2346.32 | 3657.58 | 1846.92 | 3657.58 |
| runsc | 0 | reset: sandbox swap | 10 | 1897.41 | 2929.82 | 1529.41 | 2929.82 |
| runsc | 0 | reset: navigate keystrokes | 10 | 236.81 | 357.42 | 214.00 | 357.42 |
| runsc | 0 | screenshot (1280x800 PNG) | 10 | 45.34 | 56.80 | 28.80 | 56.80 |
| runsc | 1 | create to first page request | 10 | 373.18 | 440.76 | 319.60 | 440.76 |
| runsc | 1 | reset to first page request | 10 | 609.83 | 642.31 | 561.76 | 642.31 |
| runsc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runsc | 1 | reset: navigate keystrokes | 10 | 354.32 | 371.22 | 339.21 | 371.22 |
| runsc | 1 | screenshot (1280x800 PNG) | 10 | 58.52 | 69.25 | 41.09 | 69.25 |

Reading the numbers:

- With a warm pool, the sandbox swap costs microseconds (a channel receive). Reset to page is 238 ms on runc and
  246 ms on crun at p50, and most of it is the keystroke navigation (183 and 189 ms): a 100 ms pause after ctrl+L
  plus 2 ms per character. A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel
  the browser exposes instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 220-245 ms. gVisor
  takes about 1.9 s: chromium starting under systrap is the cost. Its cold reset p95 of 3.66 s is one boot that took
  2.9 s; a boot never touches the proxy.
- runc and crun are back at v0's level (N=20, warm reset to page p50 241 ms on runc, 236 ms on crun:
  `git show 1da0262:results/README.md`). The run before this one, after #26, had 371 and 271 ms under a load
  average of about 20 (`git show 1f1afb1:results/README.md`). On both, the page request now reaches the stand-in
  54 ms p50 after the API answers, as at v0 (53-67 ms; the bench polls the stand-in every 50 ms).
- gVisor's warm reset to page is 610 ms p50, against 552 ms after #26 and 477 ms at v0. The caps are not the
  difference. With the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of
  the 20 runs per arm are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page,
  p=0.59). The keystrokes alone, which never touch the proxy, differ by 5 ms (p=0.64). The Mac's load average was 19
  when this run started and 28 when its gVisor timings ended (end of `e2e.txt`).
- v0's run had gVisor warm-pool p95s of 4-7 s; this one has 0.44 s (create) and 0.64 s (reset), so the spikes come
  and go. They look like the pool refilling in the background while the session's browser loads: both compete for
  the VM's 4 vCPUs, and a booting chromium under gVisor is CPU-heavy. Pacing refills behind active sessions is on
  the roadmap.
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

## Egress caps (`runc/egress-caps.txt`, `runsc/caps-ab/`)

`runc/egress-caps.txt` runs deskboxd with a 4096-byte session budget, then six plain-HTTP GETs and two CONNECTs to
`app.deskbox.test` from inside the sandbox, through its proxy port. The raw egress log is
`runc/egress-caps-events.json`.

| request | answer | egress event |
|---|---|---|
| GET 1, 2 | 200 | `ok` |
| GET 3 | none (curl: 000) | `ok`, then `byte_limit` in the same millisecond: the body crossed the cap, and the proxy dropped the connection |
| GET 4-6 | 403 | `byte_limit`, before any dial |
| CONNECT 1, 2 (`curl -p`) | 403 (curl: 000, exit 56) | `byte_limit`, before any dial |

Chromium's own background requests in the same session (`clients2.google.com`, `update.googleapis.com`) were refused
`not_allowlisted` first and cost the budget nothing.

`runsc/caps-ab/` is the A/B above: `ab.txt` has the commands, the bench logs and the analysis, and the
`bench-pool1-caps-{off,on}-{1,2}.json` files have the runs.

## Density (`<runtime>/density.txt`)

Six sessions, each with the stand-in page open:

| runtime | memory.current per sandbox | VM memory used per session |
|---|---|---|
| runc | 204 MiB | 197 MiB |
| runsc | 261 MiB | 261 MiB |

The rootfs is shared read-only, so pages of chromium's binary and libraries are shared between runc sandboxes through
the page cache. gVisor's gofer serves files to the Sentry, which keeps its own copies.
