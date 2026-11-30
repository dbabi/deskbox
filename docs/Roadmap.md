# Roadmap

<img src="../mascot/poses/resetting.png" alt="Dex resetting" width="64" align="right">

What is built, and what comes next, in order. Each task is a GitHub issue under its phase's milestone; the issue says
what is true when it is done and which test proves it. Measured results go in [results/](../results/README.md).

## Built (v0)

- Sessions as OCI containers (runc, crun, gVisor) from one read-only rootfs, all writable state on tmpfs.
- A computer-use action API in Anthropic's tool vocabulary, over X11 and XTEST.
- No network in the sandbox: one Unix socket to an egress proxy with a per-session allowlist, pinned dialing and
  non-public refusal.
- Per-session fake credentials added by the proxy on plain HTTP, rotated on reset.
- A warm pool. Reset to the first page request: p50 241 ms (runc), 236 ms (crun), 477 ms (gVisor).
- Isolation checks, timings and density in `results/`.

## 1. Faster, steadier reset

Most of a warm reset was the keyboard: ctrl+L, a 100 ms pause, typed URL; navigating over the browser's DevTools pipe
(#1) took it out. And gVisor's warm p95 reached 4-7 s in v0's run, with the pool refilling while a session loaded;
paced refills (#2) brought it under 0.5 s (0.78 s in #14's run, at a higher load, and 0.43 s in #1's).

| Task | Done when |
|---|---|
| Navigate without the keyboard: **built** (#1) | The guest drives the browser over a channel inside the sandbox (no network); warm reset to page p50 under 100 ms on runc, measured. Built: deskbox-guest starts chromium with `--remote-debugging-pipe`, two anonymous pipes on its fds 3 and 4 and no TCP port, and opens http and https URLs with `Page.navigate` on the browser's one tab; anything else, several tabs and any DevTools failure are typed as before. The browser starts on `data:,` so the page keeps the keyboard, and create and reset report the path as `timing.devtools` (`DECISIONS.md` 25). In the VM with N=20, every create and reset went over DevTools, and a warm reset reaches the page request in 23 ms p50 on runc (17 ms on deskboxd's clock, before the call returns), 22 ms on crun and 198 ms on gVisor, against 236, 243 and 461 ms typed in #14's run. Only the guest and chromium's browser process hold the pipe, and demo passes 15/15 and verify 19/19 on runc, crun and gVisor (`results/`). |
| Pace pool refills: **built** (#2) | Refills wait behind active page loads; gVisor warm p95 under 1 s, measured. Built: a refill boots `--refill-delay` after the latest claim began (2 s under runsc, 0 under runc and crun) at `cpu.weight` 1, and the claim raises the sandbox to 100; a sandbox booted for a waiting session keeps the default of 100 instead of the 39 that 1024 shares gave (`DECISIONS.md` 23). In the VM with N=20, gVisor's warm reset to page is 350 ms p50 and 468 ms p95 (v0: 477 and 7318), and no create, reset or screenshot took over 0.53 s; runc's and crun's warm reset p50s are 234 and 235 ms (v0: 241 and 236). The live cgroups showed weight 1 for the warm sandbox and 100 once claimed on all three runtimes, and demo passes 12/12 and verify 19/19 on runc, crun and gVisor (`results/`). |
| Fuzz the trust boundary: **built** (#3) | Go fuzz targets for the host-guest framing, the proxy's request parsing and allow rules; run in CI for a fixed time. Built: four targets, 30 s each on every pull request and weekly. They found two bugs, both fixed with regression tests (`DECISIONS.md` 15); after the fixes demo passes 10/10 and verify 18/18 on runc, crun and gVisor (`results/`). |

## 2. Firecracker backend

Nested KVM works in the VM (`KVM_CREATE_VM` and `KVM_CREATE_VCPU` succeed).

| Task | Done when |
|---|---|
| Boot a microVM session | Same guest over vsock (Firecracker maps guest ports to the host Unix sockets deskboxd already serves); demo and verify pass. |
| Snapshot and restore | Boot once, snapshot after the browser is up, restore per session; restore time and per-clone memory measured. |
| Clone hygiene | Each restored clone gets fresh randomness, clock and identity; a test shows two clones from one snapshot differ where they must. |

## 3. Egress and credentials

| Task | Done when |
|---|---|
| HTTPS credential injection: **built** (#7) | A per-session CA in the sandbox's NSS store; TLS is intercepted only for credential hosts; the key never enters the sandbox. Built: deskboxd makes a CA per sandbox at boot (ECDSA P-256, path length 0), whose key stays in that sandbox's proxy and goes with it, so a reset rotates it with the credential. For CONNECT to a credential host whose first byte is a TLS handshake, the proxy answers with a leaf for the host, adds the credential to each request inside and opens TLS of its own to the host; every other tunnel stays opaque, ws:// to a credential host included. The guest adds the CA's certificate to chromium's NSS store with certutil while Xvfb starts. TRACE and TRACK to a credential host get 405, and intercepted tunnels meet the egress caps as any tunnel (`DECISIONS.md` 26). In the VM with N=20, demo passes 17/17 and verify 25/25 on runc, crun and gVisor: `06-https.png` shows the stand-in over HTTPS with the session credential and no interstitial, and verify checks that the store trusts the CA, the guest got its certificate and no key, HTTPS chains to it with a live credential, no private key is in the sandbox, other hosts stay opaque and a reset brings a new CA. certutil takes 7.6, 5.5 and 71 ms p50 and was done before X in all 30 measured cold boots, so cold boots did not slow down (`results/`). |
| Egress abuse tests: **built** (#8) | DNS rebinding, redirects to off-list hosts, and capped byte and connection rates per session, each with a test. Built: tests for rebinding and redirects (neither needed new code), a byte budget per session that lasts across resets (1 GiB, plus 512 bytes and the name per connection) and 64 requests in flight per sandbox. They are totals and a concurrency limit, not per-second rates (`DECISIONS.md` 16). In the VM, a 4096-byte budget let two GETs of the stand-in page through, cut the third and refused the rest. With the default caps, demo passes 10/10 and verify 18/18 on runc, crun and gVisor, and an A/B with the caps off and on shows no measurable cost (`results/`). |
| Egress audit export: **built** (#9) | Every decision as JSON Lines per session, with the sandbox generation. Built: `GET /v1/sessions/{id}/egress?format=jsonl`, one decision per line, each with its generation, including decisions still in flight at a reset. A session keeps 1000 allowed and 1000 refused decisions, so free refusals can't push allowed ones out, and two headers count what the caps dropped. An event keeps at most 253 bytes of host and 32 of method, so a full log stays about 1 MiB (measured: 0.99 MiB for 2000 events with 1 MiB hosts and methods) (`DECISIONS.md` 17). Tests in `internal/api`, `internal/session` and `internal/client` check the format, the caps and the client's fail-closed reads; CI runs them. |

## 4. Agents and evidence

| Task | Done when |
|---|---|
| Claude computer-use loop: **built** (#10), the owner's run is next | `deskbox agent` runs Anthropic's computer-use tool loop against a session; the owner runs it with a real key. Built: `deskbox agent --task` drives a new session on the stand-in app, or `--session <id>`, with Claude Opus 5.5 and the `computer_toolset_20260801` toolset. The key stays on the Mac and goes only to Anthropic's API; `agent.json` keeps each step, its screenshots and what the stand-in page received (`DECISIONS.md` 19). Tests in `cmd/deskbox` run the whole loop against a fake Messages API and the real API handler on a fake runtime; CI runs them. Not yet run with a real key: that run goes in `results/agent/`. |
| Session recording: **built** (#11) | Video of a session from the guest's frames, plus the action trace, kept with the results. Built: `deskbox demo --record` takes the guest's own screenshots through the API at 4 fps (at most 10) and writes `recording.gif`, each frame halved onto a fixed palette and cut to what changed, and `trace.jsonl`, every action and reset with its start on the GIF's clock and its duration. Both files are bounded, since the guest is untrusted. The rate holds only between actions: a screenshot waits behind an action in flight, and the demo fails on a gap over 1 s (`DECISIONS.md` 22). In the VM the recording held 3.95-4.07 fps with no gap over 463 ms, and demo passes 12/12 and verify 19/19 on runc, crun and gVisor (`results/`). Capture independent of actions is open. |
| API authentication: **built** (#12) | Real auth for non-loopback use: peer credentials on a Unix socket, or mTLS; loopback stays the default. Built: `deskboxd --socket` serves the API on a 0660 Unix socket to the uids and the group given with `--allow-uid` and `--allow-gid`, as the kernel names them (SO_PEERCRED, SO_PEERGROUPS); anyone else gets 403 and a log line. Loopback TCP without auth stays the default (`DECISIONS.md` 18). In the VM, root and a uid in the group only as a supplementary one were served, a uid outside it failed at connect(2), and with the socket's mode widened by hand it got 403, `OPTIONS *` included; demo passes 10/10 and verify 18/18 on runc (`results/`). |

## 5. Density, tracing, hardening

| Task | Done when |
|---|---|
| Density sweep: **built** (#13) | Sessions per VM until memory runs out, per runtime, with page-sharing measured; per-session CPU caps. Built: `hack/density.sh` adds cold sessions until one more would take the VM under 20% available memory: 22 runc or crun sessions fit in the VM's 6 GiB, and 16 gVisor ones, at 198, 202 and 272 MiB each. Page sharing is measured with Pss, once per address space: under every runtime the first sandbox's file-backed Pss falls as 1/n (runc 231 MiB alone, 11 MiB with 22 sessions; gVisor 286 and 19 MiB with 16), so chromium's files are one copy in the page cache, and a gVisor session costs 74 MiB more than a runc one. `deskboxd --cpus` caps each sandbox with a CFS quota; at 1.5 CPUs every sandbox read `150000 100000` and was throttled while chromium started, which then reached its page 127-149 ms later on runc and crun and 360 ms later on gVisor (`DECISIONS.md` 20). With no cap, demo passes 10/10 and verify 18/18 on runc, crun and gVisor (`results/`). |
| Session tracing: **built** (#14) | A timeline per session (boot, X ready, browser, navigate, first page) exported as JSON, drawn in results. Built: `GET /v1/sessions/{id}/trace` keeps a timeline per create and reset on deskboxd's clock: the claim, the boot as prepare, runtime start and guest hello, X ready and the browser window as the guest reported them, navigate, and the stand-in's first page request. `deskbox bench --trace` saves every run, and `hack/trace-svg.py` draws the median one as an SVG timeline (`DECISIONS.md` 24). In the VM with N=20, all 240 traced creates and resets on runc, crun and gVisor had every span, the guest's times among them, and the API's timings equal to the spans. A warm reset reaches the page request in 205, 217 and 456 ms p50 on deskboxd's clock, 181, 181 and 314 ms of it keystrokes; an A/B on gVisor shows no measurable cost from tracing. demo passes 12/12 and verify 19/19 on runc, crun and gVisor (`results/`). |
| Escape probe suite: **built** (#15) | ptrace, mount, keyctl, raw sockets, io_uring, /proc/sys writes and more, run per runtime, results stored. Built: `deskbox verify --probes` runs 23 probes in a live sandbox, each with the errnos that count as its refusal; an escape, an unexpected errno or a probe that could not run fails the run. In the VM all 23 were refused on runc, crun and gVisor. The VM's kernel starts at Yama ptrace scope 0, under which a runc or crun sandbox could seize its own PID 1 (measured), so the VM now runs with scope 1; and keyctl is out of the seccomp profile (`DECISIONS.md` 21). With both, demo passes 10/10 and verify 19/19 on runc, crun and gVisor (`results/`). |
| Bare-metal runs | Firecracker and gVisor's KVM platform on an x86 PC with KVM, compared with the nested-virt numbers. |
