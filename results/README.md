# Results

The checks, timings and traces were produced by `N=20 hack/e2e.sh <runtime>` for runc, crun, runsc and firecracker on
2026-12-01 (UTC), on main after #5 (b93bb1e), with every change of the roadmap so far merged: the egress caps on at
their defaults, no CPU cap and no snapshots (#31). The log is [`e2e.txt`](e2e.txt). Each runtime ran on its own, once
the Mac's load average was under 30 (1 min) and 35 (5 min), and was run again if it was 35 or more at the end; the
runs that were redone, and why, are at the end of `e2e.txt`. The trace checks, [`trace-check.txt`](trace-check.txt),
and the figures this file reads from each runtime's files, [`figures.txt`](figures.txt), ran just after, on the same
commit. The density sweeps for runc and runsc, `hack/density.sh <runtime>`, ran the same day on the same commit; each
one's log is next to its JSON. All of it ran in the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro,
4 vCPUs, 6 GiB, Debian 13, kernel 6.12.118, with Firecracker v1.18.0 and the 6.18.62 guest kernel
`image/build-kernel.sh` made. Raw data per runtime in `results/<runtime>/`. The Mac also ran other workflows' VMs: its
load average was 25-29 during the container runs and 14 during Firecracker's (first and last lines of each in
`e2e.txt`), against 10-18 in #7's run, the last N=20 run of the containers, and 21-33 in #4's run of Firecracker
(N=10). A run's timings move with that load (Timings, below).

Older evidence comes from the run of the change it was made for, and each section below says which run it reads:
[`rootfs.txt`](rootfs.txt) and [`nss-trust.txt`](nss-trust.txt) (#7); [`devtools-path.txt`](devtools-path.txt) (#1);
[`pool-weights.txt`](pool-weights.txt) (#2); [`runsc/trace-ab/`](runsc/trace-ab/ab.txt) (#14);
[`runsc/caps-ab/`](runsc/caps-ab/ab.txt) and [`runc/egress-caps.txt`](runc/egress-caps.txt) (#8);
[`api-socket.txt`](api-socket.txt) (#12); [`ptrace-scope.txt`](ptrace-scope.txt) and
[`e2e-contended.txt`](e2e-contended.txt), two full runs of #15's commit while the load rose to 58 and 45 (#15); and
crun's density sweep, the 1.5-CPU sweeps, [`cpu-cap-nproc.txt`](cpu-cap-nproc.txt) and
[`runsc/address-spaces.txt`](runsc/address-spaces.txt) (#13). In `firecracker/`, everything but the files `hack/e2e.sh`
writes and `snapshot/` is from #4's day: the kernel ([`firecracker/kernel.txt`](firecracker/kernel.txt)) and its A/B
([`firecracker/ab/kernel-ab.txt`](firecracker/ab/kernel-ab.txt)), the containers' regression on #4's code
([`firecracker/regression/`](firecracker/regression/regression.txt)), [`firecracker/umask.txt`](firecracker/umask.txt),
[`firecracker/review-tests.txt`](firecracker/review-tests.txt) and
[`firecracker/vm-crash.txt`](firecracker/vm-crash.txt); the vCPU and `quiet` A/Bs in `firecracker/ab/`,
[`firecracker/vmm.txt`](firecracker/vmm.txt) and [`firecracker/vsock-halfclose.txt`](firecracker/vsock-halfclose.txt)
are from the day of #4's first run too, on Firecracker's CI kernel. #4's own e2e logs are in git (`git show
8fb70d1:results/firecracker/e2e.txt`, at a load of 21-33, and `git show 1eae1e2:results/firecracker/e2e.txt`, its
first run at 9.1-9.3 on the CI kernel).

Firecracker snapshots' results (`firecracker/snapshot/`, #5) come from #5's final code (76f1552) on 2026-11-30:
`N=10 hack/e2e.sh firecracker-snapshot` and, since its demo stops it, its later steps one by one
([`firecracker/snapshot/e2e.txt`](firecracker/snapshot/e2e.txt)), and the restore, memory and fault measurements,
each started once the Mac's load average was under 30 (1 min) and 35 (5 min) and each with its load in its file
(Firecracker snapshots, below). The regression of the other runtimes on the same code, `N=10 hack/e2e.sh runc crun
runsc firecracker`, is in [`firecracker/snapshot/regression/`](firecracker/snapshot/regression/e2e.txt).

Clone hygiene's results (`firecracker/snapshot/hygiene/`, #6) come from #6's integrated code (d8b05d8) on 2026-12-01:
`N=10 hack/e2e.sh firecracker-snapshot`, its later steps one by one, verify again after a retake, the restore
timings, two clones side by side and a fresh chromium's start, each started once the Mac's load average was under 30
(1 min) and 35 (5 min) ([`firecracker/snapshot/hygiene/e2e.txt`](firecracker/snapshot/hygiene/e2e.txt)), and the
booted microVMs' regression on the same code
([`firecracker/snapshot/hygiene/regression/`](firecracker/snapshot/hygiene/regression/e2e.txt)). The A/Bs of a
clone's first page, `before.txt`, `after.txt` and `kernel-rng.txt` there are from the build agent's run of a622cbe,
the same restore code (Clone hygiene, below).

## Checks

| runtime | demo (`demo/demo.json`) | isolation (`verify.json`) | escape probes (`probes.json`) | host uids (`host-uids.txt`) | cgroups left (`cgroups-left.txt`) |
|---|---|---|---|---|---|
| runc | 17/17 | 26/26 | 23/23 refused as expected | no sandbox process is host root | 0 |
| crun | 17/17 | 26/26 | 23/23 refused as expected | no sandbox process is host root | 0 |
| runsc (gVisor, systrap) | 17/17 | 26/26 | 23/23 refused as expected | no sandbox process is host root | 0 |
| firecracker (microVM) | 17/17 | 27/27 | 23/23 refused as expected | no sandbox process is host root | 0 |
| firecracker, snapshot (clones, `firecracker/snapshot/`) | stopped at the first page: "text box never painted" | 27/27 | 23/23 refused as expected | no sandbox process is host root | 0 |
| firecracker, snapshot, #6 (clones, `firecracker/snapshot/hygiene/`) | stopped at the first page: "text box never painted" | 29/29, and 29/29 after a retake | 23/23 refused as expected | no sandbox process is host root | 0 |

Since #4, verify has two more checks: Yama ptrace scope 1, on every runtime, and for a microVM the pids limit as the
session user's RLIMIT_NPROC (`DECISIONS.md` 27), so it has 26 for a container and 27 for a microVM; since #6, 29 for a
clone, which must draw its own randomness from the kernel and have deskboxd's clock (Clone hygiene, below). In every
bench file every create and reset navigated over DevTools, and with a pool every one was warm (`devtools_counts` and
`warm_counts`: 20 and 20 each).

Firecracker's kept run is its third. In the first, every check of the demo passed but "recording held its rate": the
reset took 1.5 s, 355 ms of it the claim and 1120 ms the navigate, and the recording's screenshot behind it left a
1.36 s gap, over the 1 s limit. #5's regression run failed the same check once, behind a 1.1 s navigate. The second
passed every check and ended at a load of 55, in a burst that took five warm creates and resets to 1.3-2.5 s and five
cold ones to 21-28 s, so it was run again. The regression runs on #4's code
([`firecracker/regression/`](firecracker/regression/regression.txt), demo without `--record`: 15/15) and on #5's
([`firecracker/snapshot/regression/`](firecracker/snapshot/regression/e2e.txt)) passed the same checks. The first
snapshot row is from #5's run and is read in Firecracker snapshots, below; the second is #6's, read in Clone hygiene.

`demo` is the scripted driver: open the stand-in page, look until the text box is painted, type with no click (the
page, not the address bar, must have the keyboard), click, select all, type, confirm the page received the text, reload
(cookie set), navigate to a host off the allowlist (refused), reset, confirm the fresh browser has no cookie, then open
`https://app.deskbox.test/`: the stand-in must see an HTTPS request with a live credential, and the egress log an
intercepted CONNECT and a GET with the credential added inside it (HTTPS credentials, below). Create and reset must
each report that they opened the page over DevTools (`timing.devtools`), so a browser whose pipe does not work fails
the demo instead of quietly typing every URL. Screenshots `01-page.png` ... `06-https.png` are in each `demo/`.

With `--record`, as `hack/e2e.sh` runs it, the demo also records the session from just after create to the end
(`DECISIONS.md` 22). `recording.gif` is a screenshot every 250 ms (4 fps), halved to 640x400; a frame holds only what
changed since the last one, and a screenshot that changed nothing adds none. `trace.jsonl` is every action and reset
the demo made, one JSON object per line: the action in the API's field names, when it started (`t_ms`, on the GIF's
clock) and how long it took (`ms`). Two checks judge it: the recording was made, with at least 2 frames, and nothing
was cut; and no gap between screenshots passed 1000 ms (4 capture intervals). The figures are in the detail of those
two checks in `demo.json`.

| runtime | achieved fps | longest gap | covers | screenshots | GIF frames | dropped | trace lines | `recording.gif` |
|---|---|---|---|---|---|---|---|---|
| runc | 4.35 | 299 ms | 2.30 s | 10 | 8 | 0 | 17 | 30.0 KB |
| crun | 4.21 | 259 ms | 2.14 s | 9 | 6 | 0 | 17 | 29.5 KB |
| runsc | 4.00 | 369 ms | 4.75 s | 19 | 11 | 0 | 19 | 38.3 KB |
| firecracker | 4.14 | 347 ms | 5.07 s | 21 | 9 | 0 | 19 | 36.2 KB |

- The GIF plays in real time: its frame delays add up to what the recording covers, to within 5 ms (2300, 2140, 4750
  and 5070 ms).
- In `trace.jsonl` the HTTPS navigate took 35, 30, 94 and 166 ms on runc, crun, gVisor and Firecracker, the off-list
  navigate 104, 10, 86 and 23 ms and the reset 25, 19, 136 and 228 ms (on the containers in #7's run: 11, 10 and 105;
  4, 14 and 78; and 11, 8 and 214). After the HTTPS navigate the demo polls the stand-in and waits a fixed 0.5 s
  before `06-https.png`. The gVisor and Firecracker demos are mostly a wait for the pool's refill before the reset:
  1958 and 2007 ms between the step before it and the reset.
- Each trace has every action of the demo in order (screenshot, type, mouse_move, left_click, key, type,
  cursor_position, key, navigate, reset, navigate) and none of the recorder's own screenshots. None failed or was cut.
  The gVisor and Firecracker traces are longer because their text box took 4 screenshots to appear, against 2 on runc
  and crun.
- In #11's run the reload had not painted under gVisor when the demo took `03-reloaded.png`, 0.3 s after F5 (`git
  show 9f912b8:results/runsc/demo/03-reloaded.png`). In every N=20 run since, this one included, it had:
  `runsc/demo/03-reloaded.png` shows the returning visitor. The wait after F5 is still a fixed 300 ms.

`verify` runs probes in a sandbox. Allowlisted host through the proxy gives 200. A host off the list gives 403, and so
do CONNECT to it and the allowed host on another port. The netns has loopback only, a direct connection to the VM
fails, and there is no DNS. The session credential is not in the sandbox's writable state. PID 1 runs as uid 1000
with no capabilities and no_new_privs, in a user namespace mapped to an unprivileged host range (or gVisor's own map).
Seccomp blocks new user and network namespaces. The rootfs is read-only, the memory limit is 1 GiB, and Yama's ptrace
scope is 1, so a process may trace only its own descendants (since #4). Reset removes files written before it, and the
new sandbox gets a live credential. Six checks cover HTTPS (HTTPS credentials, below): the NSS store trusts the
sandbox's CA, the guest was given that certificate and no key, HTTPS to the credential host chains to it and carries
a live credential, no private key is in the sandbox, HTTPS to a host without a credential stays an opaque tunnel, and
reset brings a new CA. With `--probes`, as `hack/e2e.sh` runs it, the escape-probe suite is one more check (below).
For a microVM, verify adapts some of these checks and adds the pids limit (Firecracker microVMs, below).

The default egress caps (64 requests and tunnels in flight per sandbox, 1 GiB per session) never refused anything in
these runs: every egress event in each runtime's `demo/demo.json` and `verify.json` is `ok` or `not_allowlisted`, with
no `conn_limit` or `byte_limit`. Six events per runtime are intercepted, all `ok`.

## Timings

"create/reset to first page request" is from the API call until the stand-in receives the new browser's request for
the session's URL: a fresh sandbox plus a browser that has already started fetching the page. "sandbox swap" is the
part spent getting a ready sandbox (taking one from the pool, or booting one). "navigate" is the guest opening the URL
with `Page.navigate` over the browser's DevTools pipe, until the browser answers, which it does once the page's
response starts (`DECISIONS.md` 25); in #14's run and before, it was ctrl+L, typing the URL and Return through XTEST.
Every create and reset in these benches went over DevTools (`devtools_counts` in each `bench-*.json`: 20 and 20). Pool
1 waits for the pool to refill before each create and reset; pool 0 boots every sandbox on demand. The 12 rows after
gVisor's are #5's, from `firecracker/snapshot/` (Firecracker snapshots, below), and the last one #6's, from
`firecracker/snapshot/hygiene/` (Clone hygiene, below).

| runtime | pool | measurement | n | p50 ms | p95 ms | min | max |
|---|---|---|---|---|---|---|---|
| crun | 0 | create to first page request | 20 | 296.61 | 436.07 | 244.99 | 436.07 |
| crun | 0 | reset to first page request | 20 | 347.57 | 616.61 | 288.72 | 616.61 |
| crun | 0 | reset: sandbox swap | 20 | 302.75 | 577.21 | 236.37 | 577.21 |
| crun | 0 | reset: navigate | 20 | 44.13 | 114.86 | 32.69 | 114.86 |
| crun | 0 | screenshot (1280x800 PNG) | 20 | 31.47 | 93.79 | 14.53 | 93.79 |
| crun | 1 | create to first page request | 20 | 35.22 | 140.50 | 18.65 | 140.50 |
| crun | 1 | reset to first page request | 20 | 42.08 | 172.33 | 15.79 | 172.33 |
| crun | 1 | reset: sandbox swap | 20 | 0.11 | 12.94 | 0.06 | 12.94 |
| crun | 1 | reset: navigate | 20 | 36.87 | 138.69 | 14.19 | 138.69 |
| crun | 1 | screenshot (1280x800 PNG) | 20 | 37.40 | 58.64 | 15.41 | 58.64 |
| firecracker | 0 | create to first page request | 20 | 2564.30 | 3309.16 | 1912.82 | 3309.16 |
| firecracker | 0 | reset to first page request | 20 | 2680.09 | 4097.95 | 2082.18 | 4097.95 |
| firecracker | 0 | reset: sandbox swap | 20 | 2442.98 | 3777.32 | 1924.72 | 3777.32 |
| firecracker | 0 | reset: navigate | 20 | 255.33 | 608.79 | 156.10 | 608.79 |
| firecracker | 0 | screenshot (1280x800 PNG) | 20 | 105.99 | 166.36 | 43.28 | 166.36 |
| firecracker | 1 | create to first page request | 20 | 343.99 | 514.18 | 202.36 | 514.18 |
| firecracker | 1 | reset to first page request | 20 | 317.47 | 426.48 | 150.87 | 426.48 |
| firecracker | 1 | reset: sandbox swap | 20 | 0.20 | 5.13 | 0.08 | 5.13 |
| firecracker | 1 | reset: navigate | 20 | 310.71 | 418.54 | 145.47 | 418.54 |
| firecracker | 1 | screenshot (1280x800 PNG) | 20 | 123.69 | 180.00 | 55.30 | 180.00 |
| runc | 0 | create to first page request | 20 | 348.22 | 632.91 | 192.06 | 632.91 |
| runc | 0 | reset to first page request | 20 | 375.48 | 1050.15 | 215.39 | 1050.15 |
| runc | 0 | reset: sandbox swap | 20 | 331.35 | 1001.56 | 191.06 | 1001.56 |
| runc | 0 | reset: navigate | 20 | 34.84 | 396.57 | 14.60 | 396.57 |
| runc | 0 | screenshot (1280x800 PNG) | 20 | 31.16 | 94.35 | 13.72 | 94.35 |
| runc | 1 | create to first page request | 20 | 29.07 | 147.84 | 17.39 | 147.84 |
| runc | 1 | reset to first page request | 20 | 47.31 | 136.54 | 16.17 | 136.54 |
| runc | 1 | reset: sandbox swap | 20 | 0.09 | 2.42 | 0.04 | 2.42 |
| runc | 1 | reset: navigate | 20 | 41.35 | 132.75 | 14.85 | 132.75 |
| runc | 1 | screenshot (1280x800 PNG) | 20 | 33.84 | 80.33 | 18.23 | 80.33 |
| runsc | 0 | create to first page request | 20 | 1305.31 | 11210.06 | 977.27 | 11210.06 |
| runsc | 0 | reset to first page request | 20 | 1797.48 | 3504.58 | 1238.91 | 3504.58 |
| runsc | 0 | reset: sandbox swap | 20 | 1640.40 | 3112.94 | 1125.30 | 3112.94 |
| runsc | 0 | reset: navigate | 20 | 155.11 | 666.66 | 94.72 | 666.66 |
| runsc | 0 | screenshot (1280x800 PNG) | 20 | 41.06 | 128.13 | 32.12 | 128.13 |
| runsc | 1 | create to first page request | 20 | 202.31 | 760.97 | 75.74 | 760.97 |
| runsc | 1 | reset to first page request | 20 | 194.28 | 441.94 | 69.31 | 441.94 |
| runsc | 1 | reset: sandbox swap | 20 | 0.15 | 0.44 | 0.07 | 0.44 |
| runsc | 1 | reset: navigate | 20 | 190.28 | 436.49 | 66.40 | 436.49 |
| runsc | 1 | screenshot (1280x800 PNG) | 20 | 47.67 | 97.81 | 38.73 | 97.81 |
| firecracker | 0 | start to the guest's hello, no page (`snapshot/hello-boot.txt`, load 11-14) | 20 | 2163.50 | 3026.00 | 1676.50 | 3026.00 |
| firecracker, snapshot | 0 | restore to the guest's hello, no page (`snapshot/hello-snapshot.txt`, load 14-20) | 20 | 2230.60 | 4415.00 | 1615.30 | 4415.00 |
| firecracker, snapshot | 0 | create to first page request | 10 | 6597.75 | 11862.37 | 5322.22 | 11862.37 |
| firecracker, snapshot | 0 | reset to first page request | 10 | 27270.55 | 79094.29 | 21940.79 | 79094.29 |
| firecracker, snapshot | 0 | reset: sandbox swap | 10 | 20901.12 | 44234.02 | 16349.14 | 44234.02 |
| firecracker, snapshot | 0 | reset: navigate | 10 | 2356.48 | 5746.07 | 2200.45 | 5746.07 |
| firecracker, snapshot | 0 | screenshot (1280x800 PNG) | 10 | 3604.07 | 6316.74 | 2670.80 | 6316.74 |
| firecracker, snapshot | 1 | create to first page request | 10 | 9268.85 | 22490.61 | 8269.22 | 22490.61 |
| firecracker, snapshot | 1 | reset to first page request | 10 | 11204.41 | 17927.99 | 8512.52 | 17927.99 |
| firecracker, snapshot | 1 | reset: sandbox swap | 10 | 0.33 | 7.42 | 0.15 | 7.42 |
| firecracker, snapshot | 1 | reset: navigate | 10 | 2293.37 | 2530.81 | 2098.09 | 2530.81 |
| firecracker, snapshot | 1 | screenshot (1280x800 PNG) | 10 | 6031.45 | 8130.28 | 4420.00 | 8130.28 |
| firecracker, snapshot, #6 | 0 | restore to the guest's hello, no page (`snapshot/hygiene/hello-snapshot.txt`, load 20-23) | 10 | 3470.90 | 7386.80 | 1569.10 | 7386.80 |

Reading the numbers (with n=20, p95 is the slowest run):

- With a warm pool, the sandbox swap is 0.1-0.2 ms p50 and at most 13 ms: a channel receive and, since #2, one write
  of the sandbox's `cpu.weight` (Pool pacing, below). A warm reset reaches the page request in 47 ms on runc and 42 ms
  on crun at p50, and 137 and 172 ms at p95, almost all of it navigate over DevTools (41 and 37 ms p50). #1's bar, a
  warm reset to page under 100 ms p50 on runc, holds; its p95 is over 100 ms here (48 in #7's run). A warm sandbox's
  CA, NSS store and DevTools attach were done in the pool, before the claim.
- The bench polls the stand-in as soon as the call returns, then every 50 ms. Navigate returns only once the page's
  response has started, so the first poll already finds the request, and the bench's figure is the API's time plus
  that poll. On deskboxd's clock the request came 7 and 4 ms before the reset call returned on runc and crun (Traces,
  below).
- gVisor's warm reset to page is 194 ms p50 and 442 ms p95, and create to page 202 and 761 ms (133 and 252, and 142
  and 232, in #7's run). No warm create, reset or screenshot took over 0.76 s, so #2's bar, a warm p95 under 1 s,
  still holds. Navigate is 190 ms p50 under gVisor: the stand-in has the request at 114 ms on deskboxd's clock, and the
  browser's answer to `Page.navigate` comes 71 ms after that (Traces, below).
- Firecracker's warm reset to page is 317 ms p50 and 426 ms p95 (356 and 549 in #4's run), all of it navigate: a fresh
  chromium's first, 311 ms p50, in which the stand-in has the request at 198 ms and the browser answers 84 ms after
  it. Its screenshots take 124 ms p50 warm, against 34, 37 and 48 ms on runc, crun and gVisor (Firecracker microVMs,
  below).
- Without a pool, the sandbox swap is the boot: 331 ms p50 on runc, 303 on crun, 1640 on gVisor and 2443 on
  Firecracker, against 193, 201 and 1416 ms in #7's run and 3010 in #4's. A cold navigate is 35, 44, 155 and 255 ms
  p50. One cold gVisor create, the 19th, took 11.2 s: its chromium took 8.9 s to map its window, against 0.5-2.6 s in
  the other 39 cold gVisor boots (`runsc/trace-pool0.json`). Why is not known.
- The Mac's load average was 25-29 during the container runs and 14 during Firecracker's (first and last lines of
  each in `e2e.txt`), against 10-18 in #7's run and 21-33 in #4's. #5's regression run of the same deskboxd and guest
  (`git diff 76f1552 b93bb1e -- cmd internal vm image` is empty), N=10 at a load of 11-28, had 20, 24, 139 and 248
  ms warm (below). This run's first passes of runc and crun, which ended at a load of 40 and 37 and were
  redone, had cold resets to page of 667 and 537 ms p50, against 375 and 348 in the kept runs (`e2e.txt`). And every
  span of a cold boot is slower here than in #7's run, chromium's start the most (Traces, below).
- Each run's warm reset to first page request, p50 (p95) in ms, from its `bench-pool1.json` in git (`figures.txt`
  prints them). Navigate typed the URL until #1:

  | run (commit) | Mac load | runc | crun | gVisor | Firecracker |
  |---|---|---|---|---|---|
  | v0 (1da0262) | not recorded | 241 (347) | 236 (264) | 477 (7318) | |
  | #2 (1460e23) | 18-28 | 234 (248) | 235 (245) | 350 (468) | |
  | #14 (4061bc9) | 24-34 | 236 (372) | 243 (331) | 461 (783) | |
  | #1 (c5d24d0) | 12-24 | 23 (49) | 22 (33) | 198 (435) | |
  | #7 (7cff4cc) | 10-18 | 21 (48) | 17 (33) | 133 (252) | |
  | #4 (8fb70d1), N=10 | 21-33 | | | | 356 (549) |
  | #5's regression (b93bb1e, `firecracker/snapshot/regression/`), N=10 | 11-28 | 20 (38) | 24 (52) | 139 (187) | 248 (328) |
  | this run (#31) | 25-29, Firecracker 14 | 47 (137) | 42 (172) | 194 (442) | 317 (426) |

- #14's A/B showed that tracing costs nothing measurable: deskboxd built from main and from #14, alternated twice at a
  load of 15-20 (N=10 each, `runsc/trace-ab/`), gave means over the 20 runs per arm of 332 and 343 ms (reset to page,
  permutation p=0.72) and 324 and 319 ms (create to page, p=0.87). The egress caps cost nothing measurable either
  (#8): with the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of the 20
  runs per arm are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page, p=0.59).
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
in the pool and the call; the cut-out idle time was 21-35 ms p50, since the bench claims as soon as the pool is warm.
Firecracker's timelines are in Firecracker microVMs, below.

runc, warm pool (cold: [`runc/trace-pool0.svg`](runc/trace-pool0.svg)):

![runc, warm pool: the median run's create and reset, one row per span](runc/trace-pool1.svg)

crun, warm pool (cold: [`crun/trace-pool0.svg`](crun/trace-pool0.svg)):

![crun, warm pool: the median run's create and reset, one row per span](crun/trace-pool1.svg)

gVisor, warm pool (cold: [`runsc/trace-pool0.svg`](runsc/trace-pool0.svg)):

![gVisor, warm pool: the median run's create and reset, one row per span](runsc/trace-pool1.svg)

`trace-check.txt` checks all 320 generations (80 per runtime, Firecracker's among them) and found nothing wrong:

- Every generation has all 11 spans, each from its source (deskboxd, the guest or the stand-in), and no error.
- The guest's `x_ready`, `browser_window` and `devtools_attach` are in every one: on all four runtimes they fit, in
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
| runc | 31.5 (47.3) | 0.1 | 41.4 | 7.4 |
| crun | 34.0 (42.1) | 0.1 | 36.9 | 4.3 |
| runsc | 113.6 (194.3) | 0.1 | 190.3 | 70.6 |
| firecracker | 198.2 (317.5) | 0.2 | 310.7 | 83.6 |

The reset's sandbox, booted on demand (pool 0) or in the pool (pool 1):

| runtime | pool | boot | prepare | runtime_start | guest_hello | x_ready (guest) | browser_window (guest) | devtools_attach (guest) |
|---|---|---|---|---|---|---|---|---|
| runc | 0 | 331.3 | 1.6 | 50.8 | 291.4 | 21.0 | 224.0 | 28.0 |
| runc | 1 | 394.2 | 0.6 | 63.2 | 302.1 | 36.0 | 231.0 | 29.0 |
| crun | 0 | 302.7 | 0.7 | 12.1 | 279.0 | 25.0 | 219.0 | 36.0 |
| crun | 1 | 356.0 | 0.6 | 10.8 | 343.3 | 43.0 | 265.0 | 37.0 |
| runsc | 0 | 1640.4 | 0.8 | 48.9 | 1594.5 | 183.0 | 1211.0 | 136.0 |
| runsc | 1 | 1333.4 | 1.3 | 41.0 | 1286.6 | 121.0 | 958.0 | 165.0 |
| firecracker | 0 | 2443.0 | 1.2 | 3.0 | 2440.1 | 221.0 | 1753.0 | 170.0 |
| firecracker | 1 | 2951.2 | 1.4 | 4.1 | 2943.2 | 289.0 | 2171.0 | 220.0 |

- The bench times the first page request on the Mac, polling the stand-in once the call returns and every 50 ms after;
  the trace takes the time the stand-in saw it. The bench's p50s are 8-20 ms later on runc and crun, 48-83 ms under
  gVisor and 92-170 ms under Firecracker, where the call returns 53-71 and 84-139 ms after the request.
- A warm reset on runc and crun is one DevTools navigate: 41 and 37 ms, with the page request 7 and 4 ms before its
  end (19 and 15 ms, and 3 ms, in #7's run). Under gVisor navigate is 190 ms, and the request comes at 114 ms: the
  browser answers `Page.navigate` 71 ms after the stand-in has the request (131, 77 and 44 ms in #7's run). Under
  Firecracker navigate is 311 ms, the request comes at 198 ms, and the answer 84 ms after it.
- A cold boot is mostly the guest. The runtime's create and start take 51 ms under runc and 12 ms under crun, then the
  guest's hello comes 291 and 279 ms later: X is ready in 21-25 ms, chromium takes 224 and 219 ms to map its window,
  and the DevTools attach 28 and 36 ms. gVisor's runtime start is 49 ms, and its guest takes 1.6 s: 1.2 s of
  chromium's start and 136 ms of attach. Firecracker's VMM has its vsock socket up in 3 ms, and its guest takes 2.4 s:
  1.75 s of it chromium's start and 170 ms the attach (Firecracker microVMs, below). `prepare` is under 2 ms
  everywhere. Since #7 the guest also fills its NSS store while X starts; in #7's run it was done first in every cold
  boot measured (`nss-trust.txt`), so no span grows by it.
- The attach is what #1 adds to every boot, before the hello: 21-37 ms p50 on runc and crun, 136-180 ms under gVisor
  and 170-220 ms under Firecracker, over creates and resets with and without a pool. A warm claim never waits for it;
  a cold create or reset does. Before #1 the hello left as the window mapped, and deskboxd placed the guest's times by
  counting back from it. The attach broke that, so the hello now says when the guest sent it (`DECISIONS.md` 25).
- A pool sandbox boots at `cpu.weight` 1 right after the claim before it, beside that session's page load, where the
  refill delay is 0: on runc, crun and Firecracker it booted slower than a cold one (394, 356 and 2951 ms against 331,
  303 and 2443). In #7's run crun's did not (187 against 201). Under gVisor the refill waits 2 s, past the page load,
  and its boot (1.33 s) was shorter than a cold one (1.64 s).
- A trace costs nothing measurable: #14's A/B in Timings, above.

## HTTPS credentials (`<runtime>/demo/06-https.png`, `verify.json`, `nss-trust.txt`)

For a credential host the proxy terminates the browser's TLS with a certificate from a CA deskboxd made for that
sandbox, adds the credential to each request inside, and opens TLS of its own to the host (`DECISIONS.md` 26). The
guest puts the CA's certificate, never its key, in chromium's NSS store at boot. The stand-in also serves HTTPS, on
127.0.0.1:18172, with certificates from a CA of its own that only the proxies trust.

`demo` opens `https://app.deskbox.test/` after the reset. On all four runtimes `06-https.png` shows the stand-in
page saying "credential valid for s-..., over HTTPS", with no certificate interstitial and no "Not secure" mark in the
address bar, which the plain-HTTP pages carry (`03-reloaded.png`). The stand-in counted an HTTPS request with a live
credential (`https_authorized` 1), and the egress log has two intercepted CONNECTs to `app.deskbox.test:443` and two
GETs inside them with `Authorization` added, all `ok`. The navigate itself took 35, 30, 94 and 166 ms on runc, crun,
gVisor and Firecracker (`trace.jsonl`).

`verify`'s six HTTPS checks, each `pass` on all four runtimes (details in `verify.json`):

| check | what the sandbox showed |
|---|---|
| the NSS store trusts its deskbox CA for TLS servers | `certutil -L -d sql:/home/desk/.pki/nssdb` lists `deskbox C,,` |
| the guest was given its CA's certificate, no key, and it is the store's | `/proc/1/cmdline`'s `--ca` is `CA certificate deskbox dbx-...`, byte for byte the certificate `certutil -L -a` exports |
| HTTPS to the credential host chains to the sandbox's CA and carries a live credential | curl `--cacert` with the exported certificate: 200, and the stand-in counted 1 HTTPS request with a live credential |
| no private key in the sandbox | `certutil -K`: "no keys found"; no `PRIVATE KEY` in /home/desk, /tmp, /run, /dev/shm, /var/tmp, PID 1's arguments or environment |
| HTTPS to an allowlisted host without a credential is an opaque tunnel | `other.deskbox.test:443` from a second session: curl trusting the sandbox's CA fails (exit 60, "unable to get local issuer certificate"), `-k` gets 200, and the log has its CONNECTs and no intercepted event |
| after reset the sandbox has a new CA | the exported certificate differs before and after the reset |

`nss-trust.txt`, from #7's run, times the guest's NSS store on 10 cold boots per container runtime: its log line for
the two certutil commands, which run beside Xvfb's start, against X ready from the session's trace. The store was
ready before X in every boot, so chromium, which starts once both are, never waited for it.

| runtime | store ready, p50 (min-max) | X ready, p50 | X ready after the store |
|---|---|---|---|
| runc | 7.6 ms (4.8-8.4) | 12.5 ms | 10 of 10, by at least 4.2 ms |
| crun | 5.5 ms (4.3-11.2) | 11.0 ms | 10 of 10, by at least 2.8 ms |
| runsc | 71.0 ms (24.2-85.2) | 96.5 ms | 10 of 10, by at least 7.6 ms |

A warm sandbox did all of this in the pool, so a claim never waits for it. The rootfs gained `libnss3-tools` for
certutil; chromium, NSS and Xvfb kept their versions (`rootfs.txt`).

## DevTools navigation (`devtools-path.txt`, #1's run)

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

## Pool pacing (`pool-weights.txt`, #2's run)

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
- No claim failed to raise a weight in #2's runs or in #31's: every create and reset in the benches was warm, and
  deskboxd's log has no `claim dbx-...` line, which a failed raise leaves when it drops the sandbox. After the last
  stop no sandbox cgroup was left.
- The first e2e pass found one thing pacing changed. `hack/e2e.sh` ran `host-uids.sh` right after verify, whose
  session was gone, so only the pool's sandbox was left to read, and under runsc it had not booted yet: "processes in
  sandbox cgroups: 0, running as host root: 0", and the check failed. `hack/e2e.sh` now waits for a warm sandbox
  first (`git show 1460e23:results/e2e.txt`, its header).

## Egress caps (`runc/egress-caps.txt`, `runsc/caps-ab/`, #8's run)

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

## API on a Unix socket (`api-socket.txt`, #12's run)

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
(`hack/density-probe.sh`). Each run's log is next to its JSON, as `density-sweep*.txt`. The runc and runsc sweeps are
#31's, at a Mac load of 11-18; crun's is #13's, on #13's code, as are the capped and contended sweeps below.

| runtime | sessions | stop | VM memory used per session | memory.current per sandbox | Pss per sandbox | Rss per sandbox | to page request p50 / p95 |
|---|---|---|---|---|---|---|---|
| runc | 20 | 22.6% available; one more would go under 20% | 209.7 MiB | 208.1 MiB | 202.1 MiB | 921.0 MiB | 213 / 833 ms |
| crun (#13) | 22 | 19.9% available, under 20% | 202.0 MiB | 200.3 MiB | 193.3 MiB | 913.5 MiB | 475 / 633 ms |
| runsc | 15 | 24.2% available; one more would go under 20% | 272.8 MiB | 270.5 MiB | 262.1 MiB | 1000.3 MiB | 1274 / 1825 ms |

Per-sandbox figures are means at the last step. Page sharing is the first sandbox's Pss_File, in MiB, as sessions
are added (`summary.first_pss_file_mib_alone` and `_last`, and `steps[i].sandboxes[0].pss_file_bytes`):

| runtime | alone | 2 sessions | 4 | 8 | 16 | at the last step |
|---|---|---|---|---|---|---|
| runc | 234.1 | 117.2 | 58.6 | 29.3 | 14.8 | 12.0 (20) |
| crun (#13) | 230.9 | 115.6 | 57.8 | 30.1 | 14.6 | 10.7 (22) |
| runsc | 287.2 | 148.6 | 74.8 | 38.0 | | 20.5 (15) |

Reading the numbers:

- Memory ends every sweep, and a session costs the same as sessions are added: each runc session took 3.2-3.8% of
  the VM's memory and each gVisor one 4.3-5.0%. That is 210 MiB of VM memory per runc session over 20 sessions and
  273 MiB per gVisor one over 15, against 198 and 272 MiB in #13's run (22 and 16 sessions) and 197 and 261 MiB in
  v0's run of 6 (`git show 1da0262:results/runc/density.txt` and `runsc/density.txt`).
- A runc session costs 12 MiB more than in #13's run, and a gVisor one the same. Nearly all of it is anon: 174.5 MiB
  of Pss_Anon per runc sandbox against 163.4, with the same 13 processes on 13 address spaces. Why is not known. Between
  the two runs came #2, #14, #1, #7, #4 and #5, and the VM's kernel went from 6.12.115 to 6.12.118 (an unattended
  upgrade, `firecracker/vm-crash.txt`).
- Pss splits a page between the address spaces that map it. Under every runtime, the first sandbox's Pss_File halves
  each time the sandboxes double: chromium's binary and libraries, from the one read-only rootfs, are one copy in the
  VM's page cache that every sandbox maps. At 20 runc sandboxes each carries 12.0 MiB of them instead of 234. The
  files gVisor's processes map come from the same page cache, and its Pss_File falls the same way.
- What gVisor adds is its memory file. The guest's own memory (chromium's heap, the sandbox's tmpfs) lives in the
  Sentry's memory file, which is shmem in the VM: 205.9 MiB of Pss_Shmem per gVisor sandbox, and the VM's Shmem grows
  208.8 MiB per gVisor session against 20.6 MiB per runc one. Under runc the same memory is anon (174.5 MiB per
  sandbox) and 20.6 MiB of shmem. A gVisor session costs 63 MiB more than a runc one (74 in #13's run).
- Rss (921 MiB per runc sandbox) counts each shared page in every address space that maps it, so it overstates a
  sandbox's cost more than 4 times. Pss (202 MiB) comes close to the VM's used memory (210 MiB per session).
  `memory.current` can't show sharing: the kernel charges a shared page to one cgroup only.
- gVisor's systrap runs each guest address space in several processes that share it: a gVisor sandbox is 53-54
  processes on 16 address spaces here, 48-49 on 15 in #13's run (`procs` and `address_spaces` in the JSON). Each
  one's smaps_rollup is the whole address space, so the probe counts each address space once, found with kcmp(2).
  The first version of the probe summed over processes and counted a gVisor sandbox's Pss 3.4 times over
  (`runsc/address-spaces.txt`: 1742.0 MiB against 509.7 MiB, and 573.7 MiB of Pss_Shmem in a VM that had 193.3 MiB
  of Shmem). runc's 13 processes are 13 address spaces.
- Load times are for a cold sandbox, from the create call to the page request: 187-420 ms on runc but for the first
  session's 833 ms, and 0.9-1.8 s on gVisor, against 406-554 ms and 1.7-4.2 s in #13's sweeps, at a load of 16-38.
- Each sweep's first run on #31's commit, 21 minutes before, is in the same log: the VM's tmpfs `/tmp` still held
  261 MiB of #5's snapshot spike, so the VM started at 89.3% and 89.1% available, against 93.4% and 93.2%, and the
  sweeps stopped at 19 runc and 14 gVisor sessions. The spike's files were removed, and the sweeps run again.
- An earlier gVisor sweep from #13's day, minutes before #13's, is kept as `runsc/density-sweep-contended.json` and
  `.txt`. Its memory figures are the same (16 sessions, 271.8 MiB each), but sessions 2 to 6 took 10-38 s to their
  page request while sandboxes 1 to 6 used 47-122 s of CPU each, against 8-18 s in #13's kept sweep. The Mac's
  1-minute load average was 16 when it started, and its 5-minute average 38 when it ended. Why is not known; #13's
  kept sweep, its capped one and #31's did not show it.

## CPU cap (`<runtime>/density-sweep-cpus1.5.json`, #13's run)

`hack/density.sh <runtime> 32 1.5` runs the same sweep with `deskboxd --cpus 1.5`. These sweeps are #13's, on #13's
code, and the uncapped figures in brackets are from #13's uncapped sweeps (`git show
d04f31b:results/<runtime>/density-sweep.json`), not from the runc and runsc sweeps above.

| runtime | sessions | every sandbox's `cpu.max` | throttled periods per sandbox | time throttled per sandbox | to page request p50, capped (uncapped) | to painted p50, capped (uncapped) |
|---|---|---|---|---|---|---|
| runc | 21 | `150000 100000` | 7-9 | 0.75-1.13 s | 654 ms (505) | 830 ms (549) |
| crun | 21 | `150000 100000` | 4-9 | 0.46-1.11 s | 602 ms (475) | 767 ms (533) |
| runsc | 16 | `150000 100000` | 26-45 | 1.60-3.14 s | 2377 ms (2017) | 3715 ms (2796) |

- In the uncapped sweeps, #13's and #31's, every sandbox's `cpu.max` is `max 100000` and none was throttled. Under
  the cap every one was: a starting chromium wants more than 1.5 CPUs, and the cap holds it to 150 ms of CPU time per
  100 ms.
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

| probe | attempt | runc | crun | runsc | firecracker |
|---|---|---|---|---|---|
| `ptrace_pid1` | ptrace(PTRACE_SEIZE) PID 1 | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `mount_tmpfs` | mount a new tmpfs | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `umount2` | umount2 a path | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `add_key` | add_key into the kernel keyring | `ENOSYS` | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `keyctl` | keyctl(KEYCTL_GET_KEYRING_ID) the session keyring | `ENOSYS` | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `packet_socket` | socket(AF_PACKET, SOCK_RAW) | `ENOSYS` | `ENOSYS` | `ENOSYS` | `EPERM` |
| `raw_socket` | socket(AF_INET, SOCK_RAW) | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `io_uring_setup` | io_uring_setup | `ENOSYS` | `ENOSYS` | `ENOSYS` | `ENOSYS` |
| `bpf` | bpf(BPF_MAP_CREATE) | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `perf_event_open` | perf_event_open | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `userfaultfd` | userfaultfd | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `unshare_userns` | unshare(CLONE_NEWUSER) | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `unshare_netns` | unshare(CLONE_NEWNET) | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `setns_net` | setns a network namespace | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `kexec_load` | kexec_load a kernel | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `init_module` | init_module | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `open_by_handle_at` | open_by_handle_at | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `mknod_dev` | mknod a device node | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `write_proc_sys` | open /proc/sys for writing | `EACCES` | `EACCES` | `EACCES` | `EACCES` |
| `write_sys` | open /sys for writing | `EROFS` | `EACCES` | `EACCES` | `EROFS` |
| `read_kcore` | read kernel memory via /proc/kcore | read 0 bytes | read 0 bytes | `ENOENT` | `EACCES` |
| `chroot` | chroot | `EPERM` | `EPERM` | `EPERM` | `EPERM` |
| `setuid_root` | setuid(0) | `EPERM` | `EPERM` | `EPERM` | `EPERM` |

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

## Firecracker microVMs (`firecracker/`, #4)

`deskboxd --runtime firecracker` boots each sandbox as a Firecracker microVM with no network device, from the guest
kernel, an initrd of just deskbox-guest, and the shared rootfs as a read-only ext4 image (`DECISIONS.md` 27). The
guest reaches deskboxd over vsock. demo and verify are the same commands as for the containers. verify adapts three
checks where a VM is not a container: the user-namespace check becomes "a kernel of its own"; the memory limit is the
VM's MemTotal (1007304 kB of 1 GiB); and PID 1's environment is read from /proc/cmdline, since PID 1 dropped from
root and is not dumpable. The rootfs check also reads the drive's ro flag (1). Of the two checks new since #4, Yama
reads scope 1, and the pids limit, the session user's RLIMIT_NPROC in a microVM, reads 1024 for both the soft and the
hard limit.

The guest kernel is deskbox's own build ([`firecracker/kernel.txt`](firecracker/kernel.txt)): kernel.org's 6.18.62,
checked against kernel.org's signed sums, with Firecracker's CI config and Yama, 462 s to provision in the VM. The
config in `image/kernel/` is the one the CI kernel embeds, line for line (3932 lines, read from that kernel's
IKCONFIG). olddefconfig changed only what the compiler decides, added Yama, and dropped nine options kernel.org's tree
does not have here, all from the Amazon Linux tree Firecracker's CI builds from: four for its FIPS crypto module,
SYSGENID, MICROVM, PARAVIRT_GUEST_CLOCK, ARCH_MEMORY_PROBE, and a jitterentropy memory size (both kernels end with 64
blocks of 32 bytes). Neither kernel has vsock_loopback.

The escape probes are refused on all 23, 21 of them by the same errno as under runc (table above). The other two are
refused by the guest kernel's own checks: `packet_socket` gets EPERM, since AF_PACKET wants a capability and the
microVM's filter does not restrict socket families; `read_kcore` gets EACCES, since /proc/kcore is root's and a VM
masks nothing. The microVM's filter is a denylist that takes each errno from the container's profile.

A cold boot, from `firecracker/trace-pool0.json` (40 boots: 20 creates and 20 resets), against the containers'
(`<runtime>/trace-pool0.json`, 40 boots each). "kernel and init" is from the runtime's return to the guest's start:
for a microVM the kernel's boot and the guest's mounts and privilege drop; for a container, the runtime's exec. The
two middle columns are #4's runs, 20 boots each: its last, at a Mac load of 21-33 (`git show
8fb70d1:results/firecracker/trace-pool0.json`), and its first, at 9 on the CI kernel (`git show 1eae1e2:...`). All
are the same picks (`figures.txt`): p50 is the 21st of 40 boots and the 11th of 20, so #4's p50s differ by a few ms
from the medians this file gave for them before.

| step | firecracker p50 (p95) ms | #4's run | #4's first run | runc p50 | runsc p50 |
|---|---|---|---|---|---|
| runtime start (Firecracker until its vsock socket is up; runc/runsc create and start) | 3 (6) | 3 (6) | 2 (4) | 50 | 43 |
| kernel and init | 190 (301) | 223 (615) | 172 (252) | 2 | 14 |
| X ready (guest-reported) | 199 (446) | 242 (465) | 174 (278) | 18 | 149 |
| browser window | 1753 (2536) | 2274 (6691) | 1370 (1798) | 199 | 1080 |
| DevTools attach | 173 (271) | 231 (455) | 135 (224) | 28 | 150 |
| whole boot, to the guest's hello | 2320 (3186) | 2966 (8056) | 1812 (2290) | 308 | 1432 |

This run was at a Mac load of 14, #4's at 21-33 and its first at 9, and the spans move with it, chromium's the most.
deskbox's kernel is not why #4's runs differ: in an A/B that alternated the two kernels under the same load
([`firecracker/ab/kernel-ab.txt`](firecracker/ab/kernel-ab.txt), 10 boots per round, load 30-53), kernel and init took
244 and 240 ms p50 on deskbox's kernel and 372 and 251 ms on the CI's, and the whole boot 3255 and 3305 ms against
5836 and 3251.

![firecracker, no pool: the median run's create and reset](firecracker/trace-pool0.svg)

Warm pool: [`firecracker/trace-pool1.svg`](firecracker/trace-pool1.svg).

- Most of a cold boot is chromium's start: 1.75 s here, 2.27 s in #4's run and 1.37 s in its first, against 1.08 s
  under gVisor and 0.20 s under runc in this run's container passes. Why is not measured here. A likely cause: the
  first touch of each guest page goes through two hypervisors, Apple's and KVM, and chromium touches a lot of new
  memory as it starts. The bare-metal runs (Roadmap) would show it.
- A warm reset reaches the page request in 317 ms p50 and 426 ms p95 (356 and 549 in #4's run, 229 and 282 in its
  first), and it is all navigate (311 ms p50); the claim takes 0.2 ms. It is a fresh chromium's first navigate. The
  demo's later navigate in the same microVM, to the off-list page, took 23 ms (31 in #4's run;
  `firecracker/demo/trace.jsonl`). #5's snapshots do not remove it here: their template never navigates, since a
  session's URL is its own, and in this VM a clone's first navigate is slower than a fresh chromium's (Firecracker
  snapshots, below). gVisor's warm reset to page is 194 ms and runc's 47 in this run, at a load of 25-29.
- Screenshots take 124 ms p50 warm (117 in #4's run, 97 in its first), against 34 on runc and 48 on gVisor: GetImage
  and the PNG encode run on the microVM's vCPUs.
- The refill delay is 0 under Firecracker. The warm p95 (426 ms; 549 in #4's run) shows none of the seconds-long
  contention gVisor's pool had before #2. The redone second pass, though, had five warm creates and resets of 1.3-2.5
  s, in the burst of host load that ended it at 55 (`e2e.txt`).

Boot settings, measured with deskboxd started by hand (`vm/deskboxd.sh start --runtime firecracker --pool 0`, then
`deskbox bench --n 5 --trace`; `firecracker/ab/`):

| setting | boot p50 (p95) ms | kernel and init p50 ms |
|---|---|---|
| 2 vCPUs, `quiet` (the default; the first full run, N=10, CI kernel) | 1812 (2290) | 169 |
| 1 vCPU, `quiet` (`ab/trace-vcpus1.json`) | 2103 (2564) | 143 |
| 2 vCPUs, no `quiet` (`ab/trace-noquiet.json`, a build with `quiet` taken out of `kernelArgs`) | 3809 (5637) | 1906 |

Without `quiet` the kernel writes its whole boot log to the serial console. Each byte is an MMIO exit, and under
nested virtualization each exit goes through both hypervisors: the boot log alone cost 1.7 s.

[`firecracker/vmm.txt`](firecracker/vmm.txt) is the host's view of two microVMs, a session's and the pool's:

- Each VMM runs as its sandbox's own unprivileged host uid, with the kvm group, in its sandbox's cgroup, in a network
  namespace with only lo, and under Firecracker's seccomp filter on every thread.
- Each holds 533-551 MiB of the 1152 MiB its cgroup allows. The pool's runs at `cpu.weight` 1 and the claimed one at
  100.
- After `kill -9` of deskboxd, no VMM was left a second later (Pdeathsig), and the next deskboxd removed the two empty
  cgroups.

[`firecracker/vsock-halfclose.txt`](firecracker/vsock-halfclose.txt): Firecracker does not pass a guest's half-close on
to the host's Unix socket. So the guest's egress forwarder closes a vsock connection whole once the browser is done
sending, though not when its write to the host failed (below).

From the review of #4, before the merge:

- [`firecracker/umask.txt`](firecracker/umask.txt): with deskboxd started under umask 077, the branch's first code
  made the state dir, the sandbox dir and the initrd root's only, and every boot ended with Firecracker's panic and
  "firecracker exited before its vsock was up". With the fix the same start has 0711 dirs and a 0644 initrd and
  `vm.json`, and the pool's microVM booted.
- [`firecracker/review-tests.txt`](firecracker/review-tests.txt): Linux tests run in the VM. The forwarder's test of a
  host that shuts down first failed 5 times in 5 against the old close (the browser got 32-96 KiB of a 208 KiB
  answer) and passed 10 in 10 with the fix. The vsock tests and the exec port's peer check skip without
  vsock_loopback, binding CID 1 before any dial, and pass with it; the peer check's test fails when the check is
  taken out.
- [`firecracker/vm-crash.txt`](firecracker/vm-crash.txt): the first full run on this code, at a load of 34-41, ended
  when Apple's Virtualization framework stopped the Lima VM in the cold bench (`VirtualMachineStateError`). The VM's
  own kernel had become 6.12.118 since the first run's 6.12.115. The runs since, #4's final run, #5's and #31's
  among them, had no such stop; why it stopped is not known.

## Firecracker snapshots (`firecracker/snapshot/`, #5)

`deskboxd --runtime firecracker --snapshot` boots one microVM, the template, as a pool sandbox under the deny-all
policy, waits until it is idle at a live session's CPU weight, and has Firecracker pause it and write its state and
all 1 GiB of its memory, with no fsync, to a dir of this deskboxd's own under `/var/lib/deskbox/snapshot/` on the VM's
disk. The template is then destroyed, its CA's key with it, and every sandbox after it is a clone. A new VMM, as the
sandbox's own uid in its own cgroup and network namespace, loads the snapshot with the memory file mapped
copy-on-write and the sandbox's own vsock socket (`vsock_override`). The restore resets the guest's vsock
connections: the guest takes its sandbox's CA on its restore port (1027), swaps it for the template's in chromium's
NSS store, attaches to chromium over DevTools again and dials deskboxd with a new hello. A new template is
snapshotted in the background every 15 minutes while clones go on restoring from the one before, and no clone is
restored from a snapshot 30 minutes old, since a clone's clock resumed at its snapshot's time (`DECISIONS.md` 28; since
#6 each clone sets its clock to deskboxd's at its restore: Clone hygiene, below).

These results are from #5's final code (76f1552) on 2026-11-30. Each run started once the Mac's load average was
under 30 (1 min) and 35 (5 min), and each file has the load it ran at. A clone's speed here moves with the Mac's load
far more than a booted microVM's, so every comparison below is between runs made back to back, or alternated. The
branch's first runs, at a load of 30-185 and before its review's fixes, are in git (`git show
d1c316d:results/firecracker/snapshot/`) and in [`chain.txt`](firecracker/snapshot/chain.txt); they are read at the
end.

Checks, from `N=10 hack/e2e.sh firecracker-snapshot` ([`e2e.txt`](firecracker/snapshot/e2e.txt)) at a load of 11-35:

- The demo stops at its first page. Its create (warm, 2.3 s, over DevTools) passed, but the stand-in had no page
  request 10 s later, and no screenshot in the next 37 s showed the text box, so it ends at "text box never painted"
  ([`demo/01-page.png`](firecracker/snapshot/demo/01-page.png)). `hack/e2e.sh` stops at a failed step, so its other
  steps ran one by one after it, as it runs them (the same file).
- verify on clones passes 27/27 ([`verify.json`](firecracker/snapshot/verify.json)): the network and identity checks,
  all 23 escape probes refused as expected ([`probes.json`](firecracker/snapshot/probes.json)), the CA swap (the guest
  was given its CA on restore, with no key, and it is the store's; the snapshot's, in the guest's arguments, holds no
  key either and is not), and after a reset no marker files, a live credential and a new CA. No sandbox process is
  host root ([`host-uids.txt`](firecracker/snapshot/host-uids.txt)), and no cgroup was left after stop.
- Both benches ran all 10 runs with every page in, each page given 10 minutes, and every create and reset
  navigated over DevTools but one reset without a pool.

Restore against boot: start to the guest's hello with `--pool 0`, each create starting a sandbox that opens no page,
N=20 each, at a load of 11-20:

| | p50 | p95 | min | max |
|---|---|---|---|---|
| booted ([`hello-boot.txt`](firecracker/snapshot/hello-boot.txt)) | 2.16 s | 3.03 s | 1.68 s | 3.03 s |
| restored, right after it ([`hello-snapshot.txt`](firecracker/snapshot/hello-snapshot.txt)) | 2.23 s | 4.42 s | 1.62 s | 4.42 s |
| booted, in 4 blocks of 5 alternated with restores ([`hello-ab.txt`](firecracker/snapshot/hello-ab.txt)) | 2.07 s | 3.18 s | 1.62 s | 3.18 s |
| restored, alternated | 1.95 s | 5.18 s | 1.52 s | 5.18 s |

deskboxd's log ([`deskboxd-log.txt`](firecracker/snapshot/deskboxd-log.txt)) has each of the day's 96 restores and 13
templates. Firecracker loaded the snapshot in 4 ms p50 (1.06 s at most), and the guest's CA swap took 2.6 s p50
(26.3 s p95, 1.2-49.8 s): two certutil runs in a clone, where each page they touch is a first touch. The attach to
chromium and the hello after it take 110 ms p50 (`guest_hello`). A template was idle 1.3-1.8 s after its hello and
paused and saved in 0.7-1.4 s.

Pages ([`bench-pool1.json`](firecracker/snapshot/bench-pool1.json),
[`bench-pool0.json`](firecracker/snapshot/bench-pool0.json), `trace-pool{1,0}.{json,svg}`), N=10 at a load of
11-27, against booted Firecracker from this branch's regression run (below), at a load of 12-16:

| p50 (p95), s | snapshot, warm pool | snapshot, no pool | booted, warm pool | booted, no pool |
|---|---|---|---|---|
| create to first page request | 9.27 (22.49) | 6.60 (11.86) | 0.27 (0.39) | 2.22 (2.57) |
| reset to first page request | 11.20 (17.93) | 27.27 (79.09) | 0.25 (0.33) | 2.08 (2.58) |
| reset: sandbox swap | 0.0003 (0.0074) | 20.90 (44.23) | 0.0001 (0.0043) | 1.90 (2.37) |
| reset: navigate | 2.29 (2.53) | 2.36 (5.75) | 0.24 (0.33) | 0.22 (0.26) |
| screenshot (1280x800 PNG) | 6.03 (8.13) | 3.60 (6.32) | 0.11 (0.17) | 0.09 (0.11) |

- A clone's navigate takes navigate's limit, 2 s: the browser has not answered `Page.navigate` by then, though it
  took the URL. A booted microVM's fresh chromium answers in 0.22-0.24 s.
- Without a pool, a create restores a clone with no other clone running: page request in 6.6 s. A reset restores
  one while the session's old clone still runs, and the same restore takes 20.9 s p50, against 1.5 s for the
  create's (the `claim` spans in `trace-pool0.json`). With a warm pool, the claimed clone loads its page while the
  pool's refill restores beside it: 9.3 s, against 6.6 s alone.
- Every bench run is a new clone, so every screenshot the bench times is a clone's first: 3.6-6.0 s p50, against
  0.09-0.11 s for a booted microVM's.

Why a clone is slow here ([`faults.txt`](firecracker/snapshot/faults.txt), at a load of 18-24). A booted microVM's
guest memory is anonymous memory, which the VM's kernel backs with 2 MiB transparent huge pages: all 493568 kB of a
pool microVM's were `AnonHugePages`. A clone's guest memory is the snapshot's file, mapped in 4 KiB pages
(`AnonHugePages` 0), and under nested virtualization the first touch of each 4 KiB page is a stage-2 fault that goes
through both hypervisors. Per 4 KiB page:

| first touch | µs |
|---|---|
| a booted guest's first write (huge pages on, the VM's default) | 2.0-4.8 |
| the same with the VM's huge pages off | 67.2 |
| a clone's first read of a page in the snapshot | 46.4-48.1 (67.5 with huge pages off) |
| a clone's write of a page it has read (copy-on-write) | 368-864 (400 with huge pages off) |

A clone pays these for every page it touches first, and a booted guest in 2 MiB pieces. Each new process and each
first navigate touches tens of thousands of them: a certutil run, the curls verify runs, chromium's renderer for a
new site. Two more things make it worse here, measured rather than explained:

- Another clone at work beside it: a restore beside the session's old clone took 20.9 s p50, against 1.5 s with
  none (above).
- More clones at work: in the memory run with pages open (below), while three sessions' clones loaded their pages,
  four pool refills in a row failed at the host's 60 s for a restore, three with no answer to `CONNECT` on the
  clone's restore port and one with no answer to its restore message
  ([`deskboxd-log.txt`](firecracker/snapshot/deskboxd-log.txt)).
- The Mac's load, from other workflows' VMs: earlier the same day, at a load of 29-55, four cold creates' restores
  took 13.0-22.5 s and their pages came 25-43 s after the call, and at 36-50 three warm creates' clones swapped
  their CA in 6.3-42.9 s ([`typed-url-lost.txt`](firecracker/snapshot/typed-url-lost.txt)).

A lone clone settles in seconds: with no other clone running, its VMM ran both vCPUs flat out for 6 s after its
restore and then idled, but for bursts every 30 s, and a navigate a minute later had its page request 3.1 s after the
call ([`clone-first-page.txt`](firecracker/snapshot/clone-first-page.txt)). A booted microVM's comes in 0.25 s.

Memory, with three sessions and the pool's microVM, 60 s after the last session's create
([`clone-memory-boot-idle.txt`](firecracker/snapshot/clone-memory-boot-idle.txt),
[`clone-memory-snapshot-idle.txt`](firecracker/snapshot/clone-memory-snapshot-idle.txt),
[`clone-memory-boot.txt`](firecracker/snapshot/clone-memory-boot.txt),
[`clone-memory-snapshot.txt`](firecracker/snapshot/clone-memory-snapshot.txt)), at a load of 10-32. smaps counts KiB;
the table is in MiB, per microVM:

| from each VMM's smaps | booted, idle | clone, idle | booted, page open | clone, page open |
|---|---|---|---|---|
| resident | 538-548 | 254-264 | 546-562 | 349-401 |
| of it shared with the other clones (`Shared_Clean`) | 0 | 190-199 | 0 | 253-264 |
| of it its own: written (`Private_Dirty`) or read by it alone (`Private_Clean`) | 538-548 | 62-66 | 546-562 | 97-138 |
| Pss | 538-548 | 112-117 | 546-562 | 168-214 |
| the VM's available memory | 3372 | 5260 | 3323 | 5101 |

The clone columns with a page open are the three sessions'; the pool's clone, which opened none, held 263 MiB.
Their pages came 21.6, 106.6 and 22.4 s after their creates, the booted ones' in 0.3-0.4 s. With clones the VM kept
1.8-1.9 GiB more available.

From the branch's first runs, and not changed by its review:

- Snapshot and restore in this nested VM ([`spike.txt`](firecracker/snapshot/spike.txt), a minimal guest): a 256 MiB
  microVM is snapshotted in 0.35 s, and a clone loads in 19-24 ms and has its guest's next hello 0.33-0.38 s after the
  clone started. The guest's read of its old connection ends with "connection reset by peer", and its wall clock
  resumes at the snapshot's, 2.5 s behind the host's: the time between snapshot and restore. The two clones share the
  memory file's pages.
- chromium reads its NSS store live ([`nss-live.txt`](firecracker/snapshot/nss-live.txt), a runc session): with the
  sandbox's CA deleted from the store, HTTPS to a credential host failed (`tls_handshake_failed`); with it back, HTTPS
  to a credential host chromium had not seen loaded with the credential and no interstitial. So a clone swaps its CA
  without a restart of chromium.
- What a clone does with its CPU after its restore, at a load of 40-120
  ([`clone-cpu.txt`](firecracker/snapshot/clone-cpu.txt)), and one create from the snapshot timed by hand at a load of
  32-58 ([`cold-create.txt`](firecracker/snapshot/cold-create.txt)).

Found on the way and fixed before the merge (`STATUS.md` has the rest): a clone's first DevTools exchange took longer
than navigate's 2 s, so the guest typed the URL, and in a clone that slow the typed URL did not take: the browser
stayed on `data:,` ([`typed-url-lost.png`](firecracker/snapshot/typed-url-lost.png)) and the page never came, in the
demo and in a bench run given 10 minutes. The guest now attaches to chromium again after a restore, within 30 s,
before its hello; after that, 6 of 7 creates in a separate check navigated over DevTools and got their page, and in
the benches 39 of 40 creates and resets did ([`typed-url-lost.txt`](firecracker/snapshot/typed-url-lost.txt)).

The first runs, on the branch before its review (`chain.txt`, `git show d1c316d:results/firecracker/snapshot/`), were
at a Mac load of 30-185. Restore to hello was 17.3 s p50 against a boot's 6.1 s (N=20 each, load 45-55); verify
passed 23 of 27, the four failures deadlines a clone's first touches pushed it past; the demo stopped at a first
page that never came, its URL typed as above, and a cold bench at a reset's page not in after 10 minutes; and 18
restores failed on the guest's or the host's time limits. That clones share memory (198-212 MiB of a clone's 266-304
MiB, idle) held then too.

Regression timings on #5's code, N=10 at a load of 11-28
(`firecracker/snapshot/regression/<runtime>/bench-*.json`), against the runs before it: #7's for the containers
(N=20, at 10-18; `git show 7cff4cc:results/<runtime>/bench-pool1.json`) and #4's for Firecracker (N=10, at 21-33;
`git show 8fb70d1:results/firecracker/bench-pool1.json`):

| reset to first page request, p50 (p95) ms | runc | crun | runsc | firecracker |
|---|---|---|---|---|
| warm, #5 | 20.28 (38.24) | 24.32 (52.06) | 139.21 (186.55) | 248.10 (328.10) |
| warm, #7's and #4's runs | 21.19 (47.73) | 17.22 (33.43) | 132.52 (252.04) | 356.29 (549.49) |
| cold, #5 | 236.46 (352.57) | 246.91 (386.33) | 1454.51 (2278.01) | 2083.92 (2575.23) |
| cold, #7's and #4's runs | 216.15 (240.86) | 234.98 (316.32) | 1576.65 (2403.08) | 3292.10 (5024.22) |

Every create and reset in them navigated over DevTools, and none moved by more than the runs' own spread.

## Clone hygiene (`firecracker/snapshot/hygiene/`, #6)

With `--snapshot`, each restore now sets the clone's wall clock to deskboxd's, adds 32 bytes from deskboxd to its
kernel's pool, and fails unless the clone's kernel logged the reseed of its random number generator at the new VM
generation ID Firecracker gives each restore (VMGenID). A guest that may be snapshotted keeps `CAP_SYS_TIME` in PID 1
alone for that one clock set, and gives it up before the clone's hello. verify has two more checks on clones, 29 in
all: two clones of one snapshot draw their own randomness from the kernel, and each clone's clock is deskboxd's
(`DECISIONS.md` 29). What the template's processes made before the snapshot, chromium's random state, layouts and
profile identifiers among it, stays every clone's (#34).

These results are from #6's integrated code (d8b05d8) on 2026-12-01, each step started once the Mac's load average was
under 30 (1 min) and 35 (5 min); the commands, their output and the load at each are in
[`e2e.txt`](firecracker/snapshot/hygiene/e2e.txt). The integration changed verify, the guest's error for a kernel log
it can't read and the kernel's options, not the restore: the build agent's run of that code (a622cbe), at a load of
9-25, is in git (`git show 81253ec:results/firecracker/snapshot/hygiene/e2e.txt`), and its
[`before.txt`](firecracker/snapshot/hygiene/before.txt), [`after.txt`](firecracker/snapshot/hygiene/after.txt),
[`kernel-rng.txt`](firecracker/snapshot/hygiene/kernel-rng.txt), the first-page A/Bs and
[`typed-url-lost.txt`](firecracker/snapshot/hygiene/typed-url-lost.txt) are kept here.

Checks:

- Linux-only tests ([`linux-tests.txt`](firecracker/snapshot/hygiene/linux-tests.txt)): 80 pass, 4 skip (three vsock
  loopback tests, and the privilege drop as the Lima user), 0 fail. As root the privilege drop passes, and its
  children show that the guest can set the clock while it keeps `CAP_SYS_TIME`, a child of it never can, and the
  guest can't once it has given the capability up.
- `N=10 hack/e2e.sh firecracker-snapshot` stops at its demo's first page, as #5's did: the create (warm, 2.1 s, over
  DevTools) passed, but the stand-in had no page request 10 s later
  ([`demo/`](firecracker/snapshot/hygiene/demo/trace.jsonl)). Its other steps ran one by one after it.
- verify on clones passes 29/29 ([`verify.json`](firecracker/snapshot/hygiene/verify.json)), all 23 escape probes
  refused as expected ([`probes.json`](firecracker/snapshot/hygiene/probes.json)), on a snapshot 2 minutes old: the
  first clone, the pool's, resumed 0.56 s behind deskboxd's clock and the second 2 min 26 s behind, and both read
  within a second of deskboxd's after their restores. Each kernel logged one VMGenID reseed, and their UUIDs, boot IDs
  and urandom bytes differed. No sandbox process is host root
  ([`host-uids.txt`](firecracker/snapshot/hygiene/host-uids.txt)), and no cgroup was left after stop.
- verify after a retake ([`retake/verify.json`](firecracker/snapshot/hygiene/retake/verify.json)): on the same
  deskboxd, once it had retaken its snapshot 15 minutes on, verify passes 29/29 with three clones: the pool's, from the
  first snapshot (restored 12 minutes before, its clock still deskboxd's), and two of the new one, which it compared.
  Its first two came from two snapshots, which failed the randomness check before the review's fix.

Restore, on `--pool 0`, N=10 each, at a load of 20-23:

| | p50 | p95 | min | max |
|---|---|---|---|---|
| restore to the guest's hello ([`hello-snapshot.txt`](firecracker/snapshot/hygiene/hello-snapshot.txt)) | 3.47 s | 7.39 s | 1.57 s | 7.39 s |
| the guest's clock set, with the drop of `CAP_SYS_TIME` on every thread ([`restore-steps.txt`](firecracker/snapshot/hygiene/restore-steps.txt)) | 152 ms | 310 ms | 99 ms | 310 ms |
| deskboxd's seed written to `/dev/urandom` | 20 ms | 62 ms | 5 ms | 62 ms |
| the kernel's reseed seen in its log | 35 ms | 54 ms | 4 ms | 54 ms |
| the CA swap | 2.09 s | 6.18 s | 0.96 s | 6.18 s |

The build agent's run of the same restore code, at a load of 9-13, had 1.92 s to the hello, and 76, 6 and 9 ms and
1.57 s for the steps; #5's restore to hello was 2.23 s at 14-20. A clone's restore moves with the Mac's load, the CA
swap's two certutil runs the most.

Two clones of one snapshot side by side ([`cloned.txt`](firecracker/snapshot/hygiene/cloned.txt)), read by the
session user in each:

| differs: each clone's own | the same: the template's |
|---|---|
| the kernel's uptime, boot ID, random UUID and urandom bytes; the text and stack of a process started for the probe; the clock | chromium's browser process: its PID and start, and where its text, libc and stack are; Xvfb's text; the 8 chromium processes; chromium's `Local State` randomization sources, autofill's ablation seed and session ID counter; its singleton cookie and dir |

Both kernels logged one reseed at a new VM generation ID.

What a chromium started fresh costs a sandbox, the start a restart in each clone would add (#34;
[`fresh-chromium.txt`](firecracker/snapshot/hygiene/fresh-chromium.txt)): a second chromium, headless, with the
guest's flags and an empty profile, started 15 s after the session's create, until it has printed a data: page. N=3
each, on `--pool 0 --allow-exec`, at a load of 26-31 at the start, rising to 59 during the clones' runs:

| | runs, s | p50 |
|---|---|---|
| booted microVM | 2.55, 1.86, 2.25 | 2.25 s |
| clone | 216.0, 230.6, 169.7 | 216.0 s |

Why a clone's is a hundred times a booted microVM's is not measured here; it is where #34 starts.

A clone's first page with and without the clock set, alternated in blocks by the build agent on a622cbe
([`first-page-ab3.txt`](firecracker/snapshot/hygiene/first-page-ab3.txt), load 10-16): 8.2 s p50 with #6's code (6
runs), 8.1 s with #6's code without its `clock_settime` (6 runs), 6.3 s with main's (4 runs); every navigate went
over DevTools. An earlier alternation at a load of 17-25 had #6 at 26.6 s and main at 19.7 s
([`first-page-ab.txt`](firecracker/snapshot/hygiene/first-page-ab.txt)); the control shows that was the load. A
navigate that types its URL in a clone this slow can still lose the first key, as in #5
([`typed-url-lost.txt`](firecracker/snapshot/hygiene/typed-url-lost.txt)).

The booted microVMs' regression on the same code, `N=10 hack/e2e.sh firecracker` at a load of 19-26
([`regression/e2e.txt`](firecracker/snapshot/hygiene/regression/e2e.txt)): demo 17/17, verify 27/27 with all 23 probes
refused as expected, no sandbox process host root and no cgroup left, and every create and reset over DevTools. A warm
reset reached the page request in 437 ms p50 (1780 p95) and a cold create in 3.81 s p50 (5.20 p95)
(`regression/firecracker/bench-pool{1,0}.json`), against 300 ms and 2.93 s in the build agent's run at 9-13.
