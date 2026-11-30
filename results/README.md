# Results

The checks, timings and traces were produced by `N=20 hack/e2e.sh <runtime>` for runc, crun and runsc on 2026-11-30,
after navigation over chromium's DevTools pipe in #1, merged with everything before it (the tracing from #14, the pool
pacing from #2, the session recording from #11, the escape probes from #15, the egress caps from #8 on at their
defaults, no CPU cap); the log is [`e2e.txt`](e2e.txt). Each runtime ran on its own, once the Mac's load average was
under 30 (1 min) and 35 (5 min), to be redone if it was 35 or more at the end; none was. The trace checks are
[`trace-check.txt`](trace-check.txt), and a live look at the DevTools path, [`devtools-path.txt`](devtools-path.txt),
ran just before, on the same commit (DevTools navigation, below). An A/B of deskboxd with and without tracing under
gVisor, from #14's run, is [`runsc/trace-ab/ab.txt`](runsc/trace-ab/ab.txt) (Traces, below). The live weight check,
[`pool-weights.txt`](pool-weights.txt), is from #2's run. Two full runs of #15's commit, while the load rose to 58 and
45, are in [`e2e-contended.txt`](e2e-contended.txt): in the first a gVisor page never loaded, and the second made cold
starts on runc and gVisor 2.5 to 3.6 times slower. The density sweeps were produced by `hack/density.sh <runtime>` and
`hack/density.sh <runtime> 32 1.5` the same day, on #13's code; each one's log is next to its JSON. All of it ran in
the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB, Debian 13, kernel 6.12.115. Raw
data per runtime in `results/<runtime>/`. The Mac also ran other workflows' VMs: its load average was 12-24 during
these runs (first and last lines of each in `e2e.txt`), against 24-34 in #14's run and 18-28 in #2's, and 16-38 during
the sweeps.

## Checks

| runtime | demo (`demo/demo.json`) | isolation (`verify.json`) | escape probes (`probes.json`) | host uids (`host-uids.txt`) | cgroups left (`cgroups-left.txt`) |
|---|---|---|---|---|---|
| runc | 15/15 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |
| crun | 15/15 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |
| runsc (gVisor, systrap) | 15/15 | 19/19 | 23/23 refused as expected | no sandbox process is host root | 0 |

`demo` is the scripted driver: open the stand-in page, look until the text box is painted, type with no click (the
page, not the address bar, must have the keyboard), click, select all, type, confirm the page received the text, reload
(cookie set), navigate to a host off the allowlist (refused), reset, confirm the fresh browser has no cookie. Create
and reset must each report that they opened the page over DevTools (`timing.devtools`), so a browser whose pipe does
not work fails the demo instead of quietly typing every URL. Screenshots `01-page.png` ... `05-after-reset.png` are in
each `demo/`.

With `--record`, as `hack/e2e.sh` runs it, the demo also records the session from just after create to the end
(`DECISIONS.md` 22). `recording.gif` is a screenshot every 250 ms (4 fps), halved to 640x400; a frame holds only what
changed since the last one, and a screenshot that changed nothing adds none. `trace.jsonl` is every action and reset
the demo made, one JSON object per line: the action in the API's field names, when it started (`t_ms`, on the GIF's
clock) and how long it took (`ms`). Two checks judge it: the recording was made, with at least 2 frames, and nothing
was cut; and no gap between screenshots passed 1000 ms (4 capture intervals). The figures are in the detail of those
two checks in `demo.json`.

| runtime | achieved fps | longest gap | covers | screenshots | GIF frames | dropped | trace lines | `recording.gif` |
|---|---|---|---|---|---|---|---|---|
| runc | 4.54 | 258 ms | 1.32 s | 6 | 4 | 0 | 15 | 24.5 KB |
| crun | 4.11 | 264 ms | 1.46 s | 6 | 5 | 0 | 15 | 26.1 KB |
| runsc | 4.06 | 419 ms | 4.43 s | 18 | 9 | 0 | 19 | 26.6 KB |

- The GIF plays in real time: its frame delays add up to what the recording covers, to within 5 ms (1320, 1460 and
  4430 ms).
- runc's and crun's demos are shorter than in #14's run (1.32 and 1.46 s, against 2.01 and 1.88), because their
  navigates are: the off-list navigate took 4, 4 and 9 ms on runc, crun and gVisor (`trace.jsonl`), against 197, 190
  and 251 ms typed, and the reset 8, 7 and 205 ms, against 174, 181 and 319. With fewer screenshots in them, runc's
  and crun's recordings have 4 and 5 frames. gVisor's demo (4.43 s, against 4.55) is mostly a 2.2 s wait for the
  pool's refill before the reset.
- Each trace has every action of the demo in order (screenshot, type, mouse_move, left_click, key, type,
  cursor_position, key, navigate, reset) and none of the recorder's own screenshots. None failed or was cut. gVisor's
  is longer because its text box took 6 screenshots to appear, against 2 on runc and crun.
- In #11's run the reload had not painted under gVisor when the demo took `03-reloaded.png`, 0.3 s after F5 (`git
  show 9f912b8:results/runsc/demo/03-reloaded.png`). In #2's, #14's and this run it had: `runsc/demo/03-reloaded.png`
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
part spent getting a ready sandbox (taking one from the pool, or booting one). "navigate" is the guest opening the URL
with `Page.navigate` over the browser's DevTools pipe, until the browser answers, which it does once the page's
response starts (`DECISIONS.md` 25); in #14's run and before, it was ctrl+L, typing the URL and Return through XTEST.
Every create and reset in these benches went over DevTools (`devtools_counts` in each `bench-*.json`: 20 and 20). Pool
1 waits for the pool to refill before each create and reset; pool 0 boots every sandbox on demand.

| runtime | pool | measurement | n | p50 ms | p95 ms | min | max |
|---|---|---|---|---|---|---|---|
| crun | 0 | create to first page request | 20 | 272.06 | 708.25 | 184.10 | 708.25 |
| crun | 0 | reset to first page request | 20 | 298.98 | 442.67 | 215.76 | 442.67 |
| crun | 0 | reset: sandbox swap | 20 | 250.80 | 381.96 | 191.98 | 381.96 |
| crun | 0 | reset: navigate | 20 | 41.31 | 62.81 | 20.64 | 62.81 |
| crun | 0 | screenshot (1280x800 PNG) | 20 | 28.99 | 57.37 | 10.71 | 57.37 |
| crun | 1 | create to first page request | 20 | 16.95 | 25.19 | 10.46 | 25.19 |
| crun | 1 | reset to first page request | 20 | 22.38 | 33.09 | 12.74 | 33.09 |
| crun | 1 | reset: sandbox swap | 20 | 0.07 | 1.61 | 0.04 | 1.61 |
| crun | 1 | reset: navigate | 20 | 19.45 | 30.22 | 11.40 | 30.22 |
| crun | 1 | screenshot (1280x800 PNG) | 20 | 28.29 | 54.57 | 12.36 | 54.57 |
| runc | 0 | create to first page request | 20 | 195.50 | 274.73 | 164.94 | 274.73 |
| runc | 0 | reset to first page request | 20 | 206.64 | 265.09 | 168.98 | 265.09 |
| runc | 0 | reset: sandbox swap | 20 | 186.85 | 238.71 | 148.11 | 238.71 |
| runc | 0 | reset: navigate | 20 | 17.80 | 40.01 | 13.92 | 40.01 |
| runc | 0 | screenshot (1280x800 PNG) | 20 | 22.89 | 40.31 | 8.62 | 40.31 |
| runc | 1 | create to first page request | 20 | 20.11 | 44.83 | 8.61 | 44.83 |
| runc | 1 | reset to first page request | 20 | 22.75 | 48.51 | 12.18 | 48.51 |
| runc | 1 | reset: sandbox swap | 20 | 0.09 | 1.77 | 0.04 | 1.77 |
| runc | 1 | reset: navigate | 20 | 20.84 | 41.71 | 10.62 | 41.71 |
| runc | 1 | screenshot (1280x800 PNG) | 20 | 27.40 | 48.52 | 14.09 | 48.52 |
| runsc | 0 | create to first page request | 20 | 1682.65 | 2702.36 | 1055.90 | 2702.36 |
| runsc | 0 | reset to first page request | 20 | 2249.48 | 3679.52 | 1587.14 | 3679.52 |
| runsc | 0 | reset: sandbox swap | 20 | 1985.52 | 2947.07 | 1378.35 | 2947.07 |
| runsc | 0 | reset: navigate | 20 | 221.96 | 725.61 | 84.67 | 725.61 |
| runsc | 0 | screenshot (1280x800 PNG) | 20 | 50.03 | 152.86 | 31.15 | 152.86 |
| runsc | 1 | create to first page request | 20 | 206.21 | 595.98 | 105.20 | 595.98 |
| runsc | 1 | reset to first page request | 20 | 198.02 | 434.82 | 83.58 | 434.82 |
| runsc | 1 | reset: sandbox swap | 20 | 0.10 | 0.34 | 0.06 | 0.34 |
| runsc | 1 | reset: navigate | 20 | 195.49 | 431.61 | 80.74 | 431.61 |
| runsc | 1 | screenshot (1280x800 PNG) | 20 | 48.22 | 286.08 | 27.36 | 286.08 |

Reading the numbers (with n=20, p95 is the slowest run):

- With a warm pool, the sandbox swap is about 0.1 ms p50 and at most 2 ms: a channel receive and, since #2, one write
  of the sandbox's `cpu.weight` (Pool pacing, below). Reset to page is 23 ms on runc and 22 ms on crun at p50, and 49
  and 33 ms at p95, against 236 and 243 ms p50 in #14's run, when navigate typed the URL: 181 ms on both, a 100 ms
  pause after ctrl+L plus 2 ms per character (`DECISIONS.md` 11). Navigate over DevTools is 21 and 19 ms p50. #1's
  bar, a warm reset to page under 100 ms p50 on runc, holds, at p95 too.
- The bench polls the stand-in as soon as the call returns, then every 50 ms. Navigate now returns only once the page's
  response has started, so the first poll already finds the request, and the bench's figure is the API's time plus
  that poll. On deskboxd's clock the request came 3-4 ms before the reset call returned on runc and crun (Traces,
  below). In #14's run it came 19 and 34 ms after.
- gVisor's warm reset to page is 198 ms p50 and 435 ms p95, and create to page 206 and 596 ms; #14's run had 461 and
  783, and 465 and 867 ms. No create, reset or screenshot took over 0.6 s, so #2's bar, a warm p95 under 1 s, still
  holds. Navigate is 195 ms p50 under gVisor, against 21 on runc: the stand-in has the request at 115 ms, on deskboxd's
  clock, and the browser's answer to `Page.navigate` comes 69 ms after that (Traces, below). The bench claims a pool
  sandbox about 20 ms after its hello, so every navigate here is a freshly started chromium's first; in the live check
  a reset 1 s after the pool refilled navigated in 22 ms, and the next navigate, off the allowlist, in 19 ms
  (`devtools-path.txt`), one sample each.
- Without a pool, the sandbox swap is the boot: 187 ms p50 on runc, 251 on crun and 1986 on gVisor, against 278, 277
  and 2232 ms in #14's run, though that boot now also holds the guest's DevTools attach (12-29 ms on runc and crun,
  190-195 ms under gVisor: Traces, below). This run's Mac load was lower, 12-24 against 24-34, and the run does not
  separate the load from the new start page (`data:,` instead of `about:blank`), so the drop is not claimed for this
  change. With no pool there is no refill, so pacing plays no part in these. A cold navigate is 18, 41 and 222 ms
  p50.
- History: runc's and crun's warm resets to page were 236 and 243 ms p50 in #14's run, 234 and 235 in #2's (`git show
  1460e23:results/README.md`) and 241 and 236 in v0's (`git show 1da0262:results/README.md`), most of it keystrokes.
  gVisor's warm reset was 461, 350 and 477 ms p50, with a p95 of 7318 ms in v0's run before #2's pacing. #14's
  A/B showed that tracing costs nothing measurable: deskboxd built from main and from #14, alternated twice at a load
  of 15-20 (N=10 each, `runsc/trace-ab/`), gave means over the 20 runs per arm of 332 and 343 ms (reset to page,
  permutation p=0.72) and 324 and 319 ms (create to page, p=0.87). The egress caps cost nothing measurable either:
  with the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of the 20 runs
  per arm are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page, p=0.59).
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

## Traces (`<runtime>/trace-pool1.json`, `trace-pool0.json`, `trace-check.txt`)

`hack/e2e.sh` runs both benches with `--trace` (`DECISIONS.md` 24). Once a run's reset page request is in, bench
fetches `GET /v1/sessions/{id}/trace` and keeps it, so `trace-<label>.json` has all 20 runs, each with two
generations: the create (1) and the reset (2). A generation's spans are offsets from its call, on deskboxd's clock:
the call, `claim`, the sandbox's `boot` in three steps (`prepare`: state dir, sockets, proxy and bundle;
`runtime_start`: the OCI runtime's create and start; `guest_hello`: waiting for the guest's hello), `x_ready`,
`browser_window` and, since #1, `devtools_attach` (the guest attaching to the tab, which it does before its hello) as
the guest reported them, `navigate`, and the stand-in's `first_page_request`, a point. `hack/trace-svg.py` draws each
file's median run, by reset to first page request, as `trace-<label>.svg`. A warm panel cuts the axis between the boot
in the pool and the call; the cut-out idle time was 19-37 ms p50, since the bench claims as soon as the pool is warm.

runc, warm pool (cold: [`runc/trace-pool0.svg`](runc/trace-pool0.svg)):

![runc, warm pool: the median run's create and reset, one row per span](runc/trace-pool1.svg)

crun, warm pool (cold: [`crun/trace-pool0.svg`](crun/trace-pool0.svg)):

![crun, warm pool: the median run's create and reset, one row per span](crun/trace-pool1.svg)

gVisor, warm pool (cold: [`runsc/trace-pool0.svg`](runsc/trace-pool0.svg)):

![gVisor, warm pool: the median run's create and reset, one row per span](runsc/trace-pool1.svg)

`trace-check.txt` checks all 240 generations (80 per runtime) and found nothing wrong:

- Every generation has all 11 spans, each from its source (deskboxd, the guest or the stand-in), and no error.
- The guest's `x_ready`, `browser_window` and `devtools_attach` are in every one: on all three runtimes they fit, in
  order, between the runtime start and the hello, so the rule for untrusted guest times dropped none.
- The boot's steps line up end to end, the guest's three end at the hello, and navigate ends with the call.
- The bench saw all 20 creates and 20 resets of every file navigate over DevTools (`devtools_counts`).
- With a pool every boot span lies before the call (negative offsets: the sandbox booted in the pool); without one
  every span is at 0 or later, and the boot lies inside the claim.
- The API's create and reset times, `claim_ms` and `navigate_ms`, as the bench saved them, equal the matching spans
  to within 1.5 µs.

p50s in ms over the 20 runs, from `trace-check.txt`. A warm reset:

| runtime | reset to first page request (bench's figure) | claim | navigate | page request before the call returned |
|---|---|---|---|---|
| runc | 17.0 (22.7) | 0.1 | 20.8 | 3.1 |
| crun | 14.6 (22.4) | 0.1 | 19.5 | 3.6 |
| runsc | 114.9 (198.0) | 0.1 | 195.5 | 69.0 |

The reset's sandbox, booted on demand (pool 0) or in the pool (pool 1):

| runtime | pool | boot | prepare | runtime_start | guest_hello | x_ready (guest) | browser_window (guest) | devtools_attach (guest) |
|---|---|---|---|---|---|---|---|---|
| runc | 0 | 186.8 | 0.6 | 40.0 | 148.2 | 12.0 | 124.0 | 14.0 |
| runc | 1 | 266.2 | 0.3 | 48.1 | 210.1 | 18.0 | 170.0 | 19.0 |
| crun | 0 | 250.8 | 0.6 | 9.7 | 238.8 | 19.0 | 190.0 | 29.0 |
| crun | 1 | 203.0 | 0.3 | 7.5 | 196.6 | 33.0 | 147.0 | 17.0 |
| runsc | 0 | 1985.5 | 1.1 | 57.6 | 1924.1 | 183.0 | 1498.0 | 195.0 |
| runsc | 1 | 1383.7 | 0.7 | 40.1 | 1347.8 | 84.0 | 1080.0 | 183.0 |

- The bench times the first page request on the Mac, polling the stand-in once the call returns and every 50 ms after;
  the trace takes the time the stand-in saw it. The bench's p50s are 3-14 ms later on runc and crun, and 76-96 ms
  under gVisor, where the call returns about 70 ms after the request.
- A warm reset on runc and crun is now one DevTools navigate: 21 and 19 ms, with the page request 3-4 ms before its
  end. In #14's run navigate was 181 of 205 and 217 ms, keystrokes, and the request came 19 and 34 ms after the call.
  Under gVisor navigate is 195 ms, and the request comes at 115 ms: the browser answers `Page.navigate` 69 ms after
  the stand-in has the request. In #14's run the keystrokes took 314 ms and the request came 163 ms after them.
- A cold boot is mostly the guest. The runtime's create and start take 40 ms under runc and 10 ms under crun, then the
  guest's hello comes 148 and 239 ms later: X is ready in 12-19 ms, chromium takes 124 and 190 ms to map its window,
  and the DevTools attach 14 and 29 ms. gVisor's runtime start is 58 ms, and its guest takes 1.9 s: 1.5 s of
  chromium's start and 195 ms of attach. `prepare` is about 1 ms everywhere.
- The attach is what #1 adds to every boot, before the hello: 12-29 ms p50 on runc and crun, 183-205 ms under
  gVisor. A warm claim never waits for it; a cold create or reset does. Before #1 the hello left as the window mapped,
  and deskboxd placed the guest's times by counting back from it. The attach broke that, so the hello now says when the
  guest sent it (`DECISIONS.md` 25).
- On runc a pool sandbox booted slower than a cold one (266 ms against 187): it boots at `cpu.weight` 1 right after
  the claim before it (`--refill-delay` 0), beside that session's page load. On crun it did not (203 against 251); in
  #14's run it had on both (407 and 362 against 278 and 277). Under gVisor the refill waits 2 s, past the page load,
  and its boot (1.38 s) was shorter than a cold one (1.99 s).
- A trace costs nothing measurable: #14's A/B in Timings, above.

## DevTools navigation (`devtools-path.txt`)

deskbox-guest opens http and https URLs with `Page.navigate` over chromium's `--remote-debugging-pipe`, two anonymous
pipes on the browser's fds 3 and 4, and types anything else (`DECISIONS.md` 25). `devtools-path.txt` starts deskboxd
with a warm pool under each runtime, creates a session on the stand-in page, resets it, navigates it to a host off the
allowlist and then to a bare host name, and reads the guest logs of the live sandboxes. Then, by exec in the session's
sandbox, it lists every process that holds either of the browser's two pipes.

| | runc | crun | runsc |
|---|---|---|---|
| the guest's attach at boot (`devtools: attached to the tab in`): the session's sandbox, the pool's | 17.6, 13.3 ms | 25.0, 14.3 ms | 126.7 ms, not yet |
| create, then reset: `timing.devtools`, `navigate_ms` | true, 15.2; true, 15.1 | true, 10.3; true, 8.7 | true, 169.0; true, 21.7 |
| navigate to `http://other.deskbox.test/` (off the allowlist: over DevTools) | 6.8 ms | 5.5 ms | 19.4 ms |
| navigate to `app.deskbox.test` (a bare host name: typed) | 145.1 ms | 142.2 ms | 179.6 ms |
| processes holding the pipe | the guest (PID 1) and chromium's browser process | the same | the same |

- The session's sandbox logged `navigate: devtools in ...` for the reset's navigate and the off-list one. No sandbox
  logged `typing the url` or `navigate types urls`, the two lines the fallback leaves; a bare host name is typed by
  design and logs nothing.
- The browser process is `/usr/lib/chromium/chromium`: Debian's `/usr/bin/chromium` is a shell script that execs it,
  and fds 3 and 4 pass through. The guest holds the other ends (fds 9 and 10, or 10 and 11 under gVisor). None of the
  sandbox's other 10 to 12 processes (renderers, zygotes, the GPU, network and storage processes, crashpad handlers,
  Xvfb) holds either pipe.
- A bare host name still goes through the address bar, at the keyboard's cost (142-180 ms), because what it means is
  the omnibox's call.
- The pool's refill under runsc had not logged its attach yet when the logs were read: it boots 2 s after the claim.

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
