# Status

Updated 2026-11-30.

## v0: done

| Done-when item | Evidence |
|---|---|
| A session starts; a scripted driver opens a page, takes screenshots and types | `results/<runtime>/demo/demo.json`, `01-page.png` ... `05-after-reset.png` |
| Egress outside the allowlist fails | `results/<runtime>/verify.json` (proxy 403s, CONNECT refused, no route, no DNS), `demo/04-blocked.png` |
| Reset returns the session to a clean state | `verify.json` (marker files gone, credential rotated), `demo.json` (cookie jar empty after reset) |
| `results/` has the start and reset times | `results/<runtime>/bench-pool1.json`, `bench-pool0.json`, summary in `results/README.md` |

Runtimes: runc, crun and gVisor (runsc, systrap platform) all pass the same demo (12/12, the session recording among
them) and isolation checks (19/19, the escape probes among them: all 23 refused as expected), with no sandbox process
running as host root and no cgroup left behind. The latest run is after the session recording (#11), with every
earlier change merged; the egress caps were on at their defaults and never refused anything, and no CPU cap was set.
Numbers in `results/README.md`: warm-pool reset to first page request p50 252 ms (runc), 243 ms (crun), 620 ms
(gVisor); without a pool 487, 446 and 2115 ms. v0's run gave 241, 236 and 477 ms warm. gVisor's figures move the most
with the Mac's load: with the same deskboxd and guest, #15's run gave 311 ms warm, and a run of #15's commit at a
higher load 722 ms (`results/e2e-contended.txt`).
An A/B on gVisor with the egress caps off and on shows no measurable cost from them (`results/README.md` reads it).
Density: 22 runc or crun sessions and 16 gVisor ones fit in the VM above a 20% memory floor, at 198, 202 and 272 MiB
of VM memory each.

## What works

- `deskboxd` in the Lima VM: loopback API, warm pool, per-sandbox egress proxy, stand-in upstream.
- Computer-use actions (Anthropic tool vocabulary) over X11/XTEST, screenshots via GetImage.
- Egress allowlist with pinned dialing and non-public refusal; per-session fake credentials injected on plain HTTP.
  Allow rules match host names only, so a malformed name costs no lookup.
- Egress caps: requests and tunnels in flight per sandbox (`--egress-conns`, default 64, `429 conn_limit`), and a byte
  budget per session that lasts across resets (`--egress-bytes`, default 1 GiB, `403 byte_limit`). Each upstream
  connection also costs 512 bytes plus its name, so empty tunnels and refused lookups end at the cap too. A
  connection that crosses the cap is cut there. In the VM, a 4096-byte budget let two GETs of the stand-in page
  through, cut the third and refused the rest (`results/runc/egress-caps.txt`).
- Tests pin DNS rebinding (one lookup per connection; only the checked answers are dialed) and redirects to off-list
  hosts (passed back unfollowed; the follow-up meets the allowlist before any lookup).
- Egress log export: `GET /v1/sessions/{id}/egress?format=jsonl` gives one decision per line, oldest first, each with
  the generation of the sandbox it came from. A session keeps its last 1000 allowed and 1000 refused decisions, and the
  `Deskbox-Egress-Dropped-Allowed` and `-Refused` headers count what the caps dropped. A decision still in flight at a
  reset is logged under the old generation. `client.EgressJSONL` fails closed on a log that may not be whole.
- API on a Unix socket, authorized by the kernel's peer credentials (`--socket`, `--allow-uid`, `--allow-gid`).
  Loopback TCP without auth stays the default; `--listen=` turns it off. In the VM, root and a uid in the socket's
  group only as a supplementary one were served; a uid outside the group failed at connect(2), and with the socket
  chmod 0666 by hand it got 403 and one log line per request, `OPTIONS *` included (`results/api-socket.txt`).
- Reset swaps in a warm sandbox and revokes the old credential.
- Per-sandbox CPU cap: `deskboxd --cpus C` gives every sandbox a CFS quota of C CPUs (C × 100 ms per 100 ms, in its
  cgroup's `cpu.max`); 0, the default, writes no quota and leaves the spec as it was. In the VM at 1.5 CPUs, every
  runc, crun and gVisor sandbox read `150000 100000` and was throttled while chromium started, and not after. A capped
  cold session reached its page 127-149 ms later on runc and crun and 360 ms later on gVisor
  (`results/<runtime>/density-sweep-cpus1.5.json`).
- Density sweep: `hack/density.sh <runtime> [K] [CPUS]` (`deskbox density`) adds cold sessions until one more would
  take the VM's available memory under 20%, and records each session's load time, the VM's memory, and per sandbox its
  cgroup memory and CPU and its Pss, counted once per address space. 22 runc or crun sessions fit, and 16 gVisor ones.
  Chromium's file pages are shared between sandboxes under every runtime: the first sandbox's Pss_File falls as 1/n
  (runc 231 MiB alone, 11 MiB with 22 sessions; gVisor 286 and 19 MiB with 16). A gVisor session costs 74 MiB more
  than a runc one (`results/README.md`).
- Escape probes: `deskbox verify --probes` runs `deskbox-guest probe` in a live sandbox. Its 23 probes try ptrace of
  PID 1, mount and umount2, kernel keyrings, packet and raw sockets, io_uring, bpf, perf events, userfaultfd, new
  namespaces and setns, kexec_load, init_module, open_by_handle_at, a device node, writes to /proc/sys and /sys,
  /proc/kcore, chroot and setuid(0). Each names the errnos that count as its refusal; an escape, another errno or a
  probe that could not run fails `verify`. In the VM all 23 were refused on runc, crun and gVisor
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
  screenshot waits behind any action in flight, and the demo fails on a gap over 4 intervals. In the VM the recording
  held 3.95-4.07 fps with no gap over 463 ms on runc, crun and gVisor (`results/<runtime>/demo/`, `DECISIONS.md` 22).
- Unit tests for every package (`go test -race ./...`), `go vet`, gofmt, shellcheck on all scripts.
- Go fuzz targets for the guest framing, the allow rules and the proxy, with seed corpora under `testdata/fuzz`. CI
  runs each for 30 s on every pull request and weekly (`.github/workflows/fuzz.yml`).

## Next

0. Navigate without the keyboard: most of the warm reset time is keystroke navigation (DECISIONS.md 11).
   Also pace pool refills behind active sessions (gVisor's warm p95 reached 4-7 s in v0's run, 0.6 s in the latest
   N=10 run; it looks like refill contention).
1. Firecracker backend. Nested KVM works in the VM (`KVM_CREATE_VM` and `KVM_CREATE_VCPU` succeed). Plan: the same
   guest over vsock (Firecracker maps guest vsock ports to host Unix sockets, which is what deskboxd already listens
   on), boot once, snapshot after the browser is up, restore per session. Expected win: reset as a memory-snapshot
   restore, and clones sharing the snapshot's pages copy-on-write.
2. HTTPS credential injection: per-session CA in the sandbox's NSS store, TLS interception only for credential hosts.
3. Run `deskbox agent` with a real key (owner's step, #10). The loop is built (`DECISIONS.md` 19); the run's
   `agent.json` and screenshots go in `results/agent/`, with the steps in #21.
4. Video capture: done (#11), as `deskbox demo --record` (`DECISIONS.md` 22). Follow-ups: capture in the guest at a
   fixed rate, independent of the action slot, is open (the owner's call); mp4 once sessions get long (`deskbox
   agent` doesn't record yet). Found while building it: deskboxd passes the guest's error text through unbounded (up
   to 32 MiB per 400 answer; cap it in `sandbox.do`), and `demo`'s `dark` decodes the guest's PNG with no size check.
   Under gVisor, the demo's fixed 300 ms wait after F5 took `03-reloaded.png` before the reload painted.
5. Density follow-ups. Under a 1.5 CPU cap a gVisor guest sees 2 CPUs (runsc's `--cpu-num-from-quota`, on by
   default) but a runc guest still sees all 4 (`results/cpu-cap-nproc.txt`), so chromium sizes its thread pools for
   CPUs it can't use at once; measure whether showing a capped runc or crun guest fewer CPUs speeds its start. One
   gVisor sweep had sessions 2 to 6 load in 10-38 s while their sandboxes used 47-122 s of CPU each
   (`results/runsc/density-sweep-contended.json`); the next sweep did not, and why is not known. The sweep judges the
   next session by the last one, so it can end just under the floor (crun: 19.9%).
6. Keep the fuzz corpus between the weekly runs, so the search goes deeper over time; today each run starts from the
   checked-in seeds.
7. Egress rates and idle connections. The caps are a total and a concurrency limit, not per-second rates: a sandbox
   can still spend its budget as a burst of handshakes to an allowed host (a token bucket is the upgrade). Idle
   keep-alive connections to `egress.sock` don't count against the in-flight cap; they are bounded only by the
   sandbox's pids and open-file limits.
8. Refuse hosts over 253 bytes at the proxy and lower its `MaxHeaderBytes` from net/http's 1 MiB default. The egress
   log already cuts such hosts, but each request still holds up to 1 MiB of deskboxd's memory while in flight.
9. The API socket's follow-ups. The driver and `internal/client` speak TCP only; a `unix:` base URL would let them use
   the socket. `vm/deskboxd.sh` waits on the TCP `/healthz`, so a socket-only start (`--listen=`) through it reports
   a failure. Every allowed caller can drive every session: if callers ever distrust each other, record the creating
   uid on the session and check it on every `/v1/sessions/{id}` route.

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

## Blocked

Nothing.

## Runs for the x86 PC later

- Firecracker and gVisor's KVM platform on bare-metal KVM, to compare with the nested-virt numbers here.
- The same `hack/e2e.sh` on amd64 (seccomp profile and builds already cover amd64).
