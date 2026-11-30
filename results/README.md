# Results

The checks and timings were produced by `N=10 hack/e2e.sh <runtime>` for runc, crun and runsc on 2026-11-30, after the
session recording in #11, merged with everything before it (the escape probes from #15, the egress caps from #8 on at
their defaults, no CPU cap); the log is [`e2e.txt`](e2e.txt). Each runtime ran on its own, once the Mac's load average
was under 30, and none had to be redone: the load was under 35 at the end of each. Two full runs of #15's commit, while
the load rose to 58 and 45, are in [`e2e-contended.txt`](e2e-contended.txt): in the first a gVisor page never loaded,
and the second made cold starts on runc and gVisor 2.5 to 3.6 times slower. The density sweeps were produced by
`hack/density.sh <runtime>` and `hack/density.sh <runtime> 32 1.5` the same day, on #13's code; each one's log is next
to its JSON. All of it ran in the deskbox Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB,
Debian 13, kernel 6.12.115. Raw data per runtime in `results/<runtime>/`. The Mac also ran other workflows' VMs: its
load average was 21-22 during the kept runs (first and last lines of each in `e2e.txt`) and 16-38 during the sweeps.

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
| runc | 4.06 | 414 ms | 1.97 s | 8 | 8 | 0 | 13 | 33.2 KB |
| crun | 4.07 | 425 ms | 1.96 s | 8 | 8 | 0 | 13 | 34.2 KB |
| runsc | 3.95 | 463 ms | 3.80 s | 15 | 8 | 0 | 18 | 35.8 KB |

- The GIF plays in real time: its frame delays add up to what the recording covers, to within 10 ms (1970, 1960 and
  3800 ms), and each frame shows what the trace says had happened by then. On runc: the text box half typed at
  0.30 s, the page after the reload at 0.53 s, the blocked page at 1.02 s, the new sandbox's blank tab at 1.44 s
  (the reset ran from 1.22 to 1.40 s), and the page's first visit after it at 1.52 s.
- Each trace has every action of the demo in order (screenshot, mouse_move, left_click, type, cursor_position, key,
  navigate, reset) and none of the recorder's own screenshots. None failed or was cut. gVisor's is longer because its
  text box took 7 screenshots to appear, against 2.
- Under gVisor the reload had not painted when the demo took `03-reloaded.png`, 0.3 s after F5, so this run's
  `runsc/demo/03-reloaded.png` shows the page before the reload; the recording has it painted by 2.34 s, 0.93 s after
  F5. gVisor ran slower all through this run (timings below, which don't record), and a recording adds its
  screenshots' wait and CPU, so one run can't say how much of it is which.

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
| crun | 0 | create to first page request | 10 | 440.11 | 459.50 | 334.70 | 459.50 |
| crun | 0 | reset to first page request | 10 | 446.00 | 457.82 | 390.59 | 457.82 |
| crun | 0 | reset: sandbox swap | 10 | 218.89 | 234.89 | 163.89 | 234.89 |
| crun | 0 | reset: navigate keystrokes | 10 | 170.44 | 181.31 | 166.25 | 181.31 |
| crun | 0 | screenshot (1280x800 PNG) | 10 | 19.70 | 24.56 | 10.21 | 24.56 |
| crun | 1 | create to first page request | 10 | 236.68 | 252.25 | 229.53 | 252.25 |
| crun | 1 | reset to first page request | 10 | 242.94 | 263.80 | 232.82 | 263.80 |
| crun | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| crun | 1 | reset: navigate keystrokes | 10 | 187.30 | 209.17 | 178.32 | 209.17 |
| crun | 1 | screenshot (1280x800 PNG) | 10 | 40.36 | 50.74 | 20.13 | 50.74 |
| runc | 0 | create to first page request | 10 | 486.56 | 500.54 | 463.09 | 500.54 |
| runc | 0 | reset to first page request | 10 | 487.00 | 526.16 | 462.88 | 526.16 |
| runc | 0 | reset: sandbox swap | 10 | 259.50 | 296.74 | 237.91 | 296.74 |
| runc | 0 | reset: navigate keystrokes | 10 | 172.99 | 175.77 | 169.80 | 175.77 |
| runc | 0 | screenshot (1280x800 PNG) | 10 | 19.67 | 25.00 | 14.65 | 25.00 |
| runc | 1 | create to first page request | 10 | 240.62 | 250.54 | 228.94 | 250.54 |
| runc | 1 | reset to first page request | 10 | 252.25 | 264.62 | 230.02 | 264.62 |
| runc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runc | 1 | reset: navigate keystrokes | 10 | 198.44 | 209.02 | 174.31 | 209.02 |
| runc | 1 | screenshot (1280x800 PNG) | 10 | 37.88 | 56.30 | 17.98 | 56.30 |
| runsc | 0 | create to first page request | 10 | 1446.56 | 1586.76 | 1105.44 | 1586.76 |
| runsc | 0 | reset to first page request | 10 | 2115.16 | 2346.79 | 1714.42 | 2346.79 |
| runsc | 0 | reset: sandbox swap | 10 | 1827.30 | 2019.33 | 1456.10 | 2019.33 |
| runsc | 0 | reset: navigate keystrokes | 10 | 223.87 | 230.08 | 203.82 | 230.08 |
| runsc | 0 | screenshot (1280x800 PNG) | 10 | 44.30 | 45.03 | 31.73 | 45.03 |
| runsc | 1 | create to first page request | 10 | 389.35 | 436.56 | 310.37 | 436.56 |
| runsc | 1 | reset to first page request | 10 | 620.04 | 630.76 | 566.30 | 630.76 |
| runsc | 1 | reset: sandbox swap | 10 | 0.00 | 0.00 | 0.00 | 0.00 |
| runsc | 1 | reset: navigate keystrokes | 10 | 362.82 | 420.67 | 354.47 | 420.67 |
| runsc | 1 | screenshot (1280x800 PNG) | 10 | 61.87 | 74.75 | 47.85 | 74.75 |

Reading the numbers:

- With a warm pool, the sandbox swap costs microseconds (a channel receive). Reset to page is 252 ms on runc and
  243 ms on crun at p50, and most of it is the keystroke navigation (198 and 187 ms): a 100 ms pause after ctrl+L
  plus 2 ms per character. A faster pause dropped keys under gVisor (`DECISIONS.md` 11). Navigating over a channel
  the browser exposes instead of the keyboard would remove most of it.
- Without a pool, a runc or crun sandbox goes from nothing to a mapped chromium window in about 220-260 ms. gVisor
  takes about 1.8 s in this run (1 s in #15's): chromium starting under systrap is the cost.
- runc's and crun's warm resets to page are 18 and 41 ms under #15's run (271 and 283 ms then), and 10 and 4 ms over
  #13's (242 and 239; v0, N=20, had 241 and 236: `git show 1da0262:results/README.md`). The keystroke navigation is
  5 and 36 ms of the drop (203 and 223 ms then). The page request reaches the stand-in 55-56 ms p50 after the API
  answers, against 60 then (the bench polls the stand-in every 50 ms). Cold, both are within 30 ms of #15's run.
- gVisor's warm reset to page is 620 ms p50 and its cold create to page 1447 ms, against 311 and 840 ms in #15's run
  and 551 and 1402 ms in #13's. This change touches neither deskboxd nor the guest, and `bench` does not record, so
  the difference is run to run, not code: gVisor's start moves the most with the Mac's load, which was 21-22 here
  and 16-20 in #15's kept run. #15's commit had 722 and 3032 ms (medians of the per-run lines) in the second run of
  `e2e-contended.txt`, at a load of 25-45. The warm reset grew in two places: the keystroke navigation (363 ms p50,
  258 then), and the wait from the API's answer to the page request (262 ms, 54 then), which is the new browser's
  own work. The egress caps cost nothing measurable: with the same deskboxd, caps off and on, alternated
  twice (N=10 each, `runsc/caps-ab/`), the means of the 20 runs per arm are 599 and 618 ms (reset to page,
  permutation p=0.44) and 397 and 407 ms (create to page, p=0.59).
- v0's run had gVisor warm-pool p95s of 4-7 s; this run has 0.44 s (create) and 0.63 s (reset), so the spikes come
  and go. They look like the pool refilling in the background while the session's browser loads: both compete for
  the VM's 4 vCPUs, and a booting chromium under gVisor is CPU-heavy. Pacing refills behind active sessions is on the
  roadmap.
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
