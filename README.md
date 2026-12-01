<p align="center"><img src="mascot/banner.png" alt="deskbox banner: Dex, a pixel-art CRT monitor with an unplugged plug, next to the wordmark" width="640"></p>

<p align="center">
  <a href="https://github.com/dbabi/deskbox/actions/workflows/ci.yml"><img src="https://github.com/dbabi/deskbox/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/dbabi/deskbox" alt="License: Apache-2.0"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/dbabi/deskbox" alt="Go version"></a>
  <a href="#status"><img src="https://img.shields.io/badge/status-early%20alpha-orange" alt="Status: early alpha"></a>
  <a href="results/README.md"><img src="https://img.shields.io/badge/runtimes-runc%20%7C%20crun%20%7C%20gVisor%20%7C%20Firecracker-2fbfa8" alt="Runtimes: runc, crun, gVisor, Firecracker"></a>
</p>

# deskbox

> [!WARNING]
> **Early alpha. Not for production use.** Tested only in a Lima VM on one Mac, with fake credentials and a local
> stand-in web app. No model has driven it yet, and there is no release. The TCP API has no authentication. Do not
> point it at anything that matters.

A disposable Linux desktop with a browser, for computer-use agents, on your own machine. Early alpha: sandboxes on four
runtimes, the egress proxy and credentials added outside the sandbox are built. An installer, signed releases and your
own secrets are designed, not built.

[Quickstart](#quickstart) · [Results](results/README.md) · [Architecture](docs/design/ARCHITECTURE.md) · [Security](SECURITY.md) · [Roadmap](#roadmap) · [Decisions](DECISIONS.md)

## What is deskbox

deskbox gives each computer-use agent a fresh desktop with no network of its own, on your own machine. The desktop is
one chromium window on Xvfb, a virtual X display, with no window manager and no other apps. An agent drives it through
an HTTP API that takes the input of Anthropic's computer-use tool (`screenshot`, `left_click`, `type`, `key`,
`scroll`, ...), with the action named in an `action` field. `zoom` is not offered, and a drag takes no modifier keys.

It does five things, all built and tested in one Lima VM:

- **No network in the sandbox (built).** A sandbox has loopback only. Its one way out is a Unix socket to a proxy
  outside it, which lets through only the session's allowlisted hosts. `deskbox verify` checks this on every runtime
  ([Checks](results/README.md#checks)).
- **No secrets in the sandbox's files (built, with test tokens).** The proxy adds the session's credential to its
  requests, outside the sandbox, on HTTP and HTTPS. verify searches the sandbox's writable state and environment for
  the credential and for a private key, and finds neither ([verify.json](results/runc/verify.json)). A page's requests
  to a credential host still carry the credential ([Security model](#security-model)). Today the credentials are
  tokens deskboxd mints. Your own secrets are designed, not built.
- **A clean start every time (built).** Every sandbox starts from one read-only image and keeps its writable state in
  memory. A reset swaps in a fresh sandbox. Files and cookies from before are gone, and the new sandbox has a new CA
  and a live credential ([Checks](results/README.md#checks)).
- **Warm resets (built).** deskboxd keeps a booted sandbox ready, so a reset is a swap. At the median it reaches the
  first page request in tens of milliseconds on runc and crun, and in under half a second on gVisor and Firecracker
  ([Timings](results/README.md#timings); the figures are in [Features](#built)).
- **Your choice of boundary (built).** runc, crun, gVisor or a Firecracker microVM, behind the same API. The demo,
  verify and the escape probes pass on all four ([Checks](results/README.md#checks)).

"Reset to first page request" is what `deskbox bench` measures: from the reset call until the caller sees the
stand-in web app's record of the new browser's request for the session's page. bench polls the stand-in once the call
returns, then every 50 ms. The stand-in itself has the request sooner: 31.5, 34.0, 113.6 and 198.2 ms at the median on
runc, crun, gVisor and Firecracker ([trace-check.txt](results/trace-check.txt)). Each measured deskbox number in this
README links to the run that made it, under [results/](results/README.md). Other projects' figures are their own
claims ([Related projects](#related-projects-and-how-deskbox-differs)).

## Status

v0 is built, and so are milestones 1 to 5 of the [roadmap](#roadmap). All of it has run only in one Lima VM (4 vCPUs,
6 GiB) on one Mac, an Apple M5 Pro, with fake credentials and a local stand-in web app
([results/README.md](results/README.md)). The Mac ran other VMs at the same time, so timings move with its load. The
e2e logs, the last density logs, the snapshot timings and the A/B runs record that load; older one-off files, such as
`rootfs.txt` and `firecracker/kernel.txt`, don't. No model has driven deskbox yet, and no x86 machine has run it. There
is no release, and nothing installs deskbox for you yet. [STATUS.md](STATUS.md) has what works, what is open and what
was found and fixed.

**Works today**, in a Lima VM on an Apple silicon Mac with an M3 or later:

- Start sessions on runc, crun, gVisor or Firecracker, and drive them with computer-use actions over HTTP. The scripted
  demo passes all of its checks on each runtime ([Checks](results/README.md#checks)).
- Reset a session to a fresh browser with a warm pool, in under half a second at the median on every runtime
  ([Timings](results/README.md#timings)).
- Limit each session to its allowlist, with its credential added outside the sandbox. `deskbox verify` and the escape
  probes check it on every runtime ([Checks](results/README.md#checks)).
- Record a session as a GIF and an action trace ([recording.gif](results/runc/demo/recording.gif)), get a timeline of
  each create and reset ([trace-check.txt](results/trace-check.txt)), and export the egress log as JSON Lines.
- Serve the API on a Unix socket that admits only the users and the group you name
  ([api-socket.txt](results/api-socket.txt)).

**Not yet:**

- An install for other people: no release, installer or prebuilt image. The quickstart builds the image and a kernel.
- Linux hosts outside the Lima VM, amd64, and bare metal (#16).
- A run with a real model. `deskbox agent` is tested only against a fake Messages API (#10).
- Your own secrets. The proxy adds only tokens that deskboxd mints.
- Attacks beyond the escape probes, CI that boots a sandbox, and an outside security review.

## Why

deskbox is for people who build computer-use agents, run evals or training rollouts on a desktop, or study how agents
leak data and escape sandboxes.

- **Agents read untrusted pages.** Any page can carry a prompt injection. A hijacked agent should find no secret in its
  desktop, and no way out but its allowlist.
- **The usual starting point is not a sandbox.** Anthropic's [computer-use demo][cu-demo] runs the agent loop inside the
  desktop it controls, with the API key and a full network. Its README calls the parts "weakly separated".
- **Secrets belong outside the desktop.** A page can talk the agent into sending out any token the desktop holds.
  deskbox adds the credential on the way out, so the sandbox's files and environment never hold it
  ([verify.json](results/runc/verify.json)). A page's requests to that host still carry it
  ([Security model](#security-model)).
- **Each try should start clean.** Evals and training need the same start state every time. A leftover cookie or file
  changes the result. deskbox throws the sandbox away at each reset ([Checks](results/README.md#checks)).
- **Self-hosted and open.** Hosted desktops run in a vendor's cloud and need an account. deskbox runs on your own
  machine, needs no account, and is Apache-2.0.

### Related projects, and how deskbox differs

From each project's own docs and code, read on 2026-12-01. These are their claims, not deskbox's measurements: deskbox
has run none of them, and no file under `results/` holds these quotes yet (milestone 6).

| Project | What it is | Network from the desktop | Where credentials live |
|---|---|---|---|
| [Anthropic computer-use demo][cu-demo] | One Docker container with Xvfb, a VNC server, xdotool and the agent loop | Docker's default network, no allowlist | The API key is passed into the container |
| [E2B Desktop and E2B Embed][e2b] | Firecracker microVMs with a desktop template. E2B Cloud is hosted. Embed runs the stack on one Linux host with KVM, with no account. | IP and CIDR lists. Host names by the Host header or the TLS server name (SNI), on ports 80 and 443 only. | Secrets (beta, in E2B Cloud) added by a proxy outside the sandbox, on HTTPS |
| [OSWorld][osworld], [Windows Agent Arena][waa] | Benchmark harnesses that run a full VM per environment | OSWorld: full internet | OSWorld: a VM password, which some tasks need for sudo |
| [cua][cua] | Containers (gVisor or runc), QEMU VMs and macOS VMs, with an agent SDK. Its hosted cloud ended on 18 October 2026. | Host-enforced presets and address lists | Handed to a process inside the sandbox |
| [Browserbase][bb], [Steel][steel], [Kernel][kernel] | Remote browsers driven over the Chrome DevTools Protocol (CDP). Hosted, or Steel Browser on your own Docker. | Browserbase's rules check navigations, not a page's fetch, XHR or WebSocket calls. Kernel's [egress docs][kernel-egress] say its proxy "isn't full VM-level network isolation". | Logins filled into the page |
| [Kasm Workspaces][kasm] | Licensed desktops and browsers, streamed to people | Web filtering with TLS inspection | Inside the session |
| deskbox | A browser desktop per session, in a container or a microVM, on your machine | Loopback only. The one way out is the proxy socket ([Checks](results/README.md#checks)). | Added by the proxy outside the sandbox. Test tokens only today. |

Of these, E2B Embed is the closest that you can run yourself. We found no published time for the span deskbox
measures, from a reset until the browser requests the page. Milestone 7 times E2B Embed and Anthropic's demo on the
same PC as deskbox, and runs deskbox's network attacks inside E2B Embed.

## Quickstart

The goal is a first success within 5 minutes: a screenshot of a page in a fresh sandbox. Today it takes longer. The
first VM setup builds the sandbox image and a guest kernel, and one setup run that built the kernel took 462 s, its
155 MB download included ([kernel.txt](results/firecracker/kernel.txt)). Milestone 8 builds an installer and prebuilt
images in CI, and times the quickstart on clean machines. The first release that carries them is milestone 11's.

### On an Apple silicon Mac (Lima VM)

You need:

- A Mac with an M3 or later and macOS 15 or later. `vm/deskbox.yaml` turns on nested virtualization, which needs both.
  deskbox has run only on an Apple M5 Pro ([results/README.md](results/README.md)).
- [Homebrew](https://brew.sh) and an internet connection.
- Room for the VM: `vm/deskbox.yaml` gives it `cpus: 4`, `memory: 6GiB` and `disk: 20GiB`.
- Ports 18170 and 18179 free on the Mac's 127.0.0.1. Lima uses them for the API and for ssh.

> [!CAUTION]
> The VM mounts your clone writable at `/deskbox`. Code that escapes a sandbox to the VM's root could change files
> there that your Mac runs later, such as `hack/e2e.sh`. In milestone 8 the installed Mac VM has no host mount, and
> this dev VM mounts the clone read-only.

1. Install Lima and Go, and get the code. deskbox needs Lima 2.0.0 or later and Go 1.26.11 or later.
   ```sh
   brew install lima go
   git clone https://github.com/dbabi/deskbox.git
   cd deskbox
   ```
2. Point the VM's mount at your clone. `vm/deskbox.yaml` names the owner's checkout today, and this line puts yours in
   its place. Don't commit the change.
   ```sh
   sed -i '' "s|location: .*|location: \"$PWD\"|" vm/deskbox.yaml
   ```
3. Create and set up the VM. This is the long step.
   ```sh
   vm/up.sh
   ```
   It creates the Lima VM `deskbox` (Debian 13), installs runc, crun, gVisor and Firecracker, builds the sandbox image
   with debootstrap, builds the microVMs' guest kernel, and makes the image's ext4 copy for them. Its whole run has not
   been timed. Two older runs give a sense of it: a setup run that built the kernel took 462 s, its 155 MB download
   included ([kernel.txt](results/firecracker/kernel.txt)), and a run on older code that rebuilt only the image took
   45.5 s ([rootfs.txt](results/rootfs.txt)). That older setup had no kernel or ext4 step; an image rebuild today also
   remakes the ext4 copy, which has not been timed. Later runs skip what is already built. If it prints
   `free memory ...% < 25%, waiting`, close apps until it goes on.
4. Build deskbox on the Mac: deskboxd and the guest for the VM, and the CLI for the Mac.
   ```sh
   for c in deskboxd deskbox-guest; do
     GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/linux/$c ./cmd/$c
   done
   go build -o bin/deskbox ./cmd/deskbox
   ```
5. Start deskboxd in the VM, with runc and one warm sandbox, and check that the Mac reaches it.
   ```sh
   limactl shell deskbox -- sudo /deskbox/vm/deskboxd.sh start --runtime runc --pool 1
   curl -s 127.0.0.1:18170/healthz
   ```
   `curl` prints `{"ok":true,"runtime":"runc","warm":1}` once the warm sandbox has booted. If it prints nothing, run it
   again a second later: Lima forwards the port a moment after deskboxd opens it.
6. Run the scripted demo, and look at your first screenshot.
   ```sh
   ./bin/deskbox demo --record --out /tmp/deskbox-demo
   open /tmp/deskbox-demo/01-page.png
   ```
   The demo opens the stand-in page in a sandbox, types into it, tries a host off the allowlist, resets, and opens the
   page over HTTPS. It prints one `PASS` line per check, 17 in all with `--record`, and exits 0. `01-page.png` is the
   page in a fresh sandbox, loaded through the proxy with the session's credential. The folder also holds five more
   screenshots, `recording.gif`, `trace.jsonl` and `demo.json`.

The other steps have not been timed. On a VM that was already set up, the demo's checks ran from 19:27:03 to 19:27:05
in the runc run of [e2e.txt](results/e2e.txt).

If a step fails, deskboxd's log in the VM says why: `limactl shell deskbox -- sudo tail -20 /var/log/deskboxd.log`.

Next:

- `hack/e2e.sh runc` runs the full checks: the demo, verify with the escape probes, and the timings. It needs `python3`.
  It overwrites the evidence in `results/runc/` in your clone. Name other runtimes to run them too:
  `hack/e2e.sh runc crun runsc firecracker`.
- `deskbox agent` lets Claude drive a session. It spends money on your Anthropic account. The key comes from
  `ANTHROPIC_API_KEY` on the Mac and goes only to Anthropic's API; the unit test `TestAgent` checks that it never
  reaches deskboxd. No one has run it with a real key yet (#10). `read -rs` keeps the key out of your shell history,
  and `--out` must not hold an earlier agent run.
  ```sh
  read -rs ANTHROPIC_API_KEY && export ANTHROPIC_API_KEY
  ./bin/deskbox agent --task "Type hello into the text box" --out /tmp/deskbox-agent
  ```
- `limactl stop deskbox` stops the VM. **`limactl delete deskbox` deletes the VM and everything in it, with no
  prompt.**

### On Linux

Not supported yet. deskboxd is a Linux program, but every script assumes the Lima VM and arm64. Milestone 6 runs the
checks on a Debian 13 or Ubuntu 26.04 host without Lima, and milestone 8 builds an installer for both.

## Features

### Built

Each runs in the Lima VM on one Mac.

| Feature | What it does | Evidence |
|---|---|---|
| Four runtimes | `deskboxd --runtime runc`, `crun`, `runsc` (gVisor) or `firecracker`. Containers share one read-only image and keep their writable state in memory. A microVM boots its own kernel and has no network device; its VMM runs as the sandbox's own host uid, in a network namespace with only lo and in the sandbox's cgroup, and dies with deskboxd. | The demo passes 17 of 17 checks, and verify 26 of 26 (27 of 27 in a microVM), on each runtime: [Checks](results/README.md#checks). The VMM's confinement, in an older run: [vmm.txt](results/firecracker/vmm.txt) |
| Per-sandbox limits | 1 GiB of memory with no swap, 1024 processes and 4096 open files per sandbox (`--memory`, `--pids`). `--cpus` sets a CPU quota. deskboxd refuses a microVM setup that doesn't fit the host's memory. | verify checks the 1 GiB limit on every runtime and the 1024 limit in a microVM: [Checks](results/README.md#checks). Every sandbox of the 1.5-CPU sweeps read `cpu.max` `150000 100000`: [runc](results/runc/density-sweep-cpus1.5.json), [crun](results/crun/density-sweep-cpus1.5.json), [gVisor](results/runsc/density-sweep-cpus1.5.json). The memory check at start is a unit test (`TestVMBudget`). |
| Computer-use API | Takes the input of Anthropic's computer-use tool, with the action named in an `action` field, plus `navigate`, at 1280x800. A call from the `computer_toolset_20260801` toolset names the action in its tool name instead; `deskbox agent` maps it and expands `key`'s `repeat`. `zoom` is not offered. | The demo runs 6 of the 16 actions (`screenshot`, `type`, `mouse_move`, `left_click`, `key`, `cursor_position`) and `navigate`: [demo.json](results/runc/demo/demo.json). The other 10 have unit tests only. |
| Warm pool and reset | Keeps a booted sandbox ready, so a reset is a swap. Refills wait `--refill-delay` (2 s under gVisor) and boot at `cpu.weight` 1; a claim raises it to 100. The guest opens the page over chromium's DevTools pipe, not a TCP port. | Warm reset to first page request, p50 (the median) and p95 (the slowest of 20 runs), in the last full run, at a Mac load of 25-29 for the containers and 14 for Firecracker: 47.31 (136.54) ms runc, 42.08 (172.33) ms crun, 194.28 (441.94) ms gVisor, 317.47 (426.48) ms Firecracker ([Timings](results/README.md#timings)). A later Firecracker run on #6's code, N=10 at a load of 19-26, had 436.68 (1779.53) ms ([bench](results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool1.json)). Refill weights, in an older run: [pool-weights.txt](results/pool-weights.txt). Only PID 1 and chromium's browser process hold the pipe, on runc, crun and gVisor; not checked on Firecracker: [devtools-path.txt](results/devtools-path.txt) |
| Egress proxy | One per sandbox. It checks the allowlist before any lookup, refuses names with a non-public address, and dials only the addresses it checked. It caps requests in flight and bytes per session. | Off-list hosts and ports get 403, and the sandbox has no other way out: verify's network checks, [Checks](results/README.md#checks). A 4096-byte budget gave `200 200 000 403 403 403 000 000`: [egress-caps.txt](results/runc/egress-caps.txt). The non-public refusal, the checked dial and the in-flight cap are unit tests in `internal/egress`, with no `results/` file yet (milestone 6). |
| Credentials outside the sandbox | A token per session, added by the proxy on HTTP and HTTPS. HTTPS goes through a CA made for that sandbox, whose key stays in deskboxd. A reset revokes the token, mints a new one and makes a new CA. | No credential in the sandbox's writable state or PID 1's environment, and no private key there or in PID 1's arguments: [verify.json](results/runc/verify.json). After a reset the CA is new and requests carry a live credential (the same file); that the old token is refused is a unit test (`TestPolicyAndCredentials`). The page over HTTPS with the credential: [06-https.png](results/runc/demo/06-https.png) |
| Egress log | Each proxy decision, up to the last 1000 allowed and 1000 refused per session, with the sandbox generation it came from, as JSON or JSON Lines. | The demo finds the intercepted CONNECT and the credential added inside it: [demo.json](results/runc/demo/demo.json) |
| Recording | `deskbox demo --record` keeps a GIF and an action trace of the session. | In each runtime's kept pass, 4.00 to 4.35 frames per second, a longest gap of 369 ms and 0 screenshots dropped: [Checks](results/README.md#checks). The gap check is flaky on Firecracker: it failed 1 of 3 passes of the last run ([e2e.txt](results/e2e.txt)). |
| Traces | The timings of up to 11 spans per create and reset, from deskboxd, the guest and the stand-in, at `GET /v1/sessions/{id}/trace`. All 11, the stand-in's `first_page_request` among them, come only when the session's page is the stand-in, with a credential for it. | Every traced create and reset of the last run has all 11 and passes the checks: [trace-check.txt](results/trace-check.txt) |
| `deskbox verify` and escape probes | `deskbox verify` runs 26 isolation checks in a container, 27 in a microVM and 29 on snapshot clones. `--probes` adds 23 calls a sandbox must not get through, each of which must fail with the refusal it expects. | 23 of 23 refused on runc, crun, gVisor and Firecracker: [Checks](results/README.md#checks) |
| `deskbox bench` | Times create and reset to the first page request, n runs, with and without a warm pool, and keeps each run's trace. | [Timings](results/README.md#timings) |
| Cleanup | Teardown kills a sandbox, waits for its cgroup to empty and removes it. At start deskboxd kills what an earlier run of the same runtime left, and removes its dirs and empty cgroups. | 0 sandbox cgroups left after a stop, on each runtime: [Checks](results/README.md#checks) |
| Unix socket API | `deskboxd --socket` admits only the uids and the group you name, as the kernel reports them. | Others fail at connect(2), or get 403 if the socket is opened up by hand: [api-socket.txt](results/api-socket.txt) |
| Density sweeps | `hack/density.sh` adds sessions until VM memory would fall under 20%. | 20 runc sessions at 209.7 MiB each ([runc](results/runc/density-sweep.json)) and 15 gVisor sessions at 272.8 MiB each ([gVisor](results/runsc/density-sweep.json)) in the 6 GiB VM |
| Firecracker snapshots (experimental, off by default) | `deskboxd --snapshot` restores every microVM from one template. Each clone takes deskboxd's clock and reseeds its kernel's randomness. chromium's own state is still shared across clones (#34). | verify passes 29 of 29 on clones: [verify.json](results/firecracker/snapshot/hygiene/verify.json). Slow in the nested Lima VM; bare metal is not measured (#16). On #5's code, before the clock and reseed steps, a clone's cold create reached the first page request in 6.60 s p50, n=10 ([bench-pool0.json](results/firecracker/snapshot/bench-pool0.json)). |
| Agent loop | `deskbox agent` runs Claude's computer-use loop on the Mac, against a session. | None yet: tested only against a fake Messages API (#10) |
| Fuzzing | Fuzz targets for the host-guest framing, the allow rules and the proxy's parsing run 30 seconds each on every pull request and weekly. | [fuzz.yml](.github/workflows/fuzz.yml). No `results/` file yet. |

### Designed, not built

| Feature | Plan | Milestone |
|---|---|---|
| Attack suite | `deskbox verify --attacks`: UDP and QUIC, raw IP and IPv6, DNS to any resolver, request smuggling, WebRTC and DNS-over-HTTPS from a page, another sandbox's sockets, and a noisy neighbor. Each must fail with the refusal it lists. | 6 |
| Checks in CI | demo, verify, the probes and the attacks for runc, crun and gVisor, on amd64 and arm64 runners, on pull requests that touch the code and weekly. Firecracker too where a runner has `/dev/kvm`. | 6, 7 |
| Hardening | One manifest with a hash in the repo for every download: today only the kernel tarball's hash is in the repo, Firecracker is pinned by version, and gVisor is "latest". deskboxd refuses runc and crun when Yama's ptrace scope (a kernel setting that limits ptrace) is 0. The TCP API refuses browser requests. A threat model with a test for each claim. | 6 |
| amd64 and bare metal | Containers and Firecracker on x86 hosts. Runs on an x86 PC with KVM pick the default runtime per platform, and decide whether snapshots ship. | 6, 7 |
| A real model | A 10-task suite on local fixture pages, graded from what the pages received. Fonts for CJK and emoji. | 7 |
| Install | A Linux installer and a Mac install through Lima, with images and kernels built in CI. deskboxd under systemd. The Unix socket by default, and no TCP port. `deskboxd check` names what a host is missing. The first signed release that carries them is milestone 11's. | 8 |
| API v1 and clients | An OpenAPI spec, stable error codes, a public Go module, a Python client, a driver for the computer-use toolset in Anthropic's Python SDK, and CLI session commands. | 9 |
| Your own secrets | The caller's credential, added on HTTPS only. A missing secret refuses the request instead of sending it without. | 9 |
| Session limits | An idle timeout and a lifetime per session. | 9 |
| Releases and updates | Reproducible builds, software bills of materials (SBOMs), signed releases, upgrade and rollback, and chromium security updates without a reinstall. | 10 |
| Guides | Install, configuration, the API, runtimes, operations, and a contributor guide. | 11 |

## Architecture

```text
Mac: your agent code, or the deskbox CLI
  |  HTTP to 127.0.0.1:18170, which Lima forwards into the VM
  v
+----------------------------------------------------------------------+
| Lima VM "deskbox" (Debian 13)                                        |
|                                                                      |
| deskboxd, as root                                                    |
|   API -- session manager -- warm pool                                |
|   egress proxy, one per sandbox: the allowlist, a checked dial,      |
|     the credential added here, TLS with the sandbox's own CA         |
|   stand-in web app, for tests                                        |
|         |                    |                                       |
|         | ctl socket         | egress socket   (a pair per sandbox)  |
|  +------v--------------------v------------------------------------+  |
|  | sandbox: a container (runc, crun or gVisor), or a Firecracker  |  |
|  |   microVM with its own kernel, reached over vsock              |  |
|  | loopback only, no capabilities, seccomp, a read-only image     |  |
|  | deskbox-guest (PID 1) -- Xvfb -- chromium                      |  |
|  +----------------------------------------------------------------+  |
+----------------------------------------------------------------------+
```

Everything in the diagram is built. An installer, a systemd unit, the socket API by default and signed images are
designed, not built (milestones 8 to 10).

- `cmd/deskboxd`, the daemon: the API, the session manager and warm pool, one egress proxy per sandbox, and the
  stand-in web app.
- `cmd/deskbox-guest`, PID 1 in each sandbox: it starts Xvfb and chromium, runs the actions on the X display, opens
  pages over chromium's DevTools pipe, and forwards chromium's proxy port to the egress socket.
- `cmd/deskbox`, the CLI: `demo`, `verify`, `bench`, `density` and `agent`.

[ARCHITECTURE.md](docs/design/ARCHITECTURE.md) covers each part, its interfaces, its decisions and their evidence.
[DECISIONS.md](DECISIONS.md) records why each piece is the way it is.

### API

```text
GET    /healthz                      {"ok":true,"runtime":"runc","warm":1}
POST   /v1/sessions                  {"allow":["app.deskbox.test"],"credentials":[{"host":"app.deskbox.test"}],"url":"http://app.deskbox.test/"}
GET    /v1/sessions                  the ids of the live sessions
GET    /v1/sessions/{id}             the session: allowlist, credential hosts, generation, resets
POST   /v1/sessions/{id}/actions     {"action":"left_click","coordinate":[400,314]}   {"action":"type","text":"hi"}   {"action":"screenshot"}
GET    /v1/sessions/{id}/screenshot  image/png
POST   /v1/sessions/{id}/reset       a fresh sandbox, credential and CA; the same session id
GET    /v1/sessions/{id}/egress      the proxy's decisions (capped, below); ?format=jsonl gives JSON Lines
GET    /v1/sessions/{id}/trace       a timeline of each create and reset
DELETE /v1/sessions/{id}
```

Two more routes serve the tests: `GET /v1/sessions/{id}/standin` (what the stand-in page received) and
`POST /v1/sessions/{id}/exec` (a command in the sandbox, only with `deskboxd --allow-exec`). Milestone 8 moves both out
of `/v1`.

Allow entries are `host`, `*.suffix`, or either with `:port`. No port means 80 and 443. The proxy checks the entry
before any lookup, refuses a name with any non-public address, and dials only the addresses it checked. It caps each
sandbox's requests in flight (`--egress-conns`, default 64) and each session's bytes, resets included
(`--egress-bytes`, default 1 GiB). The egress log shows those refusals as `conn_limit` and `byte_limit`; a run with a
4096-byte budget shows `byte_limit` ([egress-caps.txt](results/runc/egress-caps.txt)).

A credential host is an exact allow entry. The proxy adds the session's credential to its requests on plain HTTP and on
HTTPS. For HTTPS it terminates the browser's TLS with a certificate from the sandbox's own CA. The sandbox gets the
CA's certificate, never its key. CONNECT to any other host is an opaque tunnel.

The egress log keeps a session's last 1000 allowed and last 1000 refused decisions, across resets. The
`Deskbox-Egress-Dropped-Allowed` and `Deskbox-Egress-Dropped-Refused` headers count what the caps dropped, so `0` in
both means the log is whole.

## Security model

deskbox assumes every page is hostile, and that an attacker can run any code as the session user inside the sandbox. It
also treats the guest program as untrusted: deskboxd reads its messages under size caps and strict framing. Other local
users and pages in your own browser are not covered yet (see the limits below).

| Rule | Status |
|---|---|
| 1. A sandbox reaches the network only through its proxy, and only the session's allowlisted hosts with public addresses. | Built. Tested on all four runtimes: off-list hosts get 403, the sandbox has loopback only and no DNS, and a direct connection to the VM fails ([Checks](results/README.md#checks)). The public-address check is a unit test only. UDP, raw IP, IPv6 and attacks from a page are not tested yet (milestone 6). |
| 2. A sandbox's files and environment never hold its credential or its CA's private key. | Built and tested: verify finds the credential in none of the writable dirs or PID 1's environment, and finds no private key there or in PID 1's arguments ([verify.json](results/runc/verify.json)). The credentials are test tokens only. A credential host that echoes request headers shows the credential to the sandbox (below). |
| 3. No sandbox state survives a reset. | Built. Tested for files, cookies, the CA and the credential ([Checks](results/README.md#checks)); browser storage is not tested yet (milestone 6). The session's allowlist, byte budget and egress log carry over by design. |
| 4. Nothing in a sandbox runs as host root. | Built and tested on all four runtimes: no sandbox process runs as host root, and 23 of 23 escape probes are refused ([Checks](results/README.md#checks)). |
| 5. A sandbox can't reach another sandbox's sockets. | Built, not tested from inside a sandbox yet (milestone 6). Each sandbox sees only its own socket dir, 0700 and owned by its own host uid. |

Known limits of what is built today:

- The TCP API on 127.0.0.1:18170 has no authentication. Anyone with a shell on the Mac or in the VM can drive every
  sandbox. deskboxd doesn't check the Host or Origin header yet, so a web page in a browser on the same Mac may be able
  to call it. That is not tested. Milestone 6 adds those checks.
- `deskboxd --socket` admits only the users you name, but each allowed caller can drive every session.
- runc and crun share the VM's kernel with the sandbox. At Yama ptrace scope 0, a process in a runc or crun sandbox
  seized its PID 1 ([ptrace-scope.txt](results/ptrace-scope.txt)). `vm/provision.sh` sets scope 1, but deskboxd doesn't
  check it yet. chromium runs with `--no-sandbox`.
- For a credential host, the proxy terminates TLS with the sandbox's own CA, which can sign for any name. Every request
  to that host gets the credential, a page's included, and a host that echoes headers shows it to the sandbox.
- Setup downloads gVisor's latest release, checked only against a hash from the same server. Firecracker's VMM is not
  jailed. With `--snapshot`, clones share their template's chromium state (#34).

[SECURITY.md](SECURITY.md) has the claims, the known limits and how to report a problem privately. The Security model
section of [ARCHITECTURE.md](docs/design/ARCHITECTURE.md) lists the threats, what holds and what doesn't.

## Roadmap

deskbox is built in milestones, in this order. From milestone 6 on, each milestone ends with a gate that must pass
before the next one starts. Milestones 1-5 were built in parallel; their gates were written afterwards, from what they
delivered. [PLAN.md](docs/design/PLAN.md) has each gate in full and the order of work. The issues are on GitHub, by
[milestone](https://github.com/dbabi/deskbox/milestones).

1. **Faster, steadier reset: done.** A warm reset reaches the first page request in under 100 ms p50 on runc and crun,
   and under 1 s p95 on gVisor, and every page opens over DevTools ([Timings](results/README.md#timings)).
2. **Firecracker backend: done.** microVMs pass the demo, verify and the escape probes
   ([Checks](results/README.md#checks)), and in an older run no VMM outlived a killed deskboxd
   ([vmm.txt](results/firecracker/vmm.txt)). Two clones of one snapshot draw their own randomness and take deskboxd's
   clock ([verify.json](results/firecracker/snapshot/hygiene/verify.json)).
3. **Egress and credentials: done.** Off-list hosts are refused on every runtime. HTTPS credentials go through a CA per
   sandbox whose key stays outside it. A byte budget refuses what goes past it
   ([egress-caps.txt](results/runc/egress-caps.txt)).
4. **Recording, socket API and evidence: done.** In each runtime's kept pass, recordings had no gap over 1000 ms; on
   Firecracker the check failed in 1 of 3 passes of the last run, and once in an earlier run
   ([Checks](results/README.md#checks)). The Unix socket refuses callers outside its group
   ([api-socket.txt](results/api-socket.txt)). One run of all four runtimes, each timing taken 20 times (N=20), backs
   the checks and timings ([e2e.txt](results/e2e.txt)); each older file names its own run
   ([results/README.md](results/README.md)).
5. **Density, tracing, hardening: done.** Density sweeps stop before VM memory falls under 20%: 20 runc and 15 gVisor
   sessions in 6 GiB ([runc](results/runc/density-sweep.json), [gVisor](results/runsc/density-sweep.json)). Every traced
   create and reset has all 11 spans ([trace-check.txt](results/trace-check.txt)). The escape probes are refused on all
   four runtimes ([Checks](results/README.md#checks)).
6. **Isolation under attack: next.** Every attack on a written list fails on all four runtimes in the Lima VM, and on
   the three container runtimes in CI on amd64 and arm64: UDP and QUIC, raw IP and IPv6, DNS, request smuggling,
   attacks from a page, another sandbox's sockets and a noisy neighbor.
7. **Bare metal and a real model: planned.** Every check and attack passes on an x86 PC with KVM, and rules written
   before the run pick the default runtime. A real model runs 10 fixture tasks, graded from what the pages received,
   with no deskbox error. E2B Embed and Anthropic's demo are timed on the same PC.
8. **Install and first success: planned.** On a Mac account that never ran deskbox, and on fresh Linux hosts, the
   quickstart installs a CI build and saves a first screenshot within 5 minutes. A default install opens no TCP port,
   the installed Mac VM mounts nothing from the Mac, and uninstall leaves nothing behind.
9. **API v1, clients and credentials: planned.** An OpenAPI spec matches the server both ways. Go and Python clients,
   and a driver for the computer-use toolset in Anthropic's Python SDK, pass in CI. A caller's own secret reaches its
   host and appears in no log, file or answer.
10. **Signed releases and updates: planned.** Two builds of one commit are byte-identical. A dry-run release signed with
    a throwaway key verifies. Upgrade, rollback and a chromium update work without a reinstall.
11. **Benchmark and first release: planned.** From the signed release's own files, the quickstart saves a first
    screenshot within 5 minutes on clean Mac and Linux machines. The benchmarks run on the release commit. An outside
    security review leaves no high or critical finding open. 2 of 3 outside testers reach a first screenshot within 10
    minutes. v1.0.0 is signed.

## Contributing

deskbox is early, and the design still changes. Issues and pull requests are welcome. Follow the change flow and the
rules in [AGENTS.md](AGENTS.md). A guide for people, with the dev setup, is planned for milestone 11.

- Every change starts with a GitHub issue. Use the Task or Bug form in
  [.github/ISSUE_TEMPLATE](.github/ISSUE_TEMPLATE/). Blank issues are off.
- Branch from `main` as `issue-<n>-<slug>`, and open a pull request with `Closes #<n>` in its body. It is squash-merged
  once the `test` and `lint` checks pass.
- Before you push, run `go vet ./... && go test -race ./...`, `gofmt -l .` (it must print nothing) and
  `shellcheck hack/*.sh vm/*.sh image/*.sh`.
- A change to the sandbox spec, the guest, the proxy or the session manager also runs `hack/e2e.sh` for each runtime it
  touches, and updates `results/` with the new evidence. Record each design decision in [DECISIONS.md](DECISIONS.md),
  and keep [STATUS.md](STATUS.md) current.
- Tests touch only this machine and its own sandboxes. Use fake credentials and the stand-in web app only.
- Report security problems privately, as [SECURITY.md](SECURITY.md) describes. Do not put any details in a public issue.

## License

Apache-2.0. See [LICENSE](LICENSE). Some code and data come from [agentbox](https://github.com/dbabi/agentbox) (same
owner, Apache-2.0): podman's seccomp profile and the seccomp tightening, the special-purpose address ranges, and the
mascot renderer. Each file says so.

<p align="center"><img src="mascot/deskbox-mascot.png" alt="Dex, the deskbox mascot" width="128"><br><sub>Dex keeps its plug out. <a href="mascot/README.md">Meet Dex</a>.</sub></p>

[cu-demo]: https://github.com/anthropics/claude-quickstarts/tree/main/computer-use-demo
[e2b]: https://e2b.dev
[osworld]: https://github.com/xlang-ai/OSWorld
[waa]: https://github.com/microsoft/WindowsAgentArena
[cua]: https://github.com/trycua/cua
[bb]: https://www.browserbase.com
[steel]: https://github.com/steel-dev/steel-browser
[kernel]: https://www.kernel.sh
[kernel-egress]: https://www.kernel.sh/docs/browsers/egress-allowlists.md
[kasm]: https://docs.kasm.com
