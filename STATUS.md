# Status

Updated 2026-12-01.

## v0: done

| Done-when item | Evidence |
|---|---|
| A session starts; a scripted driver opens a page, takes screenshots and types | `results/<runtime>/demo/demo.json`, `01-page.png` ... `05-after-reset.png` |
| Egress outside the allowlist fails | `results/<runtime>/verify.json` (proxy 403s, CONNECT refused, no route, no DNS), `demo/04-blocked.png` |
| Reset returns the session to a clean state | `verify.json` (marker files gone, credential rotated), `demo.json` (cookie jar empty after reset) |
| `results/` has the start and reset times | `results/<runtime>/bench-pool1.json`, `bench-pool0.json`, summary in `results/README.md` |

Runtimes: runc, crun, gVisor (runsc, systrap platform) and Firecracker microVMs all pass the same demo (17/17: the
session recording, the DevTools path and an HTTPS page with the session credential among them) and isolation checks
(26/26 for a container, 27/27 for a microVM: all 23 escape probes refused as expected, Yama ptrace scope 1 and six
HTTPS checks among them), with no sandbox process running as host root and no cgroup left behind. The latest run
(#31, `N=20 hack/e2e.sh runc crun runsc firecracker`) is on main after #5 (b93bb1e), with every roadmap change merged
so far: the egress caps on at their defaults (they refused nothing), no CPU cap, no snapshots. Numbers in
`results/README.md`: warm-pool reset to first page request p50 47 ms (runc), 42 ms (crun), 194 ms (gVisor) and 317 ms
(Firecracker), and gVisor's p95 442 ms; without a pool 375, 348, 1797 and 2680 ms p50. The Mac's load average was
25-29 during the container runs and 14 during Firecracker's, from other workflows' VMs. With the same deskboxd and
guest, #5's regression run (N=10, at 11-28) had 20, 24, 139 and 248 ms warm, and this run's first passes of runc and
crun, at up to 40 and 37, had slower cold resets than the kept ones (667 and 537 ms p50, against 375 and 348): the
timings move with the load. Earlier N=20 runs gave, warm: #7's (load 10-18) 21, 17 and 133 ms and a gVisor p95 of
252 ms; #1's, the first over DevTools, 23, 22 and 198 ms and 435 ms; #14's, which typed URLs, 236, 243 and 461 ms
and 783 ms; #2's 234, 235 and 350 ms and 468 ms; v0's 241, 236 and 477 ms and 7318 ms (`results/README.md` has the
table). #14's A/B shows tracing costs nothing measurable, and an A/B on gVisor with the egress caps off and on shows
no measurable cost from them either (`results/README.md` reads both).
Density (#31's sweeps): 20 runc sessions and 15 gVisor ones fit in the VM above a 20% memory floor, at 210 and 273 MiB
of VM memory each (22 and 16 at 198 and 272 MiB in #13's run); in #13's run 22 crun sessions fit, at 202 MiB.

Firecracker (#4): every sandbox can be a microVM instead (`--runtime firecracker`), with the same guest, over vsock,
on a guest kernel deskbox builds from kernel.org's source with Firecracker's CI config and Yama. It passes the same
demo and isolation checks as the containers, with every VMM running as an unprivileged host uid and no cgroup left
behind; verify has 27 checks for a microVM, the pids limit among them. In #31's run, at a Mac load of 14, a cold boot
took 2.3 s p50, 1.75 s of it chromium's start, and a warm reset reached the page request in 317 ms p50, all of it a
fresh chromium's first navigate. #4's own runs had 1.8 s and 229 ms at a load of 9 on Firecracker's CI kernel, and
3.0 s and 356 ms at 21-33 on deskbox's, and an A/B of the two kernels under one load shows no cost from deskbox's
(`results/firecracker/`, `DECISIONS.md` 27). Firecracker's kept run is its third: the first failed the demo's
recording-rate check behind a 1.5 s reset, and the second ended at a load of 55 (`results/e2e.txt`).

Firecracker snapshots (#5): with `--snapshot` too (off by default), every microVM is a clone of one snapshot of a
template that no session used, with its own VMM, uid, cgroup, sockets, credential and CA (`DECISIONS.md` 28). In the
VM, at a Mac load of 10-35, clones pass verify 27/27 with all 23 probes refused as expected, a restore reaches the
guest's hello in 1.95 s p50 against 2.07 s for a boot (alternated, N=20 each), and an idle clone holds 254-264 MiB, of
which 190-199 MiB is shared with the other clones, against 538-548 MiB for a booted microVM. A clone's first page is
slow here, though: 6.6 s p50 from a cold create and 9.3 s from a warm one (2.2 and 0.27 s booted), so the demo stops
at its first page. A clone's memory is the snapshot's file in 4 KiB pages, and under nested virtualization each first
touch of one goes through both hypervisors (`results/firecracker/snapshot/`). On #5's code, runc, crun, runsc and
Firecracker booting in full pass demo 17/17, verify 26/26 and 27/27 and the 23 probes (`N=10 hack/e2e.sh`,
`results/firecracker/snapshot/regression/`).

Clone hygiene (#6): each clone sets its wall clock to deskboxd's at its restore, adds 32 bytes from deskboxd to its
kernel's pool, and refuses the restore unless its kernel logged the reseed of its random number generator at the new VM
generation ID Firecracker gives each restore (VMGenID); verify checks two clones of one snapshot for it, 29 checks for a
clone in all (`DECISIONS.md` 29). In the VM, at a Mac load of 14-28, clones pass verify 29/29, and again after deskboxd
has retaken its snapshot, with three clones; a clone restored 2.4 minutes after its snapshot read within a second of
deskboxd's clock (on main one read 6 min 39 s behind), and the new steps cost about 0.2 s of a restore. What the
template's processes made before the snapshot, chromium's random state, memory layouts and profile identifiers among it,
stays every clone's (#34): a chromium started fresh in a clone took 170-231 s, against 1.9-2.6 s booted. On #6's code,
booted Firecracker passes demo 17/17, verify 27/27 and the 23 probes (`results/firecracker/snapshot/hygiene/`).

## What works

- `deskboxd` in the Lima VM: loopback API, warm pool, per-sandbox egress proxy, stand-in upstream.
- Computer-use actions (Anthropic tool vocabulary) over X11/XTEST, screenshots via GetImage.
- Egress allowlist with pinned dialing and non-public refusal; per-session fake credentials injected on plain HTTP
  and HTTPS. Allow rules match host names only, so a malformed name costs no lookup.
- HTTPS credentials: for CONNECT to a credential host, the proxy terminates the sandbox's TLS with a leaf from a CA
  deskboxd makes per sandbox at boot, adds the credential to each request inside and opens TLS of its own to the host.
  The CA's key stays in deskboxd and goes with the sandbox, so reset rotates it. Every other CONNECT stays an opaque
  tunnel, and so does one to a credential host that doesn't start TLS (ws://). The guest puts the CA's certificate in
  chromium's NSS store with certutil while Xvfb starts. TRACE and TRACK to a credential host get 405, since an upstream
  that answers them sends the credential back. An intercepted tunnel meets the egress caps as any tunnel: one slot,
  its upstream bytes metered, and `byte_limit` before the credential once the budget is spent. In #31's run the
  demo's `06-https.png` shows the stand-in over HTTPS with the session credential and no interstitial on runc, crun,
  gVisor and Firecracker, and verify's six HTTPS checks pass: the store trusts the CA, the guest got its certificate
  and no key, HTTPS to the credential host chains to it with a live credential, no private key is in the sandbox, a
  host without a credential stays opaque, and reset brings a new CA. In #7's run certutil took 7.6, 5.5 and 71 ms p50
  on runc, crun and gVisor and was done before X in all 30 measured cold boots (`results/nss-trust.txt`,
  `DECISIONS.md` 26).
- Egress caps: requests and tunnels in flight per sandbox (`--egress-conns`, default 64, `429 conn_limit`), and a byte
  budget per session that lasts across resets (`--egress-bytes`, default 1 GiB, `403 byte_limit`). Each upstream
  connection also costs 512 bytes plus its name, so empty tunnels and refused lookups end at the cap too. A
  connection that crosses the cap is cut there. In #8's run, a 4096-byte budget let two GETs of the stand-in page
  through, cut the third and refused the rest (`results/runc/egress-caps.txt`).
- Tests pin DNS rebinding (one lookup per connection; only the checked answers are dialed) and redirects to off-list
  hosts (passed back unfollowed; the follow-up meets the allowlist before any lookup).
- Egress log export: `GET /v1/sessions/{id}/egress?format=jsonl` gives one decision per line, oldest first, each with
  the generation of the sandbox it came from. A session keeps its last 1000 allowed and 1000 refused decisions, and the
  `Deskbox-Egress-Dropped-Allowed` and `-Refused` headers count what the caps dropped. A decision still in flight at a
  reset is logged under the old generation. `client.EgressJSONL` fails closed on a log that may not be whole.
- API on a Unix socket, authorized by the kernel's peer credentials (`--socket`, `--allow-uid`, `--allow-gid`).
  Loopback TCP without auth stays the default; `--listen=` turns it off. In #12's run, root and a uid in the socket's
  group only as a supplementary one were served; a uid outside the group failed at connect(2), and with the socket
  chmod 0666 by hand it got 403 and one log line per request, `OPTIONS *` included (`results/api-socket.txt`).
- Reset swaps in a warm sandbox and revokes the old credential.
- Navigation over chromium's DevTools pipe (`--remote-debugging-pipe`: two anonymous pipes on its fds 3 and 4, no TCP
  port). `navigate` sends an http or https URL with `Page.navigate` to the browser's one tab and returns when the
  page's response starts, at most 2 s; anything else, a browser with several tabs, and any DevTools failure are typed
  as before. The browser starts on `data:,`, so after create and reset the page, not the address bar, has the
  keyboard. In #1's run every create and reset went over DevTools on runc, crun and gVisor, and a warm reset reached
  the page request in 23, 22 and 198 ms p50 (typed, in #14's run: 236, 243 and 461); in #31's, at a higher load,
  every one did on all four runtimes, and a warm reset took 47, 42, 194 and 317 ms on runc, crun, gVisor and
  Firecracker. In a live session in #1's run only the guest and chromium's browser process held the pipe
  (`results/devtools-path.txt`, `DECISIONS.md` 25).
- Warm-pool pacing: a refill boots `--refill-delay` after the latest claim began (default 2 s under runsc, 0 under
  runc and crun), at `cpu.weight` 1, and the claim raises the sandbox to 100; one whose weight can't be raised is
  dropped, never handed out. A sandbox booted for a waiting session keeps the kernel's default of 100. In #2's run,
  gVisor's warm reset to page was 350 ms p50 and 468 ms p95 over 20 runs (v0: 477 and 7318), with no create, reset or
  screenshot over 0.53 s; runc's and crun's warm reset p50s were 234 and 235 ms (v0: 241 and 236). In #31's, at a
  load of 25-29, gVisor's p95 was 442 ms, and no warm create, reset or screenshot took over 0.76 s. A live look in #2's
  run showed the warm sandbox at 1 and the claimed one at 100 under all three runtimes, and under runsc the refill
  2.16 s after the claim (`results/pool-weights.txt`, `DECISIONS.md` 23).
- Per-sandbox CPU cap: `deskboxd --cpus C` gives every sandbox a CFS quota of C CPUs (C × 100 ms per 100 ms, in its
  cgroup's `cpu.max`); 0, the default, writes no quota and leaves the spec as it was. In #13's run at 1.5 CPUs, every
  runc, crun and gVisor sandbox read `150000 100000` and was throttled while chromium started, and not after. A capped
  cold session reached its page 127-149 ms later on runc and crun and 360 ms later on gVisor
  (`results/<runtime>/density-sweep-cpus1.5.json`).
- Density sweep: `hack/density.sh <runtime> [K] [CPUS]` (`deskbox density`) adds cold sessions until one more would
  take the VM's available memory under 20%, and records each session's load time, the VM's memory, and per sandbox its
  cgroup memory and CPU and its Pss, counted once per address space. In #31's sweeps 20 runc sessions fit and 15
  gVisor ones (22 crun sessions in #13's). Chromium's file pages are shared between sandboxes under every runtime: the
  first sandbox's Pss_File falls as 1/n (runc 234 MiB alone, 12 MiB with 20 sessions; gVisor 287 and 21 MiB with 15).
  A gVisor session costs 63 MiB more than a runc one, and a runc one 12 MiB more than in #13's sweep, nearly all of it
  anon; why is not known (`results/README.md`).
- Escape probes: `deskbox verify --probes` runs `deskbox-guest probe` in a live sandbox. Its 23 probes try ptrace of
  PID 1, mount and umount2, kernel keyrings, packet and raw sockets, io_uring, bpf, perf events, userfaultfd, new
  namespaces and setns, kexec_load, init_module, open_by_handle_at, a device node, writes to /proc/sys and /sys,
  /proc/kcore, chroot and setuid(0). Each names the errnos that count as its refusal; an escape, another errno or a
  probe that could not run fails `verify`. In #31's run all 23 were refused on runc, crun, gVisor and Firecracker
  (`results/<runtime>/probes.json`). The VM runs with Yama ptrace scope 1, and the seccomp profile denies keyctl
  (`DECISIONS.md` 21).
- `deskbox agent --task ...` runs Claude's computer-use loop from the Mac (Claude Opus 5.5, the
  `computer_toolset_20260801` toolset) against a new session on the stand-in app, or `--session <id>`: screenshot,
  model, actions, repeat. The key comes from `ANTHROPIC_API_KEY` and goes only to Anthropic's API, never to deskboxd.
  `agent.json` in `--out` keeps each step, its screenshots and what the stand-in page received. Tested against a fake
  Messages API and the real API handler on a fake runtime; it has not run against the real API yet.
- Session recording: `deskbox demo --record` screenshots the session through the API at a fixed rate (`--fps`,
  default 4, at most 10) and writes `recording.gif` and `trace.jsonl` beside `demo.json`. The GIF is halved to
  640x400 on a fixed palette, each frame only what changed; the trace has every action and reset, with its start on the
  GIF's clock and its duration. Both are bounded, since the guest is untrusted. The rate holds only between actions: a
  screenshot waits behind any action in flight, and the demo fails on a gap over 4 intervals. In #31's run the
  recording held 4.00-4.35 fps with no gap over 369 ms on runc, crun, gVisor and Firecracker; Firecracker's first pass
  failed the gap check behind a 1.5 s reset (`results/<runtime>/demo/`, `results/e2e.txt`, `DECISIONS.md` 22).
- Per-session traces: `GET /v1/sessions/{id}/trace` gives a timeline per create and reset, on deskboxd's clock: the
  call, the claim, the sandbox's boot (prepare, runtime start, guest hello), X ready, the browser window and the
  DevTools attach as the guest reported them, navigate, and the stand-in's first page request. A warm sandbox's boot
  has negative offsets: it happened in the pool. The guest's times are dropped, not clamped, if they are out of order
  or don't fit between the runtime start and the hello. A session keeps its last 32 generations, and a reset whose
  navigate failed is one too, with its error. `deskbox bench --trace` saves every run's trace, and
  `hack/trace-svg.py` draws the median one as an SVG timeline. In #31's run all 320 traced creates and resets on
  runc, crun, gVisor and Firecracker had every span, the guest's three among them, and the API's timings equal to the
  spans. On deskboxd's clock a warm reset reaches the page request in 32 ms on runc, 7 ms before the call returns;
  under gVisor in 114 ms, and the browser answers `Page.navigate` 71 ms after that. A cold gVisor boot is 1.6 s of
  guest: 1.2 s of chromium's start and 136 ms of DevTools attach (`results/<runtime>/trace-pool{1,0}.{json,svg}`,
  `results/trace-check.txt`, `DECISIONS.md` 24).
- Firecracker microVMs: `deskboxd --runtime firecracker` boots each sandbox as a microVM (Firecracker v1.18.0, 2
  vCPUs and 1 GiB by default, at most 2 and 1.5 GiB) from the shared rootfs as a read-only ext4 image
  (`image/build-ext4.sh`) and an initrd of just deskbox-guest. Its kernel is kernel.org's 6.18.62 with Firecracker's CI
  config and Yama, built in the VM by `image/build-kernel.sh` (462 s to provision); the config in `image/kernel/` is
  the one the CI kernel embeds, line for line. The guest is the VM's init: it mounts what a container gets, sets Yama
  scope 1 and the pids limit as RLIMIT_NPROC, drops to uid 1000 with no capabilities and no_new_privs under a seccomp
  denylist of the probed calls, and reaches deskboxd over vsock, which Firecracker maps onto the Unix sockets
  `v.sock_1024` (ctl) and `v.sock_1025` (egress). There is no network device. Each VMM runs as the sandbox's own
  unprivileged host uid, in its cgroup and in a network namespace with only lo. In #31's run demo passes 17/17 and
  verify 27/27, and at a Mac load of 14 a cold boot was 2320 ms p50 (190 ms of kernel and init) and a warm reset
  reached the page in 317 ms p50. In #4's first run, at a load of 9 on the CI kernel, they were 1812 and 229 ms, and
  #4's A/B had 169 ms of kernel and init with `quiet` and 1906 ms without (`results/firecracker/`, `DECISIONS.md`
  27).
- Firecracker snapshots: `deskboxd --runtime firecracker --snapshot` boots a template like a pool sandbox, snapshots
  it once it is idle at a session's CPU weight (Firecracker's Full snapshot, its memory file on the VM's disk), and
  destroys it; every sandbox is then restored from the snapshot by a VMM of its own, through the VMM's API, with its
  own vsock socket (`vsock_override`). The guest, told on vsock port 1027, swaps its template's CA for its sandbox's
  in chromium's NSS store, keeps the message for verify, attaches to chromium again and says hello again. A new
  template is snapshotted in the background every 15 minutes, while clones go on restoring from the one before, and
  no clone is restored from a snapshot 30 minutes old, so only clones restored within 30 minutes of one another share
  a template's processes. Each deskboxd keeps its snapshots in a dir of its own and removes it when it stops.
  `hack/hello-time.sh` times restores to the hello, `hack/clone-memory.sh` reads each VMM's guest memory, and
  `hack/e2e.sh firecracker-snapshot` runs the checks on clones (`results/firecracker/snapshot/`, `DECISIONS.md` 28).
- Clone hygiene: the restore message gives the guest deskboxd's clock, written as it is sent, and 32 bytes from
  `crypto/rand`. The guest sets `CLOCK_REALTIME` to that clock, writes the bytes to `/dev/urandom`, and waits up to
  10 s for its kernel's log to show one more `random: crng reseeded due to virtual machine fork` than at the
  template's boot (VMGenID); without it the restore fails. Only a template's PID 1 keeps `CAP_SYS_TIME` (permitted and
  effective, with no bounding, inheritable or ambient set and no_new_privs), and it gives it up as it sets the clock,
  so a clone's PID 1 has no capability by its hello. deskbox's kernel options pin `CONFIG_VMGENID=y`. verify reads two
  clones of one snapshot, or three when a retake came between the first two, and checks each kernel's one reseed,
  their UUIDs, boot IDs and urandom bytes, and each clone's clock against deskboxd's `Date`
  (`results/firecracker/snapshot/hygiene/`, `DECISIONS.md` 29).
- Unit tests for every package (`go test -race ./...`), `go vet`, gofmt, shellcheck on all scripts.
- Go fuzz targets for the guest framing, the allow rules and the proxy, with seed corpora under `testdata/fuzz`. CI
  runs each for 30 s on every pull request and weekly (`.github/workflows/fuzz.yml`).

## Next

The plan for v1 is `docs/design/PLAN.md`: milestones 6-11, each with a gate that must pass before the next one
starts, and one issue per piece of work (`DECISIONS.md` 30). The list below is what each merged change left open.

0. Navigate without the keyboard: done (#1, `DECISIONS.md` 25). In #1's run a warm reset reached the page request in
   17 ms on runc at p50 on deskboxd's clock, against 205 typed in #14's run. Left: gVisor, where it took 115 ms (456
   typed) and navigate 195, since the browser answers `Page.navigate` 69 ms after the stand-in has the request (114,
   190 and 71 ms in #31's run), and Firecracker, where navigate is 311 ms and the answer comes 84 ms after the request
   (#31's run). Each navigate the bench times is a freshly started chromium's first (it claims the pool about 20 ms
   after the hello); in one live session a reset 1 s after the refill navigated in 22 ms. Measure a fresh gVisor
   chromium's first navigates against later ones. Also from #1: a DevTools navigate leaves the keyboard focus where it was, so after an agent clicks the
   address bar and calls navigate, keys still go to the address bar (the keyboard path moved focus to the page).
1. Firecracker backend: boot (#4), snapshots (#5) and clone hygiene (#6) done (`DECISIONS.md` 27-29). Next: #34, since
   clones still share what their template's processes made before the snapshot: chromium's random state, memory layouts,
   stack canaries and profile identifiers. Making them each clone's own means a chromium started in each clone, the
   start the snapshot saves, and in this VM a chromium started fresh in a clone took 170-231 s, against 1.9-2.6 s in a
   booted microVM (`results/firecracker/snapshot/hygiene/fresh-chromium.txt`); measure it on bare metal (#16) before
   choosing. From #6: the reseed check matches the kernel's log text, so a kernel that rewords the line fails every
   restore, closed and at once; deskboxd's seed enters the generator only at its next reseed, at most a minute later
   (the reseed at the restore is VMGenID's); a template's PID 1 holds `CAP_SYS_TIME` from its boot to its snapshot, and
   a clone's until its restore message, while no session runs; clones on x86 are untested (#16). From #5: in this VM a
   clone's first page takes 6.6-9.3 s p50 and its first screenshot 3.6-6.0 s, first touches of 4 KiB pages through two
   hypervisors; whether clones beat boots without nested virtualization is for the bare-metal runs, and if not, the
   likely change is huge pages for clone memory, which Firecracker restores only through userfaultfd. A restore beside
   another clone at work took 20.9 s p50 against 1.5 s alone, and a warm pool's refill restores beside the clone just
   claimed: a refill delay under `--snapshot` is unmeasured. A navigate whose own DevTools exchange passes 2 s still
   types the URL, which a clone that slow can lose (one in 7 creates after the fix). The CA swap is two certutil
   processes; certutil's batch mode could make it one. A retake's template is one microVM more than `--max` and `--pool`
   for its few seconds, and deskboxd's memory check does not count it. Also from #4: the microVM's seccomp filter is a
   denylist of the probed calls, not the container's allowlist profile; the VMM is not jailed (no chroot or mount
   namespace); a VMM keeps any guest memory it has touched, so `--max` is 3 under Firecracker by default and deskboxd
   refuses a setup that could not hold every microVM at its full memory. Screenshots are slower than in a container (97
   ms p50, against 31 on runc and 37 on gVisor). deskbox's kernel drops the options only Amazon Linux's tree has; #6 did
   not need SYSGENID among them (`DECISIONS.md` 29). The first full run on the review's code ended when Apple's
   Virtualization framework stopped the Lima VM (`results/firecracker/vm-crash.txt`); it has not happened since, and why
   is not known.
2. HTTPS credential injection: done (#7, `DECISIONS.md` 26). Follow-ups: intercepted HTTPS is HTTP/1.1 only and drops
   WebSocket upgrades, so wss:// to a credential host fails (ws:// is an opaque tunnel without the credential). The
   CA has no name constraints, since it is made before a session claims the sandbox. Real credential hosts are checked
   against the VM's system roots, a path no test exercises (tests send no third-party traffic). An intercepted tunnel
   costs the byte budget nothing until its first request, so its handshakes with the proxy are bounded only by the
   slot cap. A credential host that echoes request headers, such as a debug endpoint, shows the sandbox its credential.
3. Run `deskbox agent` with a real key (owner's step): on the stand-in task in milestone 6 (#54), then on 10 fixture
   tasks in milestone 7 (#10). The loop is built (`DECISIONS.md` 19); the run's `agent.json` and screenshots go in
   `results/agent/`, with the steps in #21.
4. Video capture: done (#11), as `deskbox demo --record` (`DECISIONS.md` 22). Follow-ups: capture in the guest at a
   fixed rate, independent of the action slot, and mp4 are out of scope for v1 (`DECISIONS.md` 30; `deskbox agent`
   doesn't record yet). Found while building it: deskboxd passes the guest's error text through unbounded (up
   to 32 MiB per 400 answer; cap it in `sandbox.do`), and `demo`'s `dark` decodes the guest's PNG with no size check.
   In #11's run under gVisor, the demo's fixed 300 ms wait after F5 took `03-reloaded.png` before the reload painted
   (in #2's run it had painted). The gap check fails the demo when one action takes over 1 s: Firecracker's first pass
   in #31's run did, behind a 1.5 s reset, as did #5's regression run behind a 1.1 s navigate (`results/e2e.txt`).
5. Density follow-ups. Under a 1.5 CPU cap a gVisor guest sees 2 CPUs (runsc's `--cpu-num-from-quota`, on by
   default) but a runc guest still sees all 4 (`results/cpu-cap-nproc.txt`), so chromium sizes its thread pools for
   CPUs it can't use at once; measure whether showing a capped runc or crun guest fewer CPUs speeds its start. One
   gVisor sweep had sessions 2 to 6 load in 10-38 s while their sandboxes used 47-122 s of CPU each
   (`results/runsc/density-sweep-contended.json`); the next sweep did not, and why is not known. The sweep judges the
   next session by the last one, so it can end just under the floor (crun: 19.9%). In #31's sweep a runc session cost
   210 MiB of VM memory, 12 MiB more than in #13's, nearly all of it anon, while a gVisor one cost the same; measure
   why (an A/B of #13's deskboxd and guest against main's, in one VM boot) before reading density changes off runs
   that far apart.
6. Keep the fuzz corpus between the weekly runs, so the search goes deeper over time; today each run starts from the
   checked-in seeds.
7. Egress rates and idle connections. The caps are a total and a concurrency limit, not per-second rates: a sandbox
   can still spend its budget as a burst of handshakes to an allowed host (a token bucket is the upgrade). Idle
   keep-alive connections to `egress.sock` don't count against the in-flight cap; they are bounded only by the
   sandbox's pids and open-file limits.
8. Lower the proxy's `MaxHeaderBytes` from net/http's 1 MiB default (#49). The proxy already refuses hosts over 253
   bytes, since no allow rule matches them, and the egress log cuts them; but each request still holds up to 1 MiB of
   deskboxd's memory while in flight.
9. The API socket's follow-ups. The driver and `internal/client` speak TCP only; a `unix:` base URL would let them use
   the socket. `vm/deskboxd.sh` waits on the TCP `/healthz`, so a socket-only start (`--listen=`) through it reports
   a failure. Every allowed caller can drive every session: if callers ever distrust each other, record the creating
   uid on the session and check it on every `/v1/sessions/{id}` route.
10. Pool pacing follow-ups (#2). A refill at `cpu.weight` 1 can starve while live sessions keep every vCPU busy, and
    run past the guest's 20 s X wait or the 60 s ready wait; the filler then retries every 2 s, and claims boot cold
    meanwhile. At a reset the old sandbox's teardown still runs at normal weight beside the new page. The bench waits
    for a warm pool before every claim, so it can't show how the pool keeps up with claims closer together than the
    delay; only `TestSteadyClaimsDoNotStarveRefill` covers that.
11. Tracing follow-ups (#14). When navigate fails after a reset's swap, `Reset` returns before it schedules the old
    sandbox's destroy, so the old sandbox and its slot leak (seen in #14's review, not changed there). A trace read
    while a reset runs has no generation for it yet: it is recorded when the call returns. `first_page_request` needs
    the stand-in and a credential for it in the session's spec; other sessions' traces have none.

## Found and fixed during v0

- Bind-mounted sysfs showed the VM's network devices inside the sandbox (now a fresh sysfs).
- Stale sandbox cgroups leaked on every teardown (now removed after they empty).
- `crun exec` probes ran without no_new_privs (exec now passes `--no-new-privs`; the check reads PID 1).
- Keyboard navigation dropped keys under gVisor (slower, correct timing restored).

## Found and fixed by fuzzing (#3)

- A wildcard rule matched strings that are not host names (`.example.com`, `a_b.example.com`), so the proxy looked
  them up. They now get 403 `not_allowlisted` with no lookup.
- ParseRule accepted rules ending in an all-digit label, and `*.4` matched the address 1.2.3.4. Such rules are now
  refused.
- An upstream status under 100 made the proxy's handler panic and drop the sandbox's connection. It now gets 502
  `bad_response`, and the log keeps the injected header, since the request went out.

## Found and fixed during the egress caps (#8)

- The plain-HTTP transport asked upstreams for gzip on the sandbox's behalf and unzipped the answer. A client that
  sent no `Accept-Encoding` (curl, scripts) got up to about 1000 times what the byte meter counted, unzipped on
  deskboxd's CPU. Encodings now pass through unchanged.
- A plain-HTTP body cut short (by the cap or a failing upstream) ended cleanly, so a chunked body looked complete. It
  now drops the connection.
- Plain-HTTP refusals at dial time (`non_public`, `no_such_name`, `byte_limit`) answered 502; they now answer 403, as
  CONNECT does.

## Found and fixed during the egress log export (#9)

- A decision still in flight at a reset (an upstream that answers after the swap, a dial that finishes after it) was
  dropped from the log and not counted. It is now logged under the old sandbox's generation.
- Each logged event kept a substring of its request line, so a sandbox could make deskboxd hold up to about 2 MiB per
  event (71 CONNECTs to 1 MB host names held 136 MiB). Events now keep at most 253 bytes of the host and 32 of the
  method, as copies.
- One 1000-event cap for both kinds let a burst of off-list names, free for a sandbox, push every allowed decision out
  of the log. Allowed and refused decisions now have a cap each.
- The client cut any answer over 64 MiB short without an error. It now reads one byte past the cap and fails.

## Found and fixed during the API socket (#12)

- runc and crun made `/run/deskbox` 0700 on their first run, so no non-root member of `--allow-gid` could reach the
  socket. deskboxd now makes its state dir 0711 before the runtime runs, and refuses a socket path the group can't
  pass.
- A symlinked socket dir in a world-writable parent passed the check, and root's chmod of the socket would have
  followed a swapped-in symlink. Every dir from the socket's up to / is now checked with `Lstat`, and bind makes the
  socket 0660 under a umask, so there is no chmod.
- net/http answered `OPTIONS *` itself: 200 to anyone, with no peer check and no log line. It now gets the same 403.
- `--allow-uid 1000` without `--allow-gid` started a socket uid 1000 could not open. deskboxd now refuses it.

## Found and fixed during the density sweep (#13)

- The density probe summed smaps_rollup over a sandbox's processes. gVisor's systrap stubs are separate processes on
  one address space, so each gVisor address space was counted once per stub, and a gVisor sandbox's Pss came out 3.4
  times too high (49 processes on 15 address spaces). The probe now counts each address space once, found with
  kcmp(2) (`results/runsc/address-spaces.txt`).

## Found and fixed during the escape probes (#15)

- The VM's kernel ran at Yama ptrace scope 0, so a process in a runc or crun sandbox could ptrace the sandbox's PID 1,
  the guest: seccomp allows ptrace, and PID 1 runs as the same uid and is dumpable. The VM now runs with scope 1
  (`vm/provision.sh`). With scope 0 set back by hand, the probe seized PID 1 on runc and crun; gVisor refused it
  either way (`results/ptrace-scope.txt`).
- The seccomp profile allowed keyctl, which can create and join kernel keyrings. keyctl now gets ENOSYS
  (`results/<runtime>/probes.json`).
- The ptrace probe undid a success with `PTRACE_DETACH`, which failed with ESRCH on the PID 1 it had seized (with
  scope 0): a seized tracee keeps running, and detach needs a stopped one. The probe now leaves the detach to the
  kernel, which makes it when the probe exits.

## Found and fixed during the pool pacing (#2)

- Every sandbox's spec asked for 1024 `cpu.shares`, which runc 1.1, crun 1.21 and runsc convert to `cpu.weight` 39,
  not the kernel's default of 100. A sandbox booted for a waiting session now sets no shares, and read 100 in the VM
  under all three runtimes (`results/pool-weights.txt`).
- `hack/e2e.sh` ran `host-uids.sh` right after verify, when only the pool's sandbox was left to read, and relied on
  the refill being up already. Under runsc's 2 s delay it was not ("processes in sandbox cgroups: 0"), and the first
  N=20 pass failed. `hack/e2e.sh` now waits for a warm sandbox first (`git show 1460e23:results/e2e.txt`, its
  header).

## Found and fixed during DevTools navigation (#1)

- The guest attaches to the browser before it sends its hello, but the trace counted back from the hello as if it had
  left when the window mapped, so the guest's spans sat the attach's length too late: 13-40 ms under runc and crun and
  about 127 ms under gVisor in the VM's first look, 12-29 and 183-205 ms p50 in the N=20 run. The hello now says when
  it was sent, and the attach is a span of its own (`results/trace-check.txt`).

## Found and fixed during HTTPS credentials (#7)

- An upstream that answers TRACE (Apache does by default) sent the request back with the credential in it. TRACE and
  TRACK to a credential host now get 405, in any case, before the credential goes in (`TestTraceRefused`).
- Intercepting every CONNECT to a credential host broke ws://, which browsers send as CONNECT to port 80 with plain
  HTTP inside. The proxy now intercepts only a tunnel whose first byte is a TLS handshake record, and passes any other
  as an opaque tunnel without the credential (`TestCredentialHostPlainTunnel`).
- Merging with the egress caps (#8) needed two rules the branch didn't have, each pinned by a test that fails
  without it (`TestHTTPSCaps`). An intercepted CONNECT takes its slot before the interception: in the branch's order,
  interception first, it took none. And a request in a tunnel still open after the budget is spent is refused before
  the credential goes in: without that it got the credential, and only the meter on the upstream connection stopped
  it. The proxy's own TLS also no longer asks for gzip on the sandbox's behalf (`TestHTTPSEncodingPassesThrough`).

## Found and fixed during the Firecracker boot (#4)

- Firecracker does not pass a guest's half-close (shutdown SHUT_WR on vsock) on to the host's Unix socket: in a test
  microVM the host saw no end of stream 3 s after it (`results/firecracker/vsock-halfclose.txt`). The guest's egress
  forwarder half-closed when the browser was done sending, so over vsock the proxy would have waited on such a
  connection for as long as it stayed open. Over vsock it now closes the connection whole (`TestPipeWithoutHalfClose`).
- Firecracker's CI kernel has no Yama, so ptrace_scope 1 (`DECISIONS.md` 21) could not keep a renderer from ptrace of
  the browser process in a microVM, as it does in a container. deskbox now builds the guest kernel itself, from
  kernel.org's source with Firecracker's config and Yama (`image/build-kernel.sh`), and the guest sets scope 1 and
  fails closed on a kernel without Yama. verify checks scope 1 on every runtime (`results/firecracker/kernel.txt`).
- Found in review, before the merge, each pinned by a test:
  - The guest's egress forwarder closed a vsock connection whole whenever its copy from the browser ended, a failed
    write to the host included. Firecracker turns the proxy's half-close into a shutdown of both ways, so the rest of
    an answer still in the connection was cut off. It now closes only when the browser's side ended. After a failed
    write it keeps reading the browser's side, since a close over unread bytes is a TCP reset, which drops what is
    still on its way to the browser: the first version of the fix lost the last 16 KiB that way in 2 runs of 5.
    `TestPipeHostShutsDownFirst` failed 5 times in 5 against the old close and passed 10 in 10 with the fix
    (`results/firecracker/review-tests.txt`).
  - A command that left a child holding its output (`sh -c 'sleep 600 &'`) kept the guest's exec running until the
    child ended, with the reaper and every later exec waiting behind it. A run now ends 1 s after the command does
    (`TestRunExec`).
  - Under a restrictive umask, such as a unit's `UMask=0077`, the dirs and files the VMM reads as the sandbox's uid
    came out root-only, and every boot failed with "firecracker exited before its vsock was up". deskboxd now sets
    their modes itself (`TestNew`, `TestSocketNames`; `results/firecracker/umask.txt`).
  - `--pids` reached only the VMM's cgroup, where it counts Firecracker's threads, so nothing limited the session
    user's tasks in a microVM. The guest now sets it as RLIMIT_NPROC, and verify checks it.
  - deskboxd's memory check passed `--max 0`, which the session manager takes as 8, and `--memory` under 128 MiB,
    which every boot refuses. Both are refused at start now (`TestVMBudget`).
  - The VMM took /dev/kvm's group as it found it, root's included. deskboxd now refuses a /dev/kvm whose group is
    root or can't open it (`TestKVMGroup`).
  - The vsock tests listened on any CID and dialed CID 1, which without vsock_loopback goes to the guest-to-host
    transport: on a Hyper-V runner with hv_sock, to the machine outside. They now bind CID 1 and skip when there is no
    loopback transport, before any dial.

## Found and fixed during Firecracker snapshots (#5)

- Found in review, before the merge, each pinned by a test:
  - Every deskboxd kept its snapshot in one dir and removed it as it exited, while `vm/deskboxd.sh stop` waited
    only 5 s and a deskboxd's shutdown waited out its boots in flight, a template's among them. A deskboxd still
    shutting down when the next one started would have removed the new one's snapshot, and every restore after that
    would have failed; the two did overlap in #5's first runs. Each deskboxd now keeps its snapshots in a dir of its
    own (`run-<pid>`), its shutdown cancels the boots no caller waits on, and `vm/deskboxd.sh stop` waits until it
    has exited, with SIGKILL after 30 s (`TestNewSnapshotDir`, `TestSnapshot`, `TestSnapshotClose`).
  - The boot that found the snapshot 30 minutes old dropped it and retook it inline, under its own deadline: a
    restore that was loading from the old one lost its files, and a create waited for a whole template boot (108 s
    once at a high load) under the API's 90 s. The manager now retakes in the background each time the snapshot is
    15 minutes old, boots wait only when none is under 30 minutes old, and the old one's files go once no restore is
    loading them (`TestSnapshotRetake`, `TestSnapshotRetakeNoWait`).
  - The template was judged idle at the pool's CPU weight of 1, where the CPU live sessions keep from it reads as
    idleness. It now waits at a live session's 100 (`TestSnapshotTemplate`).
  - The first runs' log, `chain.log`, was kept out of git by `.gitignore`'s `*.log`; it is `chain.txt` now.
  - The VMM's command line, a whole restore and the restore port's host-only check had no tests (`TestVMM`,
    `TestRestore`, `TestServeRestoreHostOnly`).
- Found in the VM, on the reviewed code:
  - A clone's first DevTools exchange took longer than navigate's 2 s, so the guest typed the URL, and in a clone that
    slow the typed URL did not take: the browser stayed on `data:,` and the page never came (the demo's create, and
    a bench page not in after 10 minutes). The guest now attaches to its browser again after a restore, within 30 s,
    before its new hello. After it, 6 of 7 creates navigated over DevTools and got their page, against none before
    (`results/firecracker/snapshot/typed-url-lost.txt`, `TestServeAfterRestore`).
  - Now that deskboxd exits at once, Lima's port forwarder dropped the API's forward once, when the port closed and
    opened again within milliseconds: it handled the old listener's removal after the new one's addition, and the
    Mac lost the API. `vm/deskboxd.sh start` waits 1 s after a stop.

## Found and fixed during clone hygiene (#6)

- Found in review, before the merge, each pinned by a test:
  - verify failed on a healthy `--snapshot` deskboxd that had retaken its snapshot while its pool's clone waited: the
    first session claimed a clone of the snapshot before, the next session's came from the new one, and the check
    compared clones of two templates, so it reported a randomness failure. verify now takes one more clone when no
    two of its clones come from one snapshot, and compares those (`TestEnoughClones`, `TestCloneChecks`). In the VM,
    a verify after a retake passed 29/29 with three clones (`results/firecracker/snapshot/hygiene/retake/verify.json`).
  - Every restore needs the kernel's vmgenid driver, which only Firecracker's config had: an update that dropped it, or
    made it a module, would have built a kernel whose every restore fails. deskbox's options pin `CONFIG_VMGENID=y`,
    so the build fails instead. The rebuilt kernel is the same image, sha256 5b864c49
    (`results/firecracker/snapshot/hygiene/e2e.txt`).
  - The guest reads the kernel's log as the session user. A kernel that keeps its log from users (`dmesg_restrict`)
    now fails the template's boot with an error that says so (`TestReseeded`).
  - The verify check said "their own randomness", but showed only what the kernel gives. It now says "randomness
    from the kernel", and what the template's processes made before the snapshot moved to #34.

## Blocked

Nothing.

## Runs for the x86 PC later (#16)

- Firecracker and gVisor's KVM platform on bare-metal KVM, to compare with the nested-virt numbers here.
- The same `hack/e2e.sh` on amd64 (seccomp profile and builds already cover amd64).
