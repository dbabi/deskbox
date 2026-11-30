# Results

The checks and timings were produced by `N=20 hack/e2e.sh <runtime>` for runc, crun and runsc on 2026-11-30, after the
pool pacing in #2, merged with everything before it (the session recording from #11, the escape probes from #15, the
egress caps from #8 on at their defaults, no CPU cap); the log is [`e2e.txt`](e2e.txt). Each runtime ran on its own,
once the Mac's load average was under 30, and none had to be redone for load: it was under 35 at the end of each. An
earlier pass, before the fix to `hack/e2e.sh` below, failed under runsc at `host-uids.sh` (Pool pacing). The live
weight check is [`pool-weights.txt`](pool-weights.txt). Two full runs of #15's commit, while
the load rose to 58 and 45, are in [`e2e-contended.txt`](e2e-contended.txt): in the first a gVisor page never loaded,
and the second made cold starts on runc and gVisor 2.5 to 3.6 times slower. The density sweeps were produced by
`hack/density.sh <runtime>` and `hack/density.sh <runtime> 32 1.5` the same day, on #13's code; each one's log is next
to its JSON. All of it ran in the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB,
Debian 13, kernel 6.12.115. Raw data per runtime in `results/<runtime>/`. The Mac also ran other workflows' VMs: its
load average was 18-28 during the kept runs (first and last lines of each in `e2e.txt`) and 16-38 during the sweeps.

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
| runc | 4.02 | 409 ms | 1.99 s | 8 | 8 | 0 | 13 | 33.9 KB |
| crun | 4.16 | 372 ms | 1.92 s | 8 | 8 | 0 | 13 | 33.3 KB |
| runsc | 4.08 | 343 ms | 4.42 s | 18 | 9 | 0 | 19 | 29.1 KB |

- The GIF plays in real time: its frame delays add up to what the recording covers, to within 10 ms (1990, 1920 and
  4420 ms), and each frame shows what the trace says had happened by then. On runc: the text typed at 0.30 s, the
  page after the reload at 0.55 s, the blocked page at 1.03 s, the new sandbox's blank tab at 1.44 s (the reset ran
  from 1.22 to 1.41 s), and the page's first visit after it at 1.54 s.
- Each trace has every action of the demo in order (screenshot, mouse_move, left_click, type, cursor_position, key,
  navigate, reset) and none of the recorder's own screenshots. None failed or was cut. gVisor's is longer because its
  text box took 8 screenshots to appear, against 2.
- In #11's run the reload had not painted under gVisor when the demo took `03-reloaded.png`, 0.3 s after F5 (`git
  show 9f912b8:results/runsc/demo/03-reloaded.png`). In this run it had: `runsc/demo/03-reloaded.png` shows the
  returning visitor. The wait after F5 is still a fixed 300 ms.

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
| crun | 0 | create to first page request | 20 | 445.59 | 547.27 | 339.63 | 547.27 |
| crun | 0 | reset to first page request | 20 | 450.12 | 2219.54 | 343.85 | 2219.54 |
| crun | 0 | reset: sandbox swap | 20 | 224.02 | 1980.67 | 124.10 | 1980.67 |
| crun | 0 | reset: navigate keystrokes | 20 | 172.12 | 199.24 | 164.93 | 199.24 |
| crun | 0 | screenshot (1280x800 PNG) | 20 | 22.99 | 105.56 | 9.68 | 105.56 |
| crun | 1 | create to first page request | 20 | 229.14 | 353.31 | 219.50 | 353.31 |
| crun | 1 | reset to first page request | 20 | 234.54 | 244.91 | 222.41 | 244.91 |
| crun | 1 | reset: sandbox swap | 20 | 0.10 | 1.98 | 0.05 | 1.98 |
| crun | 1 | reset: navigate keystrokes | 20 | 179.30 | 187.46 | 169.46 | 187.46 |
| crun | 1 | screenshot (1280x800 PNG) | 20 | 21.39 | 58.65 | 11.58 | 58.65 |
| runc | 0 | create to first page request | 20 | 479.10 | 540.86 | 369.40 | 540.86 |
| runc | 0 | reset to first page request | 20 | 483.55 | 548.64 | 393.44 | 548.64 |
| runc | 0 | reset: sandbox swap | 20 | 256.99 | 321.06 | 170.18 | 321.06 |
| runc | 0 | reset: navigate keystrokes | 20 | 170.23 | 177.41 | 163.44 | 177.41 |
| runc | 0 | screenshot (1280x800 PNG) | 20 | 19.69 | 29.83 | 10.77 | 29.83 |
| runc | 1 | create to first page request | 20 | 233.67 | 254.19 | 203.95 | 254.19 |
| runc | 1 | reset to first page request | 20 | 233.51 | 248.05 | 171.41 | 248.05 |
| runc | 1 | reset: sandbox swap | 20 | 0.09 | 0.64 | 0.05 | 0.64 |
| runc | 1 | reset: navigate keystrokes | 20 | 176.87 | 191.62 | 165.00 | 191.62 |
| runc | 1 | screenshot (1280x800 PNG) | 20 | 23.25 | 41.63 | 10.43 | 41.63 |
| runsc | 0 | create to first page request | 20 | 1720.71 | 2459.85 | 833.92 | 2459.85 |
| runsc | 0 | reset to first page request | 20 | 2346.20 | 3330.70 | 1438.67 | 3330.70 |
| runsc | 0 | reset: sandbox swap | 20 | 1966.56 | 2934.36 | 1092.13 | 2934.36 |
| runsc | 0 | reset: navigate keystrokes | 20 | 235.58 | 297.19 | 201.00 | 297.19 |
| runsc | 0 | screenshot (1280x800 PNG) | 20 | 40.09 | 58.97 | 28.11 | 58.97 |
| runsc | 1 | create to first page request | 20 | 290.15 | 528.34 | 254.70 | 528.34 |
| runsc | 1 | reset to first page request | 20 | 350.07 | 468.07 | 267.95 | 468.07 |
| runsc | 1 | reset: sandbox swap | 20 | 0.10 | 0.46 | 0.05 | 0.46 |
| runsc | 1 | reset: navigate keystrokes | 20 | 244.05 | 291.30 | 214.35 | 291.30 |
| runsc | 1 | screenshot (1280x800 PNG) | 20 | 44.33 | 61.41 | 27.73 | 61.41 |

Reading the numbers (with n=20, p95 is the slowest run):

- With a warm pool, the sandbox swap is about 0.1 ms p50 and at most 2 ms: a channel receive and, since #2, one write
  of the sandbox's `cpu.weight` (Pool pacing, below). Reset to page is 234 ms on runc and 235 ms on crun at p50, and
  most of it is the keystroke navigation (177 and 179 ms): a 100 ms pause after ctrl+L plus 2 ms per character. A
  faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel the browser exposes instead
  of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 220-260 ms. gVisor
  takes about 2 s in this run (1.8 s in #11's, 1 s in #15's): chromium starting under systrap is the cost. With no
  pool there is no refill, so pacing plays no part in these. One crun reset took 2.2 s, 2.0 s of it the swap; the
  next slowest took 0.5 s.
- runc's and crun's warm resets to page are 234 and 235 ms p50. v0's N=20 run had 241 and 236 (`git show
  1da0262:results/README.md`) and #11's N=10 run 252 and 243, so neither regressed (#2's done-when). Under both the
  refill still starts at once (`--refill-delay` 0), now at `cpu.weight` 1, and all 20 creates and 20 resets were warm.
  The page request reaches the stand-in 55-56 ms p50 after the API answers, as before (the bench polls the stand-in
  every 50 ms).
- gVisor's warm pool is what #2 paces (`DECISIONS.md` 23). Reset to page is 350 ms p50 and 468 ms p95. Create to page
  is 290 and 528 ms; the slowest was the first create after deskboxd started, and the next slowest 376 ms. The
  screenshot right after the create is 61 ms p95. v0's N=20 run had p95s of 7318, 4008 and 2015 ms: 3 of its 20
  resets, 3 creates and 1 screenshot took over 1 s. This run has none over 0.53 s. #11's N=10 run had no spike either,
  but a reset at 620 ms p50 and 631 ms p95, at a load of 21-22 against 18-28 here. Both parts of the reset that grew
  in #11's run are smaller now: the keystroke navigation (244 ms p50, 363 then) and the new browser's wait from the
  API's answer to the page request (the median of the per-run differences: 107 ms, 237 then). With the refill 2 s
  behind the claim, no chromium boots beside them (`pool-weights.txt`). The egress caps cost nothing measurable: with
  the same deskboxd, caps off and on, alternated twice (N=10 each, `runsc/caps-ab/`), the means of the 20 runs per arm
  are 599 and 618 ms (reset to page, permutation p=0.44) and 397 and 407 ms (create to page, p=0.59).
- Screenshot is GetImage plus PNG encode in the guest, then base64 in JSON to the Mac.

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
  first (`e2e.txt`'s header).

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
