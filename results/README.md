# Results

The crun and runsc checks and timings were produced by `N=10 hack/e2e.sh runc crun runsc` on 2026-11-29, after the
egress caps in #8 (a byte budget per session and a cap on requests in flight, both on at their defaults in every run),
merged with the fuzzing fixes in #26; its log is [`e2e.txt`](e2e.txt). The runc ones were produced again by
`N=10 hack/e2e.sh runc` on 2026-11-30, after the API socket in #12 (runc only: the change does not depend on the
runtime); its log is [`runc/e2e.txt`](runc/e2e.txt), and the runc part of `e2e.txt` is the earlier run. Density was
produced by `hack/density.sh <runtime> 6` at v0, on 2026-11-29. All of it ran in the deskbox Lima VM: vz with nested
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

The default egress caps (64 requests and tunnels in flight per sandbox, 1 GiB per session) never refused anything in
these runs: every egress event in each runtime's `demo/demo.json` and `verify.json` is `ok` or `not_allowlisted`, with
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
| runc | 0 | create to first page request | 10 | 487.33 | 490.08 | 450.43 | 490.08 |
| runc | 0 | reset to first page request | 10 | 468.12 | 495.47 | 461.16 | 495.47 |
| runc | 0 | reset: sandbox swap | 10 | 246.39 | 269.82 | 236.34 | 269.82 |
| runc | 0 | reset: navigate keystrokes | 10 | 171.29 | 174.47 | 165.14 | 174.47 |
| runc | 0 | screenshot (1280x800 PNG) | 10 | 19.65 | 29.56 | 15.21 | 29.56 |
| runc | 1 | create to first page request | 10 | 241.40 | 274.81 | 230.58 | 274.81 |
| runc | 1 | reset to first page request | 10 | 254.34 | 270.73 | 240.99 | 270.73 |
| runc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runc | 1 | reset: navigate keystrokes | 10 | 194.14 | 211.86 | 174.24 | 211.86 |
| runc | 1 | screenshot (1280x800 PNG) | 10 | 33.65 | 62.40 | 19.37 | 62.40 |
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

- With a warm pool, the sandbox swap costs microseconds (a channel receive). Reset to page is 254 ms on runc and
  246 ms on crun at p50, and most of it is the keystroke navigation (194 and 189 ms): a 100 ms pause after ctrl+L
  plus 2 ms per character. A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel
  the browser exposes instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 220-250 ms. gVisor
  takes about 1.9 s: chromium starting under systrap is the cost. Its cold reset p95 of 3.66 s is one boot that took
  2.9 s; a boot never touches the proxy.
- runc and crun stay near v0's level (N=20, warm reset to page p50 241 ms on runc, 236 ms on crun:
  `git show 1da0262:results/README.md`). runc's rerun after #12 has 254 ms, against 238 ms in the run after #8, under
  a load average of 13-17. The keystrokes alone, which never touch the API, are 11 ms of the 16 ms (194 against
  183 ms), and e2e drives the API over TCP as before, so this reads as run-to-run. The run after #26 had 371 and
  271 ms under a load average of about 20 (`git show 1f1afb1:results/README.md`). On both runtimes the page request
  reaches the stand-in 54-57 ms p50 after the API answers, as at v0 (53-67 ms; the bench polls the stand-in every
  50 ms).
- gVisor's warm reset to page is 610 ms p50, against 552 ms after #26 and 477 ms at v0. The caps are not the
  difference. With the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of
  the 20 runs per arm are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page,
  p=0.59). The keystrokes alone, which never touch the proxy, differ by 5 ms (p=0.64). The Mac's load average was 19
  when the run after #8 started and 28 when its gVisor timings ended (end of `e2e.txt`).
- v0's run had gVisor warm-pool p95s of 4-7 s; the run after #8 has 0.44 s (create) and 0.64 s (reset), so the
  spikes come and go. They look like the pool refilling in the background while the session's browser loads: both
  compete for the VM's 4 vCPUs, and a booting chromium under gVisor is CPU-heavy. Pacing refills behind active
  sessions is on the roadmap.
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

## API on a Unix socket (`api-socket.txt`)

`api-socket.txt` starts deskboxd with `--runtime runc --pool 0 --socket /run/deskbox/api.sock --allow-uid 0
--allow-gid 4242`, right after the runc e2e run, and calls it as root and as uid 4243 (`setpriv`; 4242 and 4243 exist
only as numbers). The loopback TCP API was on at the same time, unchanged: the checks and timings above use it.

| caller | answer |
|---|---|
| root, a listed uid | `{"ok":true,"warm":0}` |
| uid 4243 with 4242 as a supplementary group only | `{"ok":true,"warm":0}`: SO_PEERGROUPS admits it |
| uid 4243 in no group | none: the kernel refuses connect(2) on the 0660 socket (curl exit 7) |
| uid 4243 in no group, after `chmod 0666` on the socket by hand: `GET /v1/sessions` and `OPTIONS *` | `403 {"error":"forbidden: uid 4243 gid 4243 may not use this socket"}`, and one log line each: `refused unix peer uid=4243 gid=4243 groups=[] pid=...` |

The socket was `660 0:4242` and its dir `711 0:0`, and stopping deskboxd removed the socket. The first start was
refused: an older deskboxd had left `/run/deskbox` at 0700 earlier in this boot, and deskboxd never changes an
existing dir's mode, so it stopped with `/run/deskbox: mode 700 keeps group 4242 out`. After `chmod 0711 /run/deskbox`
it started. After a VM restart, with no state dir yet, the same start worked the first time: deskboxd made the dir
0711 before runc made its 0700 root in it, and the supplementary member was served (end of `api-socket.txt`).

## Density (`<runtime>/density.txt`)

Six sessions, each with the stand-in page open:

| runtime | memory.current per sandbox | VM memory used per session |
|---|---|---|
| runc | 204 MiB | 197 MiB |
| runsc | 261 MiB | 261 MiB |

The rootfs is shared read-only, so pages of chromium's binary and libraries are shared between runc sandboxes through
the page cache. gVisor's gofer serves files to the Sentry, which keeps its own copies.
