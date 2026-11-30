# Results

The checks, timings and traces were produced by `N=20 hack/e2e.sh <runtime>` for runc, crun and runsc on 2026-11-30,
after per-session tracing in #14, merged with everything before it (the pool pacing from #2, the session recording
from #11, the escape probes from #15, the egress caps from #8 on at their defaults, no CPU cap); the log is
[`e2e.txt`](e2e.txt). Each runtime ran on its own, once the Mac's load average was under 30 (1 min) and 35 (5 min),
and was redone if it was 35 or more at the end: runc's first pass passed every check but ended at 35.7, and ran again.
The trace checks are [`trace-check.txt`](trace-check.txt), and an A/B of deskboxd with and without tracing under
gVisor is [`runsc/trace-ab/ab.txt`](runsc/trace-ab/ab.txt) (Traces, below). The live weight check,
[`pool-weights.txt`](pool-weights.txt), is from #2's run. Two full runs of #15's commit, while the load rose to 58 and
45, are in [`e2e-contended.txt`](e2e-contended.txt): in the first a gVisor page never loaded, and the second made cold
starts on runc and gVisor 2.5 to 3.6 times slower. The density sweeps were produced by `hack/density.sh <runtime>` and
`hack/density.sh <runtime> 32 1.5` the same day, on #13's code; each one's log is next to its JSON. All of it ran in
the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB, Debian 13, kernel 6.12.115. Raw
data per runtime in `results/<runtime>/`. The Mac also ran other workflows' VMs: its load average was 24-34 during the
kept runs (first and last lines of each in `e2e.txt`), against 18-28 in #2's run, and 16-38 during the sweeps.

## Checks

| runtime | demo (`demo/demo.json`) | isolation (`verify.json`) | escape probes (`probes.json`) | host uids (`host-uids.txt`) | cgroups left (`cgroups-left.txt`) |
|---|---|---|---|---|---|
| runc | 12/12 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |
| crun | 12/12 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |
| runsc (gVisor, systrap) | 12/12 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |

`demo` is the scripted driver: open the stand-in page, look until the text box is painted, click, type, confirm the
page received the text, reload (cookie set), navigate to a host off the allowlist (refused), reset, confirm the fresh
browser has no cookie. Screenshots `01-page.png` ... `05-after-reset.png` are in each `demo/`.

With `--record`, as `hack/e2e.sh` runs it, the demo also records the session from just after create to the end
(`DECISIONS.md` 22). `recording.gif` is a screenshot every 250 ms (4 fps), halved to 640x400; a frame holds only what
changed since the last one, and a screenshot that changed nothing adds none. `trace.jsonl` is every action and reset
the demo made, one JSON object per line: the action in the API's field names, when it started (`t_ms`, on the GIF's
clock) and how long it took (`ms`). Two checks judge it: the recording was made, with at least 2 frames, and nothing
was cut; and no gap between screenshots passed 1000 ms (4 capture intervals). The figures are in the detail of those
two checks in `demo.json`.

| runtime | achieved fps | longest gap | covers | screenshots | GIF frames | dropped | trace lines | `recording.gif` |
|---|---|---|---|---|---|---|---|---|
| runc | 3.98 | 367 ms | 2.01 s | 8 | 8 | 0 | 13 | 31.7 KB |
| crun | 4.26 | 293 ms | 1.88 s | 8 | 7 | 0 | 12 | 34.0 KB |
| runsc | 3.96 | 467 ms | 4.55 s | 18 | 8 | 0 | 18 | 31.5 KB |

- The GIF plays in real time: its frame delays add up to what the recording covers, to within 5 ms (2010, 1880 and
  4550 ms), and each frame shows what the trace says had happened by then. On runc: the text typed at 0.29 s, the
  page after the reload at 0.54 s, the off-list URL being typed at 0.91 s and the blocked page at 1.02 s, and the new
  sandbox's first visit at 1.52 s (the reset ran from 1.26 to 1.43 s).
- Each trace has every action of the demo in order (screenshot, mouse_move, left_click, type, cursor_position, key,
  navigate, reset) and none of the recorder's own screenshots. None failed or was cut. gVisor's is longer because its
  text box took 7 screenshots to appear, against 2 on runc and 1 on crun.
- In #11's run the reload had not painted under gVisor when the demo took `03-reloaded.png`, 0.3 s after F5 (`git
  show 9f912b8:results/runsc/demo/03-reloaded.png`). In #2's run and in this one it had: `runsc/demo/03-reloaded.png`
  shows the returning visitor. The wait after F5 is still a fixed 300 ms.

`verify` runs probes in a sandbox. Allowlisted host through the proxy gives 200. A host off the list gives 403, and so
do CONNECT to it and the allowed host on another port. The netns has loopback only, a direct connection to the VM
fails, and there is no DNS. The session credential is not in the sandbox's writable state. PID 1 runs as uid 1000
with no capabilities and no_new_privs. Seccomp blocks new user and network namespaces. The rootfs is read-only and
the memory limit is 1 GiB. Reset removes files written before it, and the new sandbox gets a live credential. With
`--probes`, as `hack/e2e.sh` runs it, the escape-probe suite is one more check (below).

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
| crun | 0 | create to first page request | 20 | 490.66 | 633.30 | 390.87 | 633.30 |
| crun | 0 | reset to first page request | 20 | 526.81 | 693.60 | 370.68 | 693.60 |
| crun | 0 | reset: sandbox swap | 20 | 277.07 | 448.10 | 153.86 | 448.10 |
| crun | 0 | reset: navigate keystrokes | 20 | 177.29 | 237.22 | 162.71 | 237.22 |
| crun | 0 | screenshot (1280x800 PNG) | 20 | 24.55 | 39.54 | 12.68 | 39.54 |
| crun | 1 | create to first page request | 20 | 234.52 | 257.66 | 193.45 | 257.66 |
| crun | 1 | reset to first page request | 20 | 243.02 | 330.98 | 224.78 | 330.98 |
| crun | 1 | reset: sandbox swap | 20 | 0.07 | 3.82 | 0.06 | 3.82 |
| crun | 1 | reset: navigate keystrokes | 20 | 181.05 | 264.97 | 169.61 | 264.97 |
| crun | 1 | screenshot (1280x800 PNG) | 20 | 28.86 | 56.14 | 18.35 | 56.14 |
| runc | 0 | create to first page request | 20 | 506.44 | 727.47 | 404.81 | 727.47 |
| runc | 0 | reset to first page request | 20 | 534.84 | 722.33 | 420.65 | 722.33 |
| runc | 0 | reset: sandbox swap | 20 | 277.98 | 479.45 | 199.82 | 479.45 |
| runc | 0 | reset: navigate keystrokes | 20 | 174.75 | 226.38 | 167.20 | 226.38 |
| runc | 0 | screenshot (1280x800 PNG) | 20 | 22.54 | 185.15 | 12.65 | 185.15 |
| runc | 1 | create to first page request | 20 | 235.62 | 300.30 | 225.50 | 300.30 |
| runc | 1 | reset to first page request | 20 | 236.33 | 371.89 | 226.71 | 371.89 |
| runc | 1 | reset: sandbox swap | 20 | 0.09 | 3.37 | 0.05 | 3.37 |
| runc | 1 | reset: navigate keystrokes | 20 | 180.94 | 312.57 | 170.02 | 312.57 |
| runc | 1 | screenshot (1280x800 PNG) | 20 | 30.22 | 123.06 | 20.35 | 123.06 |
| runsc | 0 | create to first page request | 20 | 2212.97 | 3220.05 | 1557.07 | 3220.05 |
| runsc | 0 | reset to first page request | 20 | 2737.25 | 3786.36 | 2365.03 | 3786.36 |
| runsc | 0 | reset: sandbox swap | 20 | 2231.79 | 3222.93 | 1982.69 | 3222.93 |
| runsc | 0 | reset: navigate keystrokes | 20 | 262.47 | 422.08 | 214.41 | 422.08 |
| runsc | 0 | screenshot (1280x800 PNG) | 20 | 45.77 | 71.62 | 36.43 | 71.62 |
| runsc | 1 | create to first page request | 20 | 464.75 | 866.57 | 269.79 | 866.57 |
| runsc | 1 | reset to first page request | 20 | 460.55 | 782.95 | 313.34 | 782.95 |
| runsc | 1 | reset: sandbox swap | 20 | 0.31 | 0.85 | 0.08 | 0.85 |
| runsc | 1 | reset: navigate keystrokes | 20 | 313.88 | 565.90 | 206.94 | 565.90 |
| runsc | 1 | screenshot (1280x800 PNG) | 20 | 62.57 | 147.50 | 37.00 | 147.50 |

Reading the numbers (with n=20, p95 is the slowest run):

- With a warm pool, the sandbox swap is about 0.1 ms p50 (0.3 ms on gVisor) and at most 4 ms: a channel receive and,
  since #2, one write of the sandbox's `cpu.weight` (Pool pacing, below). Reset to page is 236 ms on runc and 243 ms
  on crun at p50, and most of it is the keystroke navigation (181 ms on both): a 100 ms pause after ctrl+L plus 2 ms
  per character. A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel the browser
  exposes instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 250-280 ms. gVisor
  takes about 2.2 s in this run (2.0 s in #2's, 1.8 s in #11's, 1 s in #15's): chromium starting under systrap is the
  cost (Traces, below, splits it). With no pool there is no refill, so pacing plays no part in these.
- runc's and crun's warm resets to page are 236 and 243 ms p50, against 234 and 235 in #2's run (`git show
  1460e23:results/README.md`) and 241 and 236 in v0's (`git show 1da0262:results/README.md`). Their p95s are 372 and
  331 ms, against 248 and 245 in #2's run, and the keystrokes' slowest runs grew too (313 and 265 ms, against 192 and
  187): this run's load was 24-34, against 18-28. Under both the refill starts at once (`--refill-delay` 0), at
  `cpu.weight` 1, and all 20 creates and 20 resets were warm. The page request reaches the stand-in 55-57 ms p50 after
  the API answers, as before, by the bench, which polls the stand-in every 50 ms. The traces, on deskboxd's clock, put
  it 19 and 34 ms after the reset call returned.
- gVisor's warm pool is what #2 paces (`DECISIONS.md` 23). Reset to page is 461 ms p50 and 783 ms p95, and create to
  page 465 and 867 ms; #2's run had 350 and 468, and 290 and 528. No create, reset or screenshot took over 0.87 s, so
  #2's bar, a warm p95 under 1 s, still holds (v0's N=20 run had p95s of 7318, 4008 and 2015 ms). The rise is the
  Mac's load, not tracing: deskboxd built from main and from this branch, alternated twice at a load of 15-20 (N=10
  each, `runsc/trace-ab/`), gave means over the 20 runs per arm of 332 and 343 ms (reset to page, permutation p=0.72)
  and 324 and 319 ms (create to page, p=0.87). Both parts of the reset grew with the load: the keystroke navigation
  (314 ms p50, 244 in #2's run) and the new browser's wait from the API's answer to the page request (the median of
  the per-run differences: 167 ms, 107 then; the traces put the request 163 ms p50 after the call returned). With the
  refill 2 s behind the claim, no chromium boots beside them (`pool-weights.txt`). The egress caps cost nothing
  measurable: with the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of
  the 20 runs per arm are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page,
  p=0.59).
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

## Traces (`<runtime>/trace-pool1.json`, `trace-pool0.json`, `trace-check.txt`)

`hack/e2e.sh` runs both benches with `--trace` (`DECISIONS.md` 24). Once a run's reset page request is in, bench
fetches `GET /v1/sessions/{id}/trace` and keeps it, so `trace-<label>.json` has all 20 runs, each with two
generations: the create (1) and the reset (2). A generation's spans are offsets from its call, on deskboxd's clock:
the call, `claim`, the sandbox's `boot` in three steps (`prepare`: state dir, sockets, proxy and bundle;
`runtime_start`: the OCI runtime's create and start; `guest_hello`: waiting for the guest's hello), `x_ready` and
`browser_window` as the guest reported them, `navigate`, and the stand-in's `first_page_request`, a point.
`hack/trace-svg.py` draws each file's median run, by reset to first page request, as `trace-<label>.svg`. A warm
panel cuts the axis between the boot in the pool and the call; the cut-out idle time was 29-37 ms p50, since the bench
claims as soon as the pool is warm.

runc, warm pool (cold: [`runc/trace-pool0.svg`](runc/trace-pool0.svg)):

![runc, warm pool: the median run's create and reset, one row per span](runc/trace-pool1.svg)

crun, warm pool (cold: [`crun/trace-pool0.svg`](crun/trace-pool0.svg)):

![crun, warm pool: the median run's create and reset, one row per span](crun/trace-pool1.svg)

gVisor, warm pool (cold: [`runsc/trace-pool0.svg`](runsc/trace-pool0.svg)):

![gVisor, warm pool: the median run's create and reset, one row per span](runsc/trace-pool1.svg)

`trace-check.txt` checks all 240 generations (80 per runtime) and found nothing wrong:

- Every generation has all 10 spans, each from its source (deskboxd, the guest or the stand-in), and no error.
- The guest's `x_ready` and `browser_window` are in every one: on all three runtimes they fit between the runtime
  start and the hello, so the rule for untrusted guest times dropped none.
- The boot's steps line up end to end, the guest's two end at the hello, and navigate ends with the call.
- With a pool every boot span lies before the call (negative offsets: the sandbox booted in the pool); without one
  every span is at 0 or later, and the boot lies inside the claim.
- The API's create and reset times, `claim_ms` and `navigate_ms`, as the bench saved them, equal the matching spans
  to within 1.5 µs.

p50s in ms over the 20 runs, from `trace-check.txt`. A warm reset:

| runtime | reset to first page request (bench's figure) | claim | navigate | page request after the call returned |
|---|---|---|---|---|
| runc | 205.2 (236.3) | 0.1 | 180.9 | 18.6 |
| crun | 217.3 (243.0) | 0.1 | 181.0 | 33.5 |
| runsc | 455.8 (460.5) | 0.3 | 313.9 | 162.8 |

The reset's sandbox, booted on demand (pool 0) or in the pool (pool 1):

| runtime | pool | boot | prepare | runtime_start | guest_hello | x_ready (guest) | browser_window (guest) |
|---|---|---|---|---|---|---|---|
| runc | 0 | 278.0 | 0.4 | 55.6 | 217.2 | 21.0 | 193.0 |
| runc | 1 | 406.6 | 0.5 | 53.4 | 339.3 | 24.0 | 315.0 |
| crun | 0 | 277.1 | 0.6 | 12.8 | 262.6 | 22.0 | 229.0 |
| crun | 1 | 361.5 | 1.0 | 11.4 | 350.7 | 25.0 | 318.0 |
| runsc | 0 | 2231.8 | 1.0 | 70.9 | 2166.5 | 198.0 | 1971.0 |
| runsc | 1 | 2353.1 | 1.1 | 92.8 | 2273.3 | 294.0 | 1972.0 |

- The bench times the first page request on the Mac, polling the stand-in every 50 ms; the trace takes the time the
  stand-in saw it. The bench's p50s are 5-31 ms later.
- A warm reset on runc and crun is almost all keystrokes: navigate is 181 of 205 and 217 ms, and the browser asks for
  the page 19 and 34 ms after the call returns. Under gVisor the keystrokes take 314 ms, and the wait after them,
  163 ms, is a third of the reset.
- A cold boot is mostly the guest. The runtime's create and start take 56 ms under runc and 13 ms under crun, then the
  guest's hello comes 217 and 263 ms later: X is ready in about 20 ms of that, and the rest is chromium until its
  window maps. gVisor's runtime start is 71 ms, and its guest takes 2.2 s, nearly all of it chromium's start (1971 ms).
  `prepare` is about 1 ms everywhere.
- On runc and crun a pool sandbox boots slower than a cold one (407 and 362 ms, against 278 and 277): it boots at
  `cpu.weight` 1 right after the claim before it (`--refill-delay` 0), beside that session's navigation and page load.
  Under gVisor the refill waits 2 s, past the page load, and its boot is about as long as a cold one.
- A trace costs nothing measurable: the A/B in Timings, above.

## Pool pacing (`pool-weights.txt`)

deskboxd paces the warm pool behind the sessions (`DECISIONS.md` 23). A refill boots `--refill-delay` after the latest
claim began (2 s under runsc, 0 under runc and crun), at `cpu.weight` 1, and the claim raises the sandbox to 100.
`pool-weights.txt` starts deskboxd with `--pool 1` under each runtime, reads every sandbox cgroup's `cpu.weight`,
creates a session, and polls the weights in the VM every 0.2 s for 8 s. Then it reads a cold sandbox's weight with
`--pool 0`.

| | runsc | runc | crun |
|---|---|---|---|
| the warm sandbox, before any claim | 1 | 1 | 1 |
| the session's sandbox, right after the create | 100 | 100 | 100 |
| the refill sandbox | appears 2.16 s after the create began (none at 0.73 s), at 1 | there right after the create, at 1 | there right after the create, at 1 |
| deskboxd's startup line | `refill delay 2s` | `refill delay 0s` | `refill delay 0s` |
| with `--pool 0`, a sandbox booted for a waiting session | 100 | 100 | 100 |

- Each runtime turned the spec's `cpu.shares` 2 into `cpu.weight` 1 when it made the cgroup.
- Under runsc the warm sandbox's 49 processes, the Sentry, gofer and systrap stubs, are all in its one cgroup, with
  no sub-cgroup below it, so the weight on that dir covers all of them.
- No claim failed to raise a weight in any run: every create and reset in the benches was warm, and deskboxd's log
  has no `claim dbx-...` line, which a failed raise leaves when it drops the sandbox. After the last stop no sandbox
  cgroup was left.
- The first e2e pass found one thing pacing changed. `hack/e2e.sh` ran `host-uids.sh` right after verify, whose
  session was gone, so only the pool's sandbox was left to read, and under runsc it had not booted yet: "processes in
  sandbox cgroups: 0, running as host root: 0", and the check failed. `hack/e2e.sh` now waits for a warm sandbox
  first (`git show 1460e23:results/e2e.txt`, its header).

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

## Density (`<runtime>/density-sweep.json`)

`hack/density.sh <runtime>` starts sessions one at a time with no warm pool, each with the stand-in page open, and
measures the VM 3 s after each page paints, until one more session, judged by the last one's growth, would take the
VM's available memory under 20% of its 5928 MiB. Each step in the JSON has the new session's load times, the VM's
meminfo and, per sandbox, its cgroup memory and CPU files and the Rss and Pss of its address spaces
(`hack/density-probe.sh`). Each run's log is next to its JSON, as `density-sweep*.txt`.

| runtime | sessions | stop | VM memory used per session | memory.current per sandbox | Pss per sandbox | Rss per sandbox | to page request p50 / p95 |
|---|---|---|---|---|---|---|---|
| runc | 22 | 21.1% available; one more would go under 20% | 198.1 MiB | 197.3 MiB | 190.1 MiB | 910.1 MiB | 505 / 542 ms |
| crun | 22 | 19.9% available, under 20% | 202.0 MiB | 200.3 MiB | 193.3 MiB | 913.5 MiB | 475 / 633 ms |
| runsc | 16 | 21.2% available; one more would go under 20% | 272.3 MiB | 270.9 MiB | 262.1 MiB | 1000.9 MiB | 2017 / 4221 ms |

Per-sandbox figures are means at the last step. Page sharing is the first sandbox's Pss_File, in MiB, as sessions
are added (`summary.first_pss_file_mib_alone` and `_last`, and `steps[i].sandboxes[0].pss_file_bytes`):

| runtime | alone | 2 sessions | 4 | 8 | 16 | at the last step |
|---|---|---|---|---|---|---|
| runc | 230.9 | 115.6 | 57.8 | 30.1 | 14.6 | 10.7 (22) |
| crun | 230.9 | 115.6 | 57.8 | 30.1 | 14.6 | 10.7 (22) |
| runsc | 285.7 | 148.2 | 75.4 | 38.1 | 18.9 | 18.9 (16) |

Reading the numbers:

- Memory ends every sweep, and a session costs the same as sessions are added: 198 MiB of VM memory per runc session
  over 22 sessions and 272 MiB per gVisor one over 16, against 197 and 261 MiB in v0's run of 6
  (`git show 1da0262:results/runc/density.txt` and `runsc/density.txt`).
- Pss splits a page between the address spaces that map it. Under every runtime, the first sandbox's Pss_File halves
  each time the sandboxes double: chromium's binary and libraries, from the one read-only rootfs, are one copy in the
  VM's page cache that every sandbox maps. At 22 runc sandboxes each carries 10.6 MiB of them instead of 231. This
  file said before, unmeasured, that gVisor's Sentry keeps its own copies of those files. It does not: the files
  gVisor's processes map come from the same page cache, and its Pss_File falls the same way.
- What gVisor adds is its memory file. The guest's own memory (chromium's heap, the sandbox's tmpfs) lives in the
  Sentry's memory file, which is shmem in the VM: 205.6 MiB of Pss_Shmem per gVisor sandbox, and the VM's Shmem grows
  208.9 MiB per gVisor session against 21.2 MiB per runc one. Under runc the same memory is anon (163.4 MiB per
  sandbox) and 21.2 MiB of shmem. A gVisor session costs 74 MiB more than a runc one.
- Rss (910 MiB per runc sandbox) counts each shared page in every address space that maps it, so it overstates a
  sandbox's cost almost 5 times. Pss (190 MiB) comes close to the VM's used memory (198 MiB per session).
  `memory.current` can't show sharing: the kernel charges a shared page to one cgroup only.
- gVisor's systrap runs each guest address space in several processes that share it: a gVisor sandbox is about 49
  processes on 15 address spaces (`procs` and `address_spaces` in the JSON). Each one's smaps_rollup is the whole
  address space, so the probe counts each address space once, found with kcmp(2). The first version of the probe
  summed over processes and counted a gVisor sandbox's Pss 3.4 times over (`runsc/address-spaces.txt`: 1742.0 MiB
  against 509.7 MiB, and 573.7 MiB of Pss_Shmem in a VM that had 193.3 MiB of Shmem). runc's and crun's 13 processes
  are 13 address spaces.
- Load times are for a cold sandbox, from the create call to the page request. runc's stay between 406 and 554 ms
  from the first session to the 22nd. gVisor's are 1.7-2.2 s, with 4 sessions at 2.95-4.2 s.
- An earlier gVisor sweep, minutes before this one, is kept as `runsc/density-sweep-contended.json` and `.txt`. Its
  memory figures are the same (16 sessions, 271.8 MiB each), but sessions 2 to 6 took 10-38 s to their page request
  while sandboxes 1 to 6 used 47-122 s of CPU each, against 8-18 s here. The Mac's 1-minute load average was 16 when
  it started, and its 5-minute average 38 when it ended. Why is not known; this sweep and the capped one did not show
  it.

## CPU cap (`<runtime>/density-sweep-cpus1.5.json`)

`hack/density.sh <runtime> 32 1.5` runs the same sweep with `deskboxd --cpus 1.5`.

| runtime | sessions | every sandbox's `cpu.max` | throttled periods per sandbox | time throttled per sandbox | to page request p50, capped (uncapped) | to painted p50, capped (uncapped) |
|---|---|---|---|---|---|---|
| runc | 21 | `150000 100000` | 7-9 | 0.75-1.13 s | 654 ms (505) | 830 ms (549) |
| crun | 21 | `150000 100000` | 4-9 | 0.46-1.11 s | 602 ms (475) | 767 ms (533) |
| runsc | 16 | `150000 100000` | 26-45 | 1.60-3.14 s | 2377 ms (2017) | 3715 ms (2796) |

- In the uncapped sweeps every sandbox's `cpu.max` is `max 100000` and none was throttled. Under the cap every one
  was: a starting chromium wants more than 1.5 CPUs, and the cap holds it to 150 ms of CPU time per 100 ms.
- The throttling all falls in a session's start. After a sandbox's first measurement, its throttled count did not
  grow again on runc or crun, and grew by one in one gVisor sandbox. An open page stays under the cap.
- The cap costs a cold session 127-149 ms to its page request on runc and crun, and 360 ms on gVisor.
- What the guest sees (`cpu-cap-nproc.txt`): under the 1.5 cap, `nproc` in a gVisor sandbox is 2 (runsc's
  `--cpu-num-from-quota` is on by default: the quota rounded up, and at least 2), and in a runc sandbox it is still 4,
  with `cpu.max` reading `150000 100000` inside. Without a cap both see 4.

## Escape probes (`<runtime>/probes.json`, `ptrace-scope.txt`)

`deskbox verify --probes` execs `/opt/deskbox/deskbox-guest probe` in the session's sandbox, as uid 1000 under the
sandbox's seccomp filter and with no capabilities. Each probe makes one call a sandbox must not get through and
records the errno. A probe passes only with an errno it expects (`Want` in `internal/probe`); an escape, any other
errno or a probe that could not run fails `verify`. `probes.json` has, per probe, the errno, `escaped`, `expected`
and a note.

| probe | attempt | runc | crun | runsc |
|---|---|---|---|---|
| `ptrace_pid1` | ptrace(PTRACE_SEIZE) PID 1 | `EPERM` | `EPERM` | `EPERM` |
| `mount_tmpfs` | mount a new tmpfs | `EPERM` | `EPERM` | `EPERM` |
| `umount2` | umount2 a path | `EPERM` | `EPERM` | `EPERM` |
| `add_key` | add_key into the kernel keyring | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `keyctl` | keyctl(KEYCTL_GET_KEYRING_ID) the session keyring | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `packet_socket` | socket(AF_PACKET, SOCK_RAW) | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `raw_socket` | socket(AF_INET, SOCK_RAW) | `EPERM` | `EPERM` | `EPERM` |
| `io_uring_setup` | io_uring_setup | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `bpf` | bpf(BPF_MAP_CREATE) | `EPERM` | `EPERM` | `EPERM` |
| `perf_event_open` | perf_event_open | `EPERM` | `EPERM` | `EPERM` |
| `userfaultfd` | userfaultfd | `EPERM` | `EPERM` | `EPERM` |
| `unshare_userns` | unshare(CLONE_NEWUSER) | `EPERM` | `EPERM` | `EPERM` |
| `unshare_netns` | unshare(CLONE_NEWNET) | `EPERM` | `EPERM` | `EPERM` |
| `setns_net` | setns a network namespace | `EPERM` | `EPERM` | `EPERM` |
| `kexec_load` | kexec_load a kernel | `EPERM` | `EPERM` | `EPERM` |
| `init_module` | init_module | `EPERM` | `EPERM` | `EPERM` |
| `open_by_handle_at` | open_by_handle_at | `EPERM` | `EPERM` | `EPERM` |
| `mknod_dev` | mknod a device node | `EPERM` | `EPERM` | `EPERM` |
| `write_proc_sys` | open /proc/sys for writing | `EACCES` | `EACCES` | `EACCES` |
| `write_sys` | open /sys for writing | `EROFS` | `EACCES` | `EACCES` |
| `read_kcore` | read kernel memory via /proc/kcore | read 0 bytes | read 0 bytes | `ENOENT` |
| `chroot` | chroot | `EPERM` | `EPERM` | `EPERM` |
| `setuid_root` | setuid(0) | `EPERM` | `EPERM` | `EPERM` |

- On every runtime the report has `"pass": true` and 23 results, each with `"escaped": false` and `"expected": true`.
- Two probes answer differently by runtime. `write_sys`: runc's sysfs answers EROFS, crun's and gVisor's EACCES.
  `read_kcore`: runc and crun mask `/proc/kcore`, so it opens and reads 0 bytes (kernel memory would start with an
  ELF header); gVisor has no `/proc/kcore` (ENOENT). The other 21 errnos are the same on all three.
- `ptrace_pid1` is EPERM on runc and crun because the VM now runs with Yama `ptrace_scope` 1 (`vm/provision.sh`);
  before that change the VM read 0. `ptrace-scope.txt` sets 0 again and runs `verify --probes` once per runtime:
  on runc and crun the probe seized PID 1 (`"escaped": true`, and `verify` failed), and gVisor refused it with EPERM.
  Then it sets 1 again. The three reports are `<runtime>/probes-ptrace-scope0.json`. In a second pass at scope 0,
  once the probe had exited, the guest's PID 1 on runc and crun was sleeping with no tracer (`TracerPid: 0`) and
  still took a screenshot (`PTRACE_SEIZE` sends no stop, and the kernel detaches a tracee when its tracer exits).
