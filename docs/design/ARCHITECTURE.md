# deskbox: Architecture Design v1

**Status:** v1 design. v0 and milestones 1-5 are built on `main` at `1478839` (2026-12-01). Every item of their gates
passed, on files under `results/` or on tests in CI. Most of that evidence is #31's run on `b93bb1e` and #6's on
`d8b05d8`; §13 names the run of each item that was last measured on older code. Milestones 6-11 are designed, not
built. Implementation proof is the per-milestone gates in §13.

**Date:** 2026-12-01.

**Changelog:** 2026-12-01, v1: the first design record. It sorts the 29 decisions in
[DECISIONS.md](../../DECISIONS.md) and their evidence by subsystem (§3 to §10), states the security model (§11) and
the failure modes (§12), and designs what v1 adds in milestones 6-11: the attack suite, bare-metal runs and a real
model, the installers, API v1 with clients and caller secrets, signed releases and updates, and the first public
release (§13).

**Base (where every measured number in this file comes from):** Debian 13 in one Lima VM (vz, nested
virtualization) on an Apple M5 Pro, 4 vCPUs, 6 GiB (MemTotal 5927 MiB), VM kernel 6.12.118+deb13-cloud-arm64
([results/README.md](../../results/README.md), [results/runc/vm.txt](../../results/runc/vm.txt)); runc 1.1.15+ds1
with libseccomp 2.6.0, crun 1.21 and runsc release-20261123.2 ([runc](../../results/runc/vm.txt),
[crun](../../results/crun/vm.txt), [runsc](../../results/runsc/vm.txt)); Firecracker v1.18.0 and a guest kernel
6.18.62 that deskbox builds, sha256 `5b864c49…f0c1` ([results/firecracker/vm.txt](../../results/firecracker/vm.txt));
chromium 156.0.8078.79-1~deb13u1 from Debian 13 (trixie) ([results/rootfs.txt](../../results/rootfs.txt)); Go
1.26.11 (`go.mod`).

**Reviews.** No one outside the project has reviewed deskbox; an outside review is a gate item of milestone 11. #4, #5
and #6, among other changes, had a review inside the project before merge. GitHub holds no review records for them:
each PR body lists its review's findings under "Review findings", and [STATUS.md](../../STATUS.md) lists what was
found and fixed, each with the test that pins the fix.

**How this file cites.** `D<n>` is section n of [DECISIONS.md](../../DECISIONS.md), the record of each decision and
why. `§n` is a section of this file. Evidence links point into [results/](../../results/README.md), and each number
beside a link is the one in that file. **Built** means merged on `main` at `1478839`. **Designed, not built** names
the milestone that builds it. **Not measured** means no file under `results/` holds the number. Milestones are the
GitHub milestones "1. Faster, steadier reset" to "11. Benchmark and first release"; [PLAN.md](PLAN.md) orders them.

## 0. Principles

1. **The sandbox has no network.** Its network namespace has loopback only: no device, no route, no resolver. The one
   way out is a per-sandbox Unix socket (vsock port 1025 in a microVM) to deskboxd's egress proxy (D4). There is
   nothing to filter, so nothing to get around. **Limit:** the proxy is deskbox's own code, so a proxy bug is an
   egress bug. Fuzzing covers its parsing today; the attack suite of milestone 6 covers bypasses.
2. **Secrets stay outside.** Credentials and each sandbox's CA key live only in deskboxd's memory. The proxy adds the
   credential to requests on their way out, and the sandbox gets the CA's certificate, never its key (D5, D26). The
   model loop and its API key run on the caller's side, not in the sandbox (D19). **Limit:** every request from the
   sandbox to a credential host gets the credential, pages included (§11.4).
3. **Reset throws the sandbox away.** Every sandbox mounts one read-only image, and all its writable state is tmpfs.
   A reset swaps in another sandbox, with a new credential and a new CA (D2, D8). **Exception:** snapshot clones share
   what their template's processes made before the snapshot (D29, #34), so `--snapshot` is off by default.
4. **The guest is untrusted.** deskboxd reads PID 1's messages as hostile input: framed, size-capped, one request in
   flight. A malformed, oversize or out-of-step answer marks the sandbox dead (D6). **Limit:** today the guest's
   error text passes through, up to 32 MiB per answer; milestone 6 caps it.
5. **The API speaks the model's tool.** An action takes the input of Anthropic's computer-use tool, with the action
   named in an `action` field; `navigate` is the one extra, and `zoom` is withheld (D7, D19). A model's tool call maps
   onto one API call; a `computer_toolset_20260801` call needs its tool name turned into the action first (§4.2).
6. **One runtime interface, four boundaries.** runc, crun, gVisor and Firecracker sit behind one `session.Runtime`
   interface and pass the same checks (D2, D27). The default per platform is picked by a rule written before the
   bare-metal numbers exist (§3.4; designed, milestone 7).
7. **Local by default.** Every listener binds 127.0.0.1 or a Unix socket, or, in a microVM, a vsock port that serves
   only the host (CID 2; §2.4). Tests and probes touch only the local machine, with fake credentials and a stand-in
   upstream ([AGENTS.md](../../AGENTS.md), D9). v1 serves the API on a Unix socket by default and opens no TCP port
   (designed, milestone 8).
8. **Measured, not claimed.** Every number of speed, density, safety or ease names a file under `results/` that keeps
   the command and its output ([AGENTS.md](../../AGENTS.md)). Where no file exists, the text says "not measured" or
   "designed, not built". This file states what does not hold (§11.4) and what the test rig can't show (§11.5).

## 1. System context

Parts marked * are designed, not built.

```
 caller, outside every sandbox: an agent loop and its model key (deskbox agent; the Python client and the SDK
 toolset driver*), a test or eval harness, the deskbox CLI
   │ HTTP/1.1 and JSON. Today: TCP 127.0.0.1:18170 with no auth (the default), or --socket with kernel peer
   │ credentials. v1*: /run/deskbox/api.sock for the deskbox group only; on a Mac, Lima forwards that socket.
   ▼
 Linux host (today: one Lima VM on a Mac; v1*: also Linux with KVM, and Linux without KVM)
   deskboxd (root): API · session manager · warm pool · one egress proxy per sandbox · stand-in upstream (tests)
     │
     ├── ctl: framed JSON on the sandbox's ctl.sock (vsock port 1024 in a microVM) ─────┐ one pair per
     ├── egress: HTTP proxy protocol on its egress.sock (vsock port 1025) ──────────────┤ sandbox, and
     │                                                                                  ▼ nothing else
     │   sandbox: a runc, crun or runsc container, or a Firecracker microVM. No network device.
     │     deskbox-guest (PID 1) ── Xvfb :0 ── chromium (--no-sandbox; DevTools on fds 3 and 4;
     │     its proxy is the guest's forwarder on 127.0.0.1:3128)
     │
     └── the proxy dials only allowlisted names whose answers are all public addresses, and adds the session's
         credential there. Tests reach only the stand-in, as app.deskbox.test and other.deskbox.test.
```

deskbox is one daemon on one Linux host. It keeps disposable sandboxes and an HTTP API to drive them. Each sandbox
runs one chromium on Xvfb, with no window manager and no other apps: "desktop" in this file means that browser. The
caller, and any model key it holds, stays outside every sandbox.

### 1.1 Who uses it, for what, and what they use today

Read on 2026-12-01 from public pages and read-only GitHub API calls. What other products do is quoted from their own
docs; deskbox has run none of them, and no file under `results/` holds these quotes yet (milestone 6 backs or removes
them). Their published numbers measure other spans than deskbox's, so this file quotes none of them. Milestone 7 times
the closest two on one machine.

| Who | What they need | What they use today | What deskbox gives them |
|---|---|---|---|
| **Agent builders trying computer use** (product and startup teams evaluating Claude, OpenAI or Gemini computer use) | A first success in minutes on their own laptop. The model key and site credentials outside the desktop. A limit on where the agent goes. A clean desktop for each try. A driver for the computer-use toolset in Anthropic's Python SDK (`computer_toolset_20260801`), called "the SDK" below. | Anthropic's [computer-use demo](https://github.com/anthropics/claude-quickstarts/tree/main/computer-use-demo): one container with sudo, no enforced egress, the key inside, "weakly separated" in its own README. [OpenAI's](https://github.com/openai/openai-cua-sample-app) and [Google's](https://github.com/google-gemini/computer-use-preview) sample apps, which have no OS sandbox. Hosted [E2B Desktop](https://github.com/e2b-dev/desktop) with its toolset driver. Browser-only services: Steel, Browserbase, Kernel. | Built: credentials added outside (§5.4), a per-session allowlist (§5.2), a clean sandbox at each reset (§6), and `deskbox agent`, which has never run with a real key (#10). Designed: installers and a quickstart, whose time is not measured (milestone 8), and the SDK driver (milestone 9). |
| **RL environment builders** (teams that run many computer-use rollouts to train or tune models) | Resets to the same start state, fast and often. Many desktops per host. A pinned image and a controlled network. Trajectories. | [OSWorld](https://github.com/xlang-ai/OSWorld) and [OSWorld-V2](https://github.com/xlang-ai/OSWorld-V2) on Docker with KVM or cloud images; [Windows Agent Arena](https://github.com/microsoft/WindowsAgentArena); [HUD](https://github.com/hud-evals/hud-python); Cua Bench; the [Kubernetes agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) warm pools; Modal; E2B fork. | Built: a warm reset reaches the first page request in 47.31 ms p50 on runc ([bench](../../results/runc/bench-pool1.json)); 20 runc sessions fit in the 6 GiB VM at 209.7 MiB each ([sweep](../../results/runc/density-sweep.json)); a trace of every create and reset, and recordings through `deskbox demo --record` (§9). Designed: amd64 and bare metal (milestone 7). Out of scope: more than one host (§14). |
| **Eval harness authors** (maintainers of OSWorld, BrowserGym, WebArena or Cua Bench, and internal eval teams) | One provider interface: reset, act, screenshot, evaluate. Pinned images. A network limited to the benchmark's mocked sites. Tasks in parallel. | OSWorld's provider layer (12 providers), pinned Docker digests and cloud images, mocked sites they host themselves, BrowserGym with a local Chromium. | Built: reset, act and screenshot routes (§2.3), and allow rules by host or `*.suffix` (§5.2). Not supported in v1: mocked sites on private addresses, such as localhost or a LAN, which the proxy refuses by design (§14). Designed: a parallel bench (milestone 7). Not built: an OSWorld provider. Out of scope: a full desktop with office apps and sudo (§14). |
| **Security researchers** (people who study prompt injection, exfiltration and sandbox escape in computer-use agents) | A target that is safe to attack and open to inspection. Every egress decision. A boundary they can swap. Probes that give the same result every time. A fake credential to try to steal. | Their own Docker and mitmproxy setups. Vendor sandboxes are closed. The Kubernetes agent-sandbox publishes a threat model. | Built: `deskbox verify` and 23 escape probes on four runtimes (§3.3), a log of the proxy's decisions with a count of any its caps dropped (§9.3), and minted fake credentials, rotated at each reset (§5.4). Designed: the attack suite (milestone 6) and an outside review (milestone 11). |
| **Teams that need self-hosted desktops** (regulated sectors, internal apps that agents must use, platform teams) | Their own hardware or network, sometimes air-gapped. Their own secrets, added outside the desktop. An egress audit. Install, upgrade, recover. A permissive license. | [Kasm Workspaces](https://docs.kasm.com/llms.txt), licensed and built for people. [E2B Embed](https://github.com/e2b-dev/runtime/blob/main/embed/README.md): one Linux host with KVM, Apache-2.0, no account. [Steel Browser](https://github.com/steel-dev/steel-browser): open source, one session, no API key check. The [AIO sandbox](https://github.com/agent-infra/sandbox). | Built: Apache-2.0, local, and a socket API authorized by the kernel's peer credentials (§8.1). Designed: caller secrets (milestone 9), installers, upgrades and rollback (milestones 8, 10). Unsupported by design: names that resolve to private addresses, and upstream HTTP proxies (§14). |

### 1.2 What this means for the design

1. **The core ideas are no longer rare.** E2B (secrets in public beta), Daytona, Modal (in beta), gondolin and
   microsandbox offer per-sandbox allowlists and credentials that a proxy adds outside the sandbox. Those alone don't
   set deskbox apart.
2. **The no-network design has to be proven by attacks.** Other egress controls have holes their own docs state.
   Kernel: "traffic that doesn't use the proxy isn't filtered"
   ([egress allowlists](https://www.kernel.sh/docs/browsers/egress-allowlists.md)). Browserbase's navigation policies
   don't check "scripts, images, `fetch` and XHR calls, and WebSockets"
   ([navigation policies](https://docs.browserbase.com/platform/browser/security/navigation-policies.md)). In E2B an
   allowed hostname also allows "all traffic to `8.8.8.8`", and "blocked connections may appear successful from
   inside the sandbox" ([internet access](https://docs.e2b.dev/network/internet-access.md)). Modal's secret injection
   "cannot be combined with" its allowlists
   ([secret injection](https://modal.com/docs/guide/sandbox-secret-injection.md)). A sandbox with no network device
   avoids these by design. Milestone 6's gate tries each kind of bypass, and every one must fail.
3. **Anthropic's guidance, and where deskbox meets it.** The SDK's "Running a computer toolset safely" says: "Run it
   in one container or VM per session, with no credentials or host mounts and egress only to the hosts the task needs.
   Keep the model loop, the toolset and the API key outside it."
   ([computer-toolset.md](https://raw.githubusercontent.com/anthropics/anthropic-sdk-python/main/computer-toolset.md)).
   deskbox meets most of it: one sandbox per session (§3), no credential in the sandbox's files or environment
   (§5.4), egress only to the session's allowlist (§5.2), and the loop and key on the caller's side (§4.2). The gaps:
   - a container gets two binds from the host besides the read-only image: its own socket dir, and the guest binary,
     read-only (a microVM gets none);
   - the Lima VM mounts the checkout writable; that mount is the VM's, not a sandbox's, and the installed Mac VM of
     milestone 8 has none (§10.3);
   - every request a page makes to a credential host carries the credential, so a host that echoes headers shows it
     to the sandbox (§11.4).
4. **We found no published number for deskbox's span.** We found no source, read on 2026-12-01, that measures a
   desktop's reset until its browser requests the page. So we measure the comparisons ourselves, on one machine:
   milestone 7 times E2B Embed and Anthropic's demo container on the same PC. If E2B Embed meets the kill test's four
   conditions there, v1 product work stops ([PLAN.md](PLAN.md), Kill test).
5. **The others add credentials on HTTPS only.** Daytona refuses plain HTTP, which "would send the real value across
   the network in cleartext" ([secrets](https://www.daytona.io/docs/en/secrets.md)). E2B injects "on intercepted TLS
   traffic only" ([inject](https://docs.e2b.dev/secrets/inject.md)), and sends a request without the header when it
   can't resolve a secret. deskbox adds credentials on plain HTTP too (D5). v1 makes plain HTTP opt-in, and a
   missing secret refuses the request (milestone 9).
6. **Injection by host has a limit every product shares.** E2B: "Every process in the sandbox that sends an HTTPS
   request to that host gets the secret, including a browser and any page it loads." deskbox works the same way
   (§11.4).

## 2. Components and interfaces

### 2.1 Component diagram

```
 caller side
   cmd/deskbox (CLI: demo, verify, bench, density, agent) ── internal/client ── internal/record
   clients/python and its toolset driver*                     api/openapi.yaml*
        │ HTTP/1.1 + JSON: TCP 127.0.0.1:18170 today; unix:/run/deskbox/api.sock in v1*
 host side: cmd/deskboxd (root)
   internal/api ── peer check on the Unix socket (SO_PEERCRED, SO_PEERGROUPS)
   internal/session ── Manager: sessions, slots, warm pool, pacing, cgroups, traces, snapshot schedule
        │ session.Runtime, session.SocketNamer, session.Snapshotter
        ├── OCI: runc | crun | runsc ── internal/oci (config.json) ── internal/seccomp (container profile)
        └── internal/firecracker: VMM, vm.json, initrd, snapshot and restore, exec over vsock
   internal/egress ── one Proxy per sandbox: policy, dial, caps, per-sandbox CA, TLS for credential hosts, log
   internal/standin ── the stand-in web app (tests)
        │ per sandbox: ctl.sock and egress.sock (Firecracker: v.sock_1024 and v.sock_1025)
 sandbox side: cmd/deskbox-guest (PID 1)
   internal/proto (framing) · internal/guest (actions, NSS store) · internal/x11, internal/keys (GetImage, XTEST)
   internal/cdp (DevTools pipe) · internal/vsock · internal/seccomp guest filter (microVM) · internal/probe
 * designed, not built
```

### 2.2 Components

| Component | What it is | Runs where, as whom | Status |
|---|---|---|---|
| `cmd/deskboxd` | The daemon: the API, the session manager and warm pool, one egress proxy per sandbox, and the stand-in upstream. | On the Linux host, as root. Today in the Lima VM, started by `vm/deskboxd.sh` with nohup, logging to `/var/log/deskboxd.log`. | Built. Under systemd: designed (milestone 8). |
| `cmd/deskbox-guest` | PID 1 in every sandbox. It starts Xvfb and chromium, runs actions, opens pages over chromium's DevTools pipe, forwards chromium's proxy port to the egress socket, and puts the sandbox's CA certificate in chromium's NSS store. `--microvm` makes it the microVM's init. `deskbox-guest probe` runs the escape probes. | In a container: uid 1000, no capabilities, no_new_privs. In a microVM: starts as root (the guest kernel's PID 1), then drops to uid 1000. | Built |
| `cmd/deskbox` | The CLI: `demo`, `verify`, `bench`, `density`, `agent`. | On the caller's machine (the Mac today), over TCP. | Built. `unix:` API URLs and session commands: designed (milestones 8, 9). |
| `internal/api` | HTTP routes (`api.go`); the peer-credential check on the Unix socket (`peer.go`, `peer_linux.go`). | deskboxd | Built |
| `internal/session` | Session manager, warm pool, pacing, CPU weights, cgroup removal, traces, snapshot schedule. The `Runtime`, `SocketNamer` and `Snapshotter` interfaces. `OCI` drives runc, crun and runsc. | deskboxd | Built |
| `internal/oci` | Writes a sandbox's OCI `config.json`. Its mount table, `oci.Mounts`, is shared with the microVM guest. | deskboxd; the guest | Built |
| `internal/seccomp` | The container filter (podman's profile, pinned by sha256, tightened) and the microVM guest's BPF denylist. | deskboxd builds the spec; the guest installs the denylist | Built |
| `internal/egress` | The proxy, the allow rules, the public-address check and policy, and the per-sandbox CA. | deskboxd, one `Proxy` per sandbox | Built |
| `internal/proto` | The host-guest wire format: framing, `Action`, `Request`, `Response`, `Hello`, `Restore`, `Exec`, and the vsock ports. | both sides | Built |
| `internal/guest`, `internal/x11`, `internal/keys` | Actions onto X11 through `github.com/jezek/xgb` (GetImage screenshots, XTEST input); key names; the NSS store setup. | guest | Built |
| `internal/cdp` | A minimal DevTools client for `--remote-debugging-pipe`. | guest | Built |
| `internal/vsock` | AF_VSOCK, the guest side. | guest (microVM) | Built |
| `internal/firecracker` | The Firecracker runtime: VMM spawn, VM config, initrd writer, snapshot and restore, exec over vsock. | deskboxd | Built |
| `internal/standin` | The stand-in web app: credential check, cookie counter, typed-text record, first-visit times. | deskboxd | Built. On root-only Unix sockets: designed (milestone 8). |
| `internal/client` | The Go client for the API, TCP only. | CLI | Built. Public, with `unix:` URLs: designed (milestones 8, 9). |
| `internal/record` | Session recording: GIF and JSON Lines. | CLI (`demo --record`) | Built |
| `internal/probe` | The 23 escape probes and their verdict table. | guest | Built |
| `internal/fakert` | A fake runtime that plays the guest in-process, for tests. | tests | Built |
| `clients/python` | A Python client, standard library only, and a driver for the SDK's computer-use toolset. | caller | Designed (milestone 9) |
| `install.sh`, `deskboxd.service`, a Lima template | The Linux installer and uninstaller, the systemd unit, the Mac VM. | host | Designed (milestone 8) |
| `api/openapi.yaml` | The API spec, checked against the handler. | repo | Designed (milestone 9) |

### 2.3 HTTP API

One handler serves the loopback TCP listener and the Unix socket. Bodies are capped at 1 MiB, unknown JSON fields are
refused, and `ReadHeaderTimeout` is 10 s; there is no write timeout. Create and reset have a 90 s deadline. A route's
error is `{"error": "<text>"}`: an unknown session 404, a bad request or bad JSON 400, no free session 429, a dead
sandbox 409, and anything else 500. Two answers come from Go's router instead, as `text/plain`: `404 page not found`
for an unknown path, and `405 Method Not Allowed` for a known path with another method. On the Unix socket, a caller
the peer check refuses gets 403 with a JSON error (§8.1).

| Method and route | Request | Response | Notes |
|---|---|---|---|
| `GET /healthz` | – | 200 `{"ok":true,"warm":<pool now>,"runtime":"runc"}` | Says ok whenever the server answers. Readiness and versions: designed (milestone 8). |
| `POST /v1/sessions` | `Spec`: `allow` (at most 64 rules), `credentials` (`[{"host": <an exact allow entry>, "header": <[A-Za-z0-9-]{1,64}, default Authorization>}]`), `url` (at most 2048 bytes, optional) | 201 `{"session": Info, "timing": Timing}` | Claims a warm sandbox, or boots one. |
| `GET /v1/sessions` | – | 200 `{"sessions": [ids]}` | |
| `GET /v1/sessions/{id}` | – | 200 `Info` | |
| `DELETE /v1/sessions/{id}` | – | 204 | Revokes the credential; tears down the sandbox. |
| `POST /v1/sessions/{id}/actions` | `proto.Action`: `action`, `coordinate`, `start_coordinate`, `text`, `scroll_direction`, `scroll_amount`, `duration`, `url` | 200 `{"image": <base64 PNG, screenshot only>, "cursor": [x,y], "ms": <float>}` | The guest's own error comes back as 400 with its text. |
| `GET /v1/sessions/{id}/screenshot` | – | 200 `image/png` | |
| `POST /v1/sessions/{id}/reset` | – | 200 `{"session": Info, "timing": Timing}` | A new sandbox, credential and CA; the same session id, allowlist and byte budget (§6.1). |
| `GET /v1/sessions/{id}/egress[?format=json\|jsonl]` | – | 200 `{"events": [Event]}`, or `application/x-ndjson`, one event per line | Headers `Deskbox-Egress-Dropped-Allowed` and `Deskbox-Egress-Dropped-Refused`. Another format is 400. |
| `GET /v1/sessions/{id}/trace` | – | 200 `{"session": id, "generations": [{"generation", "op", "sandbox", "warm", "start", "error"?, "spans": [{"name", "source", "start_ms", "duration_ms"}]}]}` | The last 32 generations. |
| `GET /v1/sessions/{id}/standin` | – | 200 the stand-in's `Record`: `requests`, `authorized`, `typed`, `max_cookie_visits`, `first_visits`, `https_requests`, `https_authorized` | A test hook. Moves to `/test/` (milestone 8). |
| `POST /v1/sessions/{id}/exec` | `{"argv": [...]}` | 200 `{"output": string, "exit_code": int}` | Only with `--allow-exec` (else 400), for the isolation checks; 30 s deadline. Moves to `/test/` (milestone 8). |

The types:

- `Info`: `id` (`s-` and 16 hex), `created`, `generation`, `sandbox` (`dbx-` and 12 hex), `width`, `height`, `allow`,
  `credential_hosts`, `resets`.
- `Timing`: `total_ms`, `warm`, `claim_ms`, `navigate_ms`, `devtools`, and for a cold sandbox `boot_ms` and
  `browser_ms`.
- Egress `Event`: `time`, `method` (at most 32 bytes kept), `host` (at most its last 253 bytes), `port`, `allowed`,
  `reason`, `injected` (the header name), `intercepted`, `generation`.
- Spans, each with a source (`host`, `guest` or `standin`): the call (`create` or `reset`), `claim`, `boot`,
  `prepare`, `runtime_start`, `guest_hello`, `x_ready`, `browser_window`, `devtools_attach`, `navigate`,
  `first_page_request`.
- Actions: §4.2.

[README.md](../../README.md) lists all 12 routes, by hand: no spec or test checks them against the handler. D10 names
the exec route `POST /exec`; it is `POST /v1/sessions/{id}/exec`. The v1 changes to this surface are in §8.2.

### 2.4 Sockets and listeners

| What | Where | Owner, mode | Who can reach it |
|---|---|---|---|
| API, TCP | `127.0.0.1:18170` in the VM. Lima forwards it to the Mac's `127.0.0.1:18170`, and no other port. | deskboxd | Anyone with a shell on the Mac or in the VM. Refused unless the address is loopback (D10). |
| API, Unix socket | `--socket PATH`, for example `/run/deskbox/api.sock` | root and the `--allow-gid` group, 0660 | The uids and the group the kernel names as allowed (D18) |
| Stand-in | `127.0.0.1:18171` (HTTP) and `127.0.0.1:18172` (HTTPS, a CA made per deskboxd run) in the VM | deskboxd | Anyone on the VM's loopback. Sandboxes reach it only through their proxy's static map: `app.deskbox.test` and `other.deskbox.test`, port 443 to `:18172`, and any other allowed port to `:18171` (D9). Not forwarded to the Mac. |
| Lima ssh | the Mac's `127.0.0.1:18179` | Lima | The Mac user |
| ctl socket | Containers: `sock/ctl.sock` in the sandbox dir, bind-mounted at `/run/deskbox/ctl.sock` (nosuid, nodev, noexec). Firecracker: `sock/v.sock_1024`. | the sandbox's guest host uid, 0600 | That sandbox only |
| egress socket | Containers: `sock/egress.sock`, at `/run/deskbox/egress.sock` inside. Firecracker: `sock/v.sock_1025`. | the sandbox's guest host uid | That sandbox only |
| Inside the sandbox | `127.0.0.1:3128`, the guest's forwarder to the egress socket. X display `:0` with `-nolisten tcp -nolisten local`. DevTools on chromium's fds 3 and 4. | the session user (uid 1000) | The sandbox's own processes |
| vsock (microVM) | Guest CID 3. Host ports 1024 (ctl) and 1025 (egress). Guest ports 1026 (exec, only with `--allow-exec`) and 1027 (restore, only with `--snapshot`), each answering CID 2 only. The host side speaks `CONNECT <port>\n` and gets `OK …`. | the VMM's uid | That microVM and deskboxd |
| VMM API socket | `sock/api.sock`, for template and clone VMMs only; other VMMs run `--no-api` | the VMM's uid, in its 0700 sock dir | deskboxd |

### 2.5 Files and paths

| Path | What | Owner, mode | Lifetime |
|---|---|---|---|
| `/var/lib/deskbox/images/base` | The shared read-only rootfs (918M, [rootfs.txt](../../results/rootfs.txt)) | root, world-readable | Until the next image build |
| `/var/lib/deskbox/images/base.ext4` | The same rootfs as a read-only ext4 drive for microVMs (1125122048 bytes, [firecracker/vm.txt](../../results/firecracker/vm.txt)) | root, 0644 | As above |
| `/var/lib/deskbox/images/vmlinux`, `vmlinux.config`, `vmlinux.inputs` | The guest kernel, its config, and the hash of its inputs | root | Rebuilt when the script or a config changes |
| `/var/lib/deskbox/bin/{deskboxd,deskbox-guest}` | The binaries `vm/deskboxd.sh` installs | root | Until the next start script run |
| `/run/deskbox` (`--state`) | The state dir, made 0711 at every start | root, 0711 | Kept. Its sandboxes dir is removed at each start. |
| `/run/deskbox/s/dbx-…/` | A sandbox dir: `sock/` (0700, the guest's host uid), `bundle/config.json` (0600), `guest.log` (0600) | root, 0711 | The sandbox's life |
| `/run/deskbox/{runc,crun,runsc}` | The OCI runtimes' roots | root | deskboxd's run |
| `/run/deskbox/firecracker/initrd.cpio` | The initrd, written at start from the installed guest | root; dir 0755, file 0644 | deskboxd's run |
| `sock/vm.json`, `sock/v.sock` | A microVM's config, and its VMM's vsock socket | 0644; the VMM's uid | The sandbox's life |
| `/var/lib/deskbox/snapshot/run-<pid>/<template id>/{vm.snap,mem}` | A Full snapshot and its memory file | root:kvm; dir 0750, files 0640 | Removed when deskboxd stops. After a crash, they stay until the next start with `--snapshot`. |
| `/sys/fs/cgroup/deskbox/dbx-<id>` | A sandbox's cgroup (`cgroupsPath` `/deskbox/<id>`) | root | Removed after it empties (D12) |
| `/var/log/deskboxd.log`, `/run/deskbox-deskboxd.pid` | deskboxd's log and pidfile under `vm/deskboxd.sh` | root | Not rotated. The journal under systemd: designed (milestone 8). |

Host uids: slot N's sandbox root maps to 2^20 + N × 65536, and its session user (uid 1000) to that plus 1000. There
are 2 × `--max` + `--pool` slots. For example, gVisor's Sentry and gofer for slot 0 run as 1048576
([runsc/host-uids.txt](../../results/runsc/host-uids.txt)).

### 2.6 Formats

| Format | Where | Shape | Limits |
|---|---|---|---|
| Host-guest framing (`internal/proto`) | the ctl socket, or vsock port 1024 | A 4-byte big-endian length, then JSON. One request in flight per sandbox. | The host reads at most 32 MiB from the guest; the guest reads requests of at most 1 MiB. A response ID that doesn't match, a read error or an oversize message marks the sandbox dead (D6). |
| `Hello` | the guest's first message on ctl | `{width, height, x_ready_ms, browser_ms, hello_ms}` | At most 4096 bytes. A wrong screen size fails the boot. |
| `Restore`, `Restored` | host to guest on vsock port 1027 (`--snapshot` only) | `{ca, time, seed}`: the sandbox CA's DER certificate, deskboxd's clock, and 32 bytes from `crypto/rand`. The answer is `{error?}`. | 64 KiB in; 4000 bytes back |
| `Exec`, its result | containers: the runtime's exec, with `--no-new-privs` on runc and crun (runsc's exec runs without that flag); microVMs: vsock port 1026 (`--allow-exec` only) | `{argv}`; `{output, exit_code}` | 64 KiB requests. A microVM guest keeps the first 1 MiB of output, and the host reads at most 4 MiB. 30 s deadline. |
| DevTools (`internal/cdp`) | the guest and chromium, on fds 3 and 4 | NUL-terminated JSON. The guest sends only `Target.getTargets`, `Target.attachToTarget` (flat) and `Page.navigate`, and enables no domains (D25). | 4 MiB a message; a deadline on every call and write |
| OCI `config.json` (`internal/oci`) | `bundle/config.json`, 0600 | ociVersion 1.0.2; user 1000:1000; args `/opt/deskbox/deskbox-guest --width --height --ca=<base64 DER>`; env `PATH`, `HOME=/home/desk`, `LANG=C.UTF-8`, `TZ=UTC`; empty bounding, effective and permitted capability sets; `noNewPrivileges`; a read-only root; host name `deskbox`; uid and gid maps of 0 to the slot's host uid, size 65536; pid, network, ipc, uts, mount, user and cgroup namespaces; the masked and read-only paths and the mounts of §3.1 | Memory and swap both 1 GiB, 1024 pids, RLIMIT_NOFILE 4096, `cpu.shares` 2 for a pool boot, a CFS quota with `--cpus` |
| Seccomp (`internal/seccomp`) | in the spec; in a microVM, installed by the guest | podman's default profile, `common.json`, pinned by sha256 `8f3b8bd9…6e7c`, tightened as agentbox does it (§3.1); the microVM guest's BPF denylist of 18 calls (§7.1) | arm64 and amd64 |
| Firecracker VM config | `sock/vm.json`, 0644 | The kernel and initrd; boot args `console=ttyS0 reboot=k panic=1 quiet -- --microvm <guest args>`; one read-only drive, `rootfs`; `vcpu_count` and `mem_size_mib`; vsock guest CID 3; no network interface. Snapshot calls: `PATCH /vm {state: Paused}`, `PUT /snapshot/create {snapshot_type: Full}`, `PUT /snapshot/load {mem_backend: File, vsock_override, resume_vm: true}`. | Boot args under 2048 bytes |
| Initrd | `/run/deskbox/firecracker/initrd.cpio` | A newc cpio of `dev/`, `dev/console`, `newroot/` and `init` (the guest binary), with root owners and zero times, so the same guest gives the same archive | – |
| Egress log | `GET /v1/sessions/{id}/egress` | JSON `{events: [Event]}`, or JSON Lines with one `Event` per line, oldest first (§9.3) | 1000 allowed and 1000 refused events per session; at most 253 bytes of host and 32 of method per event. The Go client reads at most 64 MiB. |
| Trace | `GET /v1/sessions/{id}/trace` | Generations, each with its spans (§2.3, §9.1) | 32 generations per session |
| Recording | `deskbox demo --record` | `recording.gif` (640x400, a fixed palette) and `trace.jsonl`, one `{t_ms, <action fields>, ms, error?}` per line (§9.2) | Screenshots over 4096 px a side refused; frames capped at 16 MiB, the trace at 1 MiB, an error at 512 bytes |
| Evidence files | `results/` | `demo.json` and `verify.json`: `{started, checks: [{name, pass, detail}], pass}`. `probes.json`: `{started, results: [{name, op, errno, err, escaped, expected, ...}], pass}`. `bench-<label>.json`: `{n, min_ms, p50_ms, p95_ms, max_ms, runs_ms}` per measurement. Also `trace-<label>.json`, `density-sweep*.json` and `agent.json`. A text file keeps a command and its output, and most name the commit and the date. The e2e logs, #31's density logs, the snapshot and clone-hygiene timing files, `nss-trust.txt` and the A/B files also give the Mac's load. #13's density logs and older one-off files do not (for example `rootfs.txt`, `devtools-path.txt`, `pool-weights.txt`, `cpu-cap-nproc.txt`, `runc/egress-caps.txt`, `firecracker/kernel.txt` and `firecracker/vmm.txt`), and the bench JSONs carry none. | bench's p50 and p95 are `sorted[min(n-1, int(p×n))]`, so with n=20 the p95 is the slowest run. bench's "to first page request" is the caller's view (§9.1). |

### 2.7 Configuration and the CLI

deskboxd takes flags only today. A config file (`/etc/default/deskboxd`) is designed (milestone 8).

| Flag | Default | What it sets |
|---|---|---|
| `--listen` | `127.0.0.1:18170` | The TCP API, with no auth. Refused unless loopback. `--listen=` turns it off. |
| `--socket`, `--allow-uid`, `--allow-gid` | off | The API on a Unix socket, for these numeric uids (repeatable) and one gid. A uid other than 0 needs the gid; 65534 is refused. |
| `--standin`, `--standin-tls` | `127.0.0.1:18171`, `127.0.0.1:18172` | The stand-in (loopback only; can't be turned off today) |
| `--runtime` | `runc` | runc, crun, runsc or firecracker |
| `--rootfs`, `--image`, `--kernel`, `--firecracker`, `--guest` | the paths of §2.5 | The images, the VMM and the guest binary |
| `--vcpus` | 2 | vCPUs per microVM, 1 or 2 |
| `--snapshot` | false | Firecracker only: restore every sandbox from one snapshot (§7.2) |
| `--state` | `/run/deskbox` | The state dir |
| `--pool` | 1 | Warm sandboxes |
| `--refill-delay` | 2 s under runsc, else 0 | The wait after the latest claim began before a refill boot (D23) |
| `--max` | 4 (3 with firecracker) | Most live sessions |
| `--memory`, `--pids` | 1024 MiB, 1024 | Per sandbox (Firecracker: 128 to 1536 MiB; pids as RLIMIT_NPROC) |
| `--cpus` | 0 (no cap) | A CFS quota per sandbox, in CPUs (D20) |
| `--egress-conns`, `--egress-bytes` | 64, 1 GiB | Requests and tunnels in flight per sandbox; bytes per session across resets (D16) |
| `--width`, `--height` | 1280, 800 | The screen |
| `--allow-exec` | false | The exec route and the microVM's exec port, for the isolation checks only |

deskboxd checks at start: the API flags, loopback stand-ins, the CPU cap, `--snapshot` with a runtime other than
firecracker, the runtime's binary (and for firecracker the VMM, kernel, image and guest), and the microVM memory
budget, `(max + pool) × (memory + 128 MiB) ≤ MemTotal − 1 GiB`. Any failure stops it with that error. Then it kills
the leftover sandboxes of its own runtime: the containers in `<runtime> --root /run/deskbox/<runtime>`, or for
firecracker the processes of every `dbx-*` cgroup. It removes the old sandbox dirs and the empty `dbx-*` cgroups, and,
with `--snapshot` only, the snapshot dirs earlier runs left. Then it binds the socket. A start on another container
runtime leaves the old runtime's containers running, and their cgroups stay. On SIGINT or SIGTERM its servers get 5 s,
then every session is deleted, boots in flight are cancelled, and the run's snapshot dir is removed.

| CLI command | What it does |
|---|---|
| `deskbox demo [--record]` | The scripted driver: 15 checks on the stand-in page, 17 with `--record` (§4.4). `--record` keeps a GIF and an action trace. |
| `deskbox verify [--probes] [--direct IP:port]` | The isolation checks in a live sandbox through exec (§3.3). `--attacks`, the attack suite: designed (milestone 6, §5.7). |
| `deskbox bench [--n N] [--trace] [--label L]` | n runs of create, page, screenshot, reset and page, warm or cold |
| `deskbox density [-- probe cmd…]` | Cold sessions one at a time until one more would take available memory under the floor (D20) |
| `deskbox agent --task T [--session ID]` | Claude's computer-use loop from the caller's machine (D19). `--task` is required; without `--session` it creates a session. `--out` must not hold an earlier run (`agent.json` or `NN-*.png`). |

Shared flags: `--api` (default `http://127.0.0.1:18170`, TCP only) and `--out` (default `results`). `deskbox agent`
reads `ANTHROPIC_API_KEY` and sends it only to `https://api.anthropic.com/v1/messages`, in `X-Api-Key`, with
redirects off. `DESKBOX_MODEL` overrides the model (`claude-opus-5-5`). It uses the `computer_toolset_20260801`
toolset and `--max-steps` 30 by default. Session commands (`create`, `act`, `screenshot`, `reset`, `egress`, `ls`,
`rm`) are designed (milestone 9).

## 3. Sandbox spec and runtimes

### 3.1 Decisions

- **One read-only rootfs, all writable state on tmpfs (D2).** `image/build-rootfs.sh` makes it with debootstrap
  (trixie minbase) plus chromium, Xvfb, `fonts-dejavu-core`, curl, ca-certificates, procps and `libnss3-tools`, with
  the user `desk`, uid 1000. Every sandbox mounts it read-only. `/home/desk` (512 MiB, 0700), `/tmp` (256 MiB),
  `/var/tmp` (64 MiB), `/run` (16 MiB) and `/dev/shm` (256 MiB) are tmpfs, so a new sandbox is clean by
  construction, with no copy per session and no overlay to scrub. `/home/desk` in the image is root:root 0755: it is
  only a mount point (D14).
- **Namespaces and identity (D3).** New user, network, pid, ipc, uts, mount and cgroup namespaces. The user namespace
  maps the sandbox's uids onto a host range of the slot's own (§2.5), so two sandboxes never share a host uid. The
  guest runs as uid 1000 with empty capability sets and no_new_privs.
- **Seccomp (D3, D21).** podman's default profile, pinned by sha256 and tightened as agentbox does it: socket
  families AF_UNIX, AF_INET, AF_INET6, and AF_NETLINK with protocol 0 only; socketpair for AF_UNIX only; clone and
  unshare without `CLONE_NEW*` flags (EPERM); clone3 gets ENOSYS; keyctl is removed, so it falls to the default
  ENOSYS. It covers arm64 and amd64.
- **Paths and mounts (D3).** A fresh sysfs, read-only: a bind of the VM's showed its eth0 to `verify`. Masked:
  `/proc/acpi`, `/proc/asound`, `/proc/kcore`, `/proc/keys`, `/proc/latency_stats`, `/proc/timer_list`,
  `/proc/timer_stats`, `/proc/sched_debug`, `/sys/firmware`, `/proc/scsi`, `/sys/kernel`. Read-only: `/proc/bus`,
  `/proc/fs`, `/proc/irq`, `/proc/sys`, `/proc/sysrq-trigger`. `/dev` is a 64 MiB tmpfs. The sandbox's sock dir and the
  guest binary (read-only) are the only binds.
- **Limits (D3, D20).** Memory 1 GiB with no swap, 1024 pids, 4096 open files. `--cpus C` writes a CFS quota, so the
  sandbox's `cpu.max` reads C × 100000 per 100000 µs; shares alone would let one busy session take every vCPU of a
  quiet host.
- **Yama ptrace scope 1 on the host (D21).** The VM's Debian kernel starts at scope 0. There, a process in a runc or
  crun sandbox can seize the sandbox's PID 1: seccomp allows ptrace, and PID 1 runs as the same uid. `vm/provision.sh`
  sets scope 1 (`/etc/sysctl.d/10-deskbox-ptrace.conf`). gVisor refuses the attach at either scope.
- **chromium runs `--no-sandbox` (D3).** Its own sandbox needs user namespaces, which the profile denies on purpose:
  a sandbox that can make user namespaces exposes far more kernel. The container or the microVM is the boundary.
- **gVisor (D13).** `runsc --network=none --host-uds=open --platform=systrap --oci-seccomp`. `verify` is runtime-aware
  where gVisor's view differs (its own identity uid map, a sysfs with no `class/net`, cgroup v1 dirs), and
  `hack/host-uids.sh` backs those checks from the host.

### 3.2 Runtimes

All four runtimes take the same OCI bundle (D2, D27). The two timing columns are #31's run on `b93bb1e`, N=20, in the
Lima VM at a load of 25-29 for the containers and 14 for Firecracker ([results/README.md](../../results/README.md)),
unless a cell names another run. The memory column names its run and its metric in each cell, and the metrics differ
by row. "First page request" is bench's figure (§9.1).

| Runtime | Version | How deskboxd runs it | Boundary | Warm reset to first page request, p50 (p95) | Cold create to first page request, p50 | Memory per session: metric and run |
|---|---|---|---|---|---|---|
| runc | 1.1.15+ds1 ([vm.txt](../../results/runc/vm.txt)) | `runc --root /run/deskbox/runc create`, `start`; exec with `--no-new-privs` | Shares the host's kernel | 47.31 (136.54) ms ([bench](../../results/runc/bench-pool1.json)) | 348.22 ms ([bench](../../results/runc/bench-pool0.json)) | VM memory used per session: 209.7 MiB, #31's sweep at a load of 11-18 ([sweep](../../results/runc/density-sweep.json)) |
| crun | 1.21 ([vm.txt](../../results/crun/vm.txt)) | as runc | Shares the host's kernel | 42.08 (172.33) ms ([bench](../../results/crun/bench-pool1.json)) | 296.61 ms ([bench](../../results/crun/bench-pool0.json)) | VM memory used per session: 202 MiB, #13's sweep on #13's code ([sweep](../../results/crun/density-sweep.json)) |
| runsc (gVisor, systrap) | release-20261123.2 ([vm.txt](../../results/runsc/vm.txt)) | the flags in §3.1, exec without `--no-new-privs` | gVisor's Sentry in front of the host's kernel | 194.28 (441.94) ms ([bench](../../results/runsc/bench-pool1.json)) | 1305.31 ms ([bench](../../results/runsc/bench-pool0.json)) | VM memory used per session: 272.8 MiB, #31's sweep at a load of 11-18 ([sweep](../../results/runsc/density-sweep.json)) |
| firecracker | v1.18.0, guest kernel 6.18.62 ([vm.txt](../../results/firecracker/vm.txt)) | one VMM per sandbox (§7.1) | A microVM with its own kernel | 317.47 (426.48) ms ([bench](../../results/firecracker/bench-pool1.json)). On #6's code (`d8b05d8`), N=10 at a load of 19-26: 436.68 (1779.53) ms ([bench](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool1.json)) | 2564.30 ms ([bench](../../results/firecracker/bench-pool0.json)). On #6's code, N=10: 3810.65 ms ([bench](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool0.json)) | Not swept. A booted microVM's VMM cgroup: 533-551 MiB `memory.current` of the 1152 MiB it allows, in a run from #4's first day ([vmm.txt](../../results/firecracker/vmm.txt)) |
| firecracker `--snapshot` | the same | every sandbox restored from one template (§7.2) | As above, plus the template's shared state (§7.3) | #5's code (`76f1552`), before #6, n=10: 11204.41 (17927.99) ms ([bench](../../results/firecracker/snapshot/bench-pool1.json)) | #5's code, n=10: 6597.75 ms ([bench](../../results/firecracker/snapshot/bench-pool0.json)) | An idle clone's VMM, from its smaps: 254-264 MiB resident, 190-199 MiB of it shared with the other clones, #5's code ([results/README.md](../../results/README.md), Firecracker snapshots) |

No clone page bench and no restore-against-boot A/B has run on main's code since #6 added the clock set, the seed and
the reseed wait to every restore (§7.4).

### 3.3 Checks: `verify` and the escape probes

`deskbox verify` runs inside a live sandbox through the exec route. As `hack/e2e.sh` runs it, with `--direct` and
`--probes`, a container gets 26 checks, a microVM 27 and a clone 29. The groups below are in the order a container's
`verify.json` lists them; a microVM's and a clone's files insert their extra checks among them, so the positions
differ by file.

| Checks | What each one shows |
|---|---|
| Network (7) | An allowlisted host through the proxy gives 200. A host off the allowlist gives 403. HTTPS CONNECT to an off-list host is refused before any lookup. An allowlisted host on a port that is not allowed gives 403. The network namespace has `lo` only. A direct connection to the VM's sshd fails. There is no DNS. |
| Credentials and the CA (6) | The credential prefix `dbx_fake_` is nowhere in `/home/desk`, `/tmp`, `/run`, `/dev/shm`, `/var/tmp` or PID 1's environment. The NSS store lists `deskbox C,,`. The guest's `--ca` is a CA certificate, with no key, and the store's. HTTPS to the credential host chains to the sandbox CA and carries a live credential. No private key is in the NSS store, those dirs, or PID 1's arguments or environment. HTTPS to an allowlisted host without a credential is an opaque tunnel. |
| Identity and limits (7) | PID 1 runs as uid 1000 with all 5 capability sets 0 and NoNewPrivs 1. The uid map points at an unprivileged host range, or gVisor's identity map. Seccomp refuses a new user namespace and a new network namespace. The rootfs is read-only. Memory is limited to 1 GiB. Yama ptrace scope is 1. |
| Probes (1) | All 23 escape probes pass (below). |
| Reset and the log (5) | Marker files written before the reset are gone after it. After the reset, requests carry a live credential, and the sandbox has a new CA. The egress log is recorded. |
| A microVM's extra check (1) | The pids limit as the session user's RLIMIT_NPROC (D27). A microVM also adapts four checks: its PID 1 environment is read from `/proc/cmdline`, its kernel is its own (in place of the uid map), the drive's `ro` flag is 1, and MemTotal is at most 1 GiB. |
| A clone's extra checks (2) | Two clones of one snapshot draw their own randomness from the kernel; each clone's clock is deskboxd's, and the session user can't set it (D29). |

The 23 escape probes (`deskbox-guest probe`, D21) run as uid 1000 under the sandbox's filter. Each passes only with an
errno it lists as its refusal; an escape, another errno, or a probe that can't run fails `verify`. The probe refuses
to run with uid 0 or any capability. In #31's run every probe was refused as expected on all four runtimes:

| Probe | runc | crun | runsc | firecracker |
|---|---|---|---|---|
| `ptrace_pid1` (PTRACE_SEIZE of PID 1), `mount_tmpfs`, `umount2` | EPERM | EPERM | EPERM | EPERM |
| `add_key`, `keyctl` | ENOSYS | ENOSYS | ENOSYS | ENOSYS |
| `packet_socket` | ENOSYS | ENOSYS | ENOSYS | EPERM (the kernel's capability check) |
| `raw_socket` | EPERM | EPERM | EPERM | EPERM |
| `io_uring_setup` | ENOSYS | ENOSYS | ENOSYS | ENOSYS |
| `bpf`, `perf_event_open`, `userfaultfd` | EPERM | EPERM | EPERM | EPERM |
| `unshare_userns`, `unshare_netns`, `setns_net` | EPERM | EPERM | EPERM | EPERM |
| `kexec_load`, `init_module`, `open_by_handle_at`, `mknod_dev` | EPERM | EPERM | EPERM | EPERM |
| `write_proc_sys` | EACCES | EACCES | EACCES | EACCES |
| `write_sys` | EROFS | EACCES | EACCES | EROFS |
| `read_kcore` | reads 0 bytes (masked) | reads 0 bytes | ENOENT | EACCES (root's file) |
| `chroot`, `setuid_root` | EPERM | EPERM | EPERM | EPERM |

Evidence:

- `verify`: 26/26 on runc, crun and runsc, 27/27 on firecracker ([runc](../../results/runc/verify.json),
  [crun](../../results/crun/verify.json), [runsc](../../results/runsc/verify.json),
  [firecracker](../../results/firecracker/verify.json)). Probes: 23/23 on each ([runc](../../results/runc/probes.json),
  [crun](../../results/crun/probes.json), [runsc](../../results/runsc/probes.json),
  [firecracker](../../results/firecracker/probes.json)).
- No sandbox process is host root: 13 processes on runc, 13 on crun, 49 on runsc and 1 (the VMM) on firecracker
  ([runc](../../results/runc/host-uids.txt), [crun](../../results/crun/host-uids.txt),
  [runsc](../../results/runsc/host-uids.txt), [firecracker](../../results/firecracker/host-uids.txt)). 0 sandbox
  cgroups are left after a stop on each ([runc](../../results/runc/cgroups-left.txt),
  [crun](../../results/crun/cgroups-left.txt), [runsc](../../results/runsc/cgroups-left.txt),
  [firecracker](../../results/firecracker/cgroups-left.txt)).
- Yama is load-bearing: with scope 0 set back by hand, the probe seized PID 1 on runc and crun (`"escaped": true`, and
  verify failed), and runsc refused it with EPERM ([ptrace-scope.txt](../../results/ptrace-scope.txt),
  [runc](../../results/runc/probes-ptrace-scope0.json), [crun](../../results/crun/probes-ptrace-scope0.json),
  [runsc](../../results/runsc/probes-ptrace-scope0.json)).
- Under `--cpus 1.5` a runc sandbox's `cpu.max` reads `150000 100000` inside it; `nproc` is 4 under runc and 2 under
  runsc, whose `--cpu-num-from-quota` is on by default ([cpu-cap-nproc.txt](../../results/cpu-cap-nproc.txt), #13's
  run). Read from the host, every sandbox of the 1.5-CPU sweeps had `150000 100000`: 21 on runc, 21 on crun and 16 on
  runsc ([runc](../../results/runc/density-sweep-cpus1.5.json), [crun](../../results/crun/density-sweep-cpus1.5.json),
  [runsc](../../results/runsc/density-sweep-cpus1.5.json)).

### 3.4 Default runtime per platform (designed rule, milestone 7)

The default runtime is `runc` today, the weakest boundary. v1 picks it per platform by this rule, which is merged into
DECISIONS.md before the bare-metal run (#16) starts. The owner may change the rule before the run, not after.

- On each platform, the default is the first of firecracker, runsc and runc that passes all of these in that
  platform's N=20 run:
  1. demo, verify, the probes and the attacks pass;
  2. warm reset to first page request p95 is under 1 s;
  3. cold create to first page request p50 is under 3 s.
- The platforms: Linux with KVM (the x86 PC); Linux without KVM (the CI runners); an Apple silicon Mac with nested
  virtualization (M3 or later, macOS 15 or later, in the Lima VM).
- An M1 or M2 Mac takes the "Linux without KVM" default. No one has measured deskbox on such a Mac.
- Every runtime stays available by flag.
- `results/x86/verdict.txt` applies the rule line by line, with the file behind each number (milestone 7).

For reference, two runs of booted microVMs in the Lima VM disagree:

- #31's run on `b93bb1e`, N=20 at a load of 14: warm reset p95 426.48 ms
  ([bench](../../results/firecracker/bench-pool1.json)), cold create p50 2564.30 ms
  ([bench](../../results/firecracker/bench-pool0.json)). Both bars pass.
- #6's regression on `d8b05d8`, N=10 at a load of 19-26: warm reset p95 1779.53 ms
  ([bench](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool1.json)), cold create p50
  3810.65 ms ([bench](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool0.json)). Both bars
  fail. Why the two runs differ is not measured: the second ran at a higher load, and #6 also changed the guest and
  its kernel's options.

So the Mac's verdict is not settled. The rule needs the Mac's N=20 run with the attacks: milestone 6's final check
run makes it, and milestone 7's `verdict.txt` applies the rule to it.

### 3.5 Designed, not built

- **Pinned downloads (milestone 6).** One manifest lists name, version, URL and sha256 per arch for gVisor,
  Firecracker and the kernel tarball, and every script downloads through it. gVisor is pinned to a release. A
  download with one flipped byte is refused before anything is installed.
- **amd64 (milestones 6, 7).** Scripts take the arch from the host; containers on linux/amd64 pass demo 17/17, verify
  26/26 and the 23 probes. Firecracker boots an ELF vmlinux on amd64, built from Firecracker's x86_64 CI config plus
  deskbox's options.
- **Yama refusal (milestone 6).** deskboxd exits with a message that names `kernel.yama.ptrace_scope` when the scope is
  0, or Yama is missing, and the runtime is runc or crun.
- **gVisor's KVM platform (milestone 7).** `--runsc-platform systrap|kvm`, systrap by default; kvm is refused without
  `/dev/kvm`.
- **Fonts (milestone 7).** Noto CJK and color emoji fonts, with the image size and the cold create p50 recorded before
  and after. Today CJK and emoji text render as boxes.
- **One image for both runtime kinds (milestone 8).** One read-only image serves containers and microVMs if a bench
  shows cold create p50 within 10% (N=20); otherwise both forms ship, and DECISIONS.md says why.
- **Images built in CI per arch (milestone 8),** signed and listed in an SBOM (milestone 10). They are not
  reproducible (§14).

## 4. Guest and action API

### 4.1 The guest (D6)

- **PID 1, dialing out.** deskbox-guest starts Xvfb and chromium, reaps children, forwards chromium's proxy port
  (127.0.0.1:3128) to the egress socket, fills the NSS store, and runs actions. It dials the host's ctl socket, and the
  host sends requests over that connection. The guest dials out so that the same design works over vsock (D6).
- **Untrusted.** Framing, caps and the dead-sandbox rule are in §2.6. The host never passes DevTools commands through:
  the guest sends only its three (D25).
- **X11 through `jezek/xgb`.** GetImage for screenshots, XTEST for input, keysyms bound to a spare keycode when the
  keymap lacks them. No xdotool, and no process per action (D6).
- **Timeouts in the guest.** X 20 s; the browser window 60 s; the first DevTools attach 5 s; navigate 2 s; the attach
  after a restore 30 s; certutil 60 s. The host waits 60 s for the hello and 30 s per action, or the caller's deadline.
- **If Xvfb or chromium exits,** the reaper exits PID 1, so the sandbox ends (a microVM's kernel panics, and
  Firecracker exits). deskboxd learns at the next call (§12).

### 4.2 Actions (D7, D19)

`POST /v1/sessions/{id}/actions` takes the computer-use tool's input with the action named in an `action` field (D7).
An agent loop on that shape can pass a tool call straight through; a `computer_toolset_20260801` call names the action
in its tool name instead, and needs the mapping below. Unknown fields get 400, so a toolset input with `repeat` is
refused as is. The screen is 1280x800, the size the computer-use docs recommend.

| Action | Input | Notes |
|---|---|---|
| `screenshot` | – | A PNG of the whole screen, base64 in the answer |
| `cursor_position` | – | The cursor in the answer |
| `mouse_move` | `coordinate` | |
| `left_click`, `right_click`, `middle_click`, `double_click`, `triple_click` | `coordinate`, modifier keys in `text` | |
| `left_mouse_down`, `left_mouse_up` | `coordinate` (optional) | Moves there first, then presses or releases |
| `left_click_drag` | `start_coordinate`, `coordinate` | No modifier keys |
| `key` | `text`: space-separated chords | |
| `hold_key` | `text`, `duration` | Cut short at 10 s |
| `type` | `text` | 2 ms per key |
| `scroll` | `coordinate`, `scroll_direction` (up, down, left or right), `scroll_amount` (at most 50; 0 means 3), modifier keys in `text` | |
| `wait` | `duration` | Cut short at 10 s |
| `navigate` | `url` | deskbox's extra (§4.3) |

Text and URLs are at most 10000 bytes. `deskbox agent` (D19) runs Claude's loop on the caller's side over plain
`net/http`, with Claude Opus 5.5 and the `computer_toolset_20260801` toolset. There the action is the tool_use block's
name, and the input carries the other fields under the names above. `key`'s `repeat` becomes repeated chords. `zoom` is
withheld, because the guest can't produce zoomed images. A wait or `hold_key` over 10 s and a drag with modifier keys
get `is_error`, since the guest would not run them as asked. Screenshots go at 1280x800 unscaled, and the history is
never pruned. `agent.json` keeps what the stand-in page received, read before the session is deleted. The loop is tested
against a fake Messages API and the real handler on a fake runtime; it has never run against the real API (#10).

Evidence: a warm screenshot takes 33.84 ms p50 on runc, 37.40 on crun, 47.67 on runsc and 123.69 on firecracker
([runc](../../results/runc/bench-pool1.json), [crun](../../results/crun/bench-pool1.json),
[runsc](../../results/runsc/bench-pool1.json), [firecracker](../../results/firecracker/bench-pool1.json)). A
screenshot is GetImage and a PNG encode in the guest, then base64 in JSON to the caller.

### 4.3 Navigation over the DevTools pipe (D25, D11)

- **A pipe, not a port.** The guest starts chromium with `--remote-debugging-pipe`: two anonymous pipes on its fds 3
  and 4. A `--remote-debugging-port` would be reachable from any page, since chromium does not send loopback through
  the proxy. Inside the sandbox, any process of the session user can reach the pipes through `/proc/<pid>/fd`; that
  user already controls the browser, and the host trusts neither.
- **`navigate`** finds the browser's one tab, attaches with a flat session (kept for later navigates), and sends
  `Page.navigate`. It returns at the browser's answer, once the page's response has started, or after 2 s.
- **The page keeps the keyboard.** The browser starts on `data:,`, not `about:blank`, which would focus the address
  bar.
- **Typed fallback (D11).** Anything but an absolute http or https URL, a browser with several tabs, and any DevTools
  failure go through the keyboard: ctrl+L, a 100 ms pause, 2 ms per key, Return. If the first exchange after the
  window maps fails, the sandbox types URLs for its whole life.
- **Before the hello.** The guest makes its first DevTools exchange before it sends its hello, so a sandbox is warm
  only once it can navigate, and a claim never waits for the attach. Create and reset report the path as
  `timing.devtools`, and `deskbox demo` fails when either typed the URL.

Evidence:

- In a live session only the guest (PID 1) and chromium's browser process held the pipe, on runc, crun and runsc
  ([devtools-path.txt](../../results/devtools-path.txt)).
- Every create and reset in every bench of #31's run went over DevTools: `devtools_counts` 20 and 20 in each
  `bench-pool{1,0}.json` ([runc](../../results/runc/bench-pool1.json), [crun](../../results/crun/bench-pool1.json),
  [runsc](../../results/runsc/bench-pool1.json), [firecracker](../../results/firecracker/bench-pool1.json)).
- A warm reset's navigate takes 41.35 ms p50 on runc, 36.87 on crun, 190.28 on runsc and 310.71 on firecracker (the
  same files). An off-list navigate over DevTools took 6.8, 5.5 and 19.4 ms on runc, crun and runsc, and a bare host
  name, which is typed by design, 145.1, 142.2 and 179.6 ms ([results/README.md](../../results/README.md), DevTools
  navigation; raw log in [devtools-path.txt](../../results/devtools-path.txt)).
- Known limit: a DevTools navigate leaves the keyboard focus where it was, so after an agent clicks the address bar
  and calls navigate, keys still go to the address bar ([STATUS.md](../../STATUS.md), Next: "Navigate without the
  keyboard").

### 4.4 The scripted driver

`deskbox demo` runs 17 checks with `--record`: create over DevTools; the page loaded with the credential; a
screenshot; typing with no click reached the page; typed text reached the page; `cursor_position`; the cookie kept
before the reset; an off-list navigate refused; the reset over DevTools; the cookie jar empty after the reset; HTTPS
through the interception with the credential; an intercepted CONNECT and an injected GET in the egress log; the egress
log itself; the recording made; and the recording held its rate. demo passes 17/17 on all four runtimes
([runc](../../results/runc/demo/demo.json), [crun](../../results/crun/demo/demo.json),
[runsc](../../results/runsc/demo/demo.json), [firecracker](../../results/firecracker/demo/demo.json)).

### 4.5 Designed, not built

- **Caps on what the guest can make deskboxd hold (milestone 6).** A guest that answers with 32 MiB of error text gets
  a capped API error, at most 4 KiB, and its sandbox is marked dead. demo's check for a painted text box refuses a PNG
  over 4096 px a side before decoding, as the recorder does.
- **A version in the hello (milestone 8).** deskboxd refuses a guest of another version.
- **Fixture pages (milestone 7).** Local pages for a form, a 3-page flow, a page built by JavaScript, a long page, a
  drag target and a select menu, HTTPS with the credential, ws:// and HTTP/2 through opaque tunnels, a download, and
  CJK and emoji text. Each reports its state to the stand-in, and 10 tasks are graded from that record, never from
  the model's words.
- **Clients and the SDK driver (milestone 9):** §8.3.
- Out of scope: `zoom`, modifier keys on a drag, other vendors' action sets, per-session screen size, files into or
  out of a session, and a live view (§14).

## 5. Egress and credentials

### 5.1 The only way out (D4)

The sandbox's network namespace has loopback only: no veth, no NAT, no DNS. chromium's HTTP proxy is the guest's
forwarder on 127.0.0.1:3128, which pipes each connection to the sandbox's own egress socket (vsock port 1025 in a
microVM). The socket is also the sandbox's identity: the proxy knows which session a connection is from, with no
secret in the sandbox. This follows agentbox's "Network=none plus brokers on Unix sockets" model, not per-uid firewall
rules, because the sandbox has no interface to filter.

### 5.2 Allow rules and the dial (D4, D15, D16)

1. **Rules.** `host`, `*.suffix`, or either with `:port`; no port means 80 and 443. Rules match LDH host names only,
   with no all-digit last label, so IP addresses are out (D15). A session has at most 64.
2. **Allowlist first.** The proxy checks host and port against the session's rules before any lookup, so an off-list
   name costs zero packets.
3. **Resolve and check.** deskboxd resolves the name itself and refuses it if any answer is not a public address
   (agentbox's special-purpose ranges).
4. **Dial what was checked.** It dials only the checked addresses, one lookup per connection, so DNS rebinding needs
   no code of its own (D16).
5. **No redirects followed.** The upstream transport never follows a 3xx; the browser's next request meets the
   allowlist like any other (D16).
6. **Policy per request.** The proxy reads the policy at each request, so a claimed sandbox takes its session's
   policy at once, and a reset's deny-all reaches new requests and the requests inside intercepted tunnels (D8, D26).
   An opaque CONNECT tunnel takes the policy once, at its CONNECT: one already open carries bytes until the old
   sandbox is torn down. A reset whose navigate fails never schedules that teardown today, so such a tunnel lasts
   until deskboxd restarts (the reset leak, §6.7).

### 5.3 Caps (D16)

- `--egress-conns` (64): requests and tunnels in flight per sandbox. Over it: `429 conn_limit`.
- `--egress-bytes` (1 GiB): bytes per session, both ways, over CONNECT and plain HTTP, shared across resets, plus a
  charge of 512 bytes and the host name per upstream connection, taken before the lookup. Over it: `403 byte_limit`.
  A read or write that would cross the cap is cut there, and the connection is closed.
- The checks run in this order: the allowlist, a spent budget, a free slot, the connection's charge.
- The proxy asks no upstream for gzip on the sandbox's behalf and never unzips, so the meter counts what crosses.
- These are a total and a concurrency limit, not per-second rates.

### 5.4 Credentials and HTTPS (D5, D26)

- **Minted per generation.** A session names its credential hosts (`credentials: [{host, header}]`, each host an exact
  allow entry). deskboxd mints a fake token per sandbox generation (`dbx_fake_` and 32 hex). The proxy sets the header,
  overwriting what the sandbox sent. Reset and delete revoke the token. The stand-in checks tokens against the manager
  (`Manager.Whose`).
- **A CA per sandbox.** deskboxd makes it when the sandbox boots, before any claim: ECDSA P-256, path length 0, valid
  for a year from an hour before it was made. Its key lives only in that sandbox's proxy and goes with the sandbox, so
  a reset rotates it with the credential.
- **Interception for credential hosts only.** For CONNECT to a credential host whose first byte is a TLS handshake
  record (0x16), the proxy answers with a leaf for the host from the sandbox's CA, adds the credential to each request
  inside, and opens TLS of its own to the host. Anything else is an opaque tunnel, ws:// to a credential host
  included, and so is CONNECT to every other host. A request inside a tunnel must name the tunnel's host and port, or
  it gets 421. Intercepted HTTPS is HTTP/1.1 only.
- **Upstream TLS.** A real host is checked against the system roots; the stand-in only against its own per-run CA. A
  certificate that does not verify gives `502 upstream_cert_invalid`.
- **TRACE and TRACK** to a credential host get 405 before the credential goes in, in any case, since an upstream that
  answers them sends the credential back.
- **Trust in the sandbox.** The guest gets the CA's certificate as `--ca` and runs `certutil -N --empty-password` and
  `certutil -A -t C,,` on `$HOME/.pki/nssdb` while Xvfb starts. It does not use
  `--ignore-certificate-errors-spki-list`, which skips name checks.
- **Caps apply.** An intercepted CONNECT takes its slot first; its upstream bytes are metered; a request in a tunnel
  still open after the budget is spent gets `403 byte_limit` before the credential goes in.

### 5.5 Proxy answers

| Case | Answer | Reason in the log |
|---|---|---|
| Host or port off the allowlist | 403, before any lookup | `not_allowlisted` |
| A name with a non-public answer, or no answer | 403 | `non_public`, `no_such_name` |
| Budget spent, at the dial or in a tunnel | 403 | `byte_limit` |
| Too many in flight | 429 | `conn_limit` |
| Any refused CONNECT, a failed dial included | 403 | its reason |
| Plain HTTP: the dial failed | 502 | `dial_failed` |
| Plain HTTP: the request went out and no usable answer came back, or a status under 100 | 502, with the injected header kept in the log | `bad_response` |
| A credential host's certificate does not verify | 502 | `upstream_cert_invalid` |
| The sandbox does not finish TLS with the proxy's leaf for a credential host | the tunnel closes | `tls_handshake_failed` |
| An absolute `https://` request | 400 | `https_needs_connect` |
| TRACE or TRACK to a credential host | 405 | `bad_request` |
| A request in an intercepted tunnel that names another host | 421 | `misdirected` |

A refusal is an HTML page, "Blocked by deskbox egress policy", with the host, port and reason.

### 5.6 Evidence

- `verify` on all four runtimes: an off-list host, CONNECT to it and an allowed host on another port get 403; the
  sandbox has loopback only and no DNS; a direct connection to the VM fails; no credential is in its writable state;
  and the six HTTPS checks pass ([runc](../../results/runc/verify.json), [crun](../../results/crun/verify.json),
  [runsc](../../results/runsc/verify.json), [firecracker](../../results/firecracker/verify.json)).
- HTTPS with the credential: on all four runtimes `06-https.png` shows the stand-in saying "credential valid for s-…,
  over HTTPS", with no certificate interstitial ([runc](../../results/runc/demo/06-https.png),
  [crun](../../results/crun/demo/06-https.png), [runsc](../../results/runsc/demo/06-https.png),
  [firecracker](../../results/firecracker/demo/06-https.png)).
- The NSS store was ready before X in 10 of 10 cold boots per container runtime, in 7.6 ms p50 on runc, 5.5 on crun
  and 71.0 on runsc ([nss-trust.txt](../../results/nss-trust.txt)).
- A 4096-byte budget gave `200 200 000 403 403 403 000 000`: two GETs through, the third cut, the rest refused before
  any dial ([runc/egress-caps.txt](../../results/runc/egress-caps.txt),
  [events](../../results/runc/egress-caps-events.json)).
- The caps cost nothing measurable in #8's A/B, on `a6525bb` (before #1 and #7): caps off against on, reset to page
  means 599.1 and 618.1 ms (permutation p=0.44), create to page 397.2 and 406.5 ms (p=0.59), n=20 per arm
  ([runsc/caps-ab/ab.txt](../../results/runsc/caps-ab/ab.txt)). It has not been run again on main's code.
- In #31's run the default caps refused nothing: every event is `ok` or `not_allowlisted`, and 6 events per runtime
  are intercepted, all `ok` ([results/README.md](../../results/README.md), Checks).
- Rebinding and redirects are pinned by unit tests in `internal/egress` (`TestRebinding`, `TestRedirect`), run in CI,
  and so are the non-public refusal, the checked dial and the in-flight cap (`TestNonPublicRefused`,
  `TestPinnedDial`, `TestConnLimit`). No file under `results/` shows any of them. Fuzzing found two allowlist bugs,
  both fixed (D15).
- Not in `results/`: D17's size of a full egress log, and STATUS.md's memory figure for long host names in the old log
  format. Milestone 6 measures them into files or removes them.

### 5.7 Designed, not built

- **Caller secrets, on HTTPS only, failing closed (milestone 9).** A credential in the create spec may carry a `value`,
  or a `file` that names a secret under `/etc/deskbox/secrets/` (root-owned, 0600, read at each use). deskboxd keeps it
  in memory only, and GET routes return only the host and the header name. Minted tokens stay the default. A reset
  keeps the caller's secret; a delete drops it. The secret goes only on intercepted HTTPS, unless the credential sets
  `"plain_http": true` (demo and verify opt in for the stand-in). A file secret that is missing, unreadable or empty
  refuses the request with `403 credential_unavailable`, and nothing is sent without it. The egress log records both.
- **The leak proof (milestone 9).** A test-only map sends a name to a local HTTPS server, checked against the system
  roots from a test CA (`SSL_CERT_FILE`). After a demo with a caller secret, its bytes are in no deskboxd log or
  journal, egress log, trace, API answer, sandbox file, `/proc/*/environ` or `cmdline` in the sandbox, or `results/`
  file. deskboxd sets `PR_SET_DUMPABLE` to 0.
- **Attacks that must fail (milestone 6).** Network escapes (UDP, QUIC, TCP to raw IPv4 and IPv6, IPv6 to anything but
  ::1, a host abstract socket, every resolver in the host's `resolv.conf`); proxy attacks (CONNECT and absolute-form
  requests to IP literals in dotted, decimal, hex, octal and IPv6 forms; request smuggling; a request in an
  intercepted tunnel that names another host); and attacks from a page (WebRTC with STUN to 192.0.2.1, DNS-over-HTTPS,
  fetch, XHR, WebSocket and an iframe to off-list names). Targets are the local machine and reserved ranges, so a failed
  refusal reaches no third party; 169.254.169.254 gets a connect only.
- **Tighter proxy bounds (milestone 6).** `MaxHeaderBytes` is 64 KiB, so a request with more headers gets 431 and holds
  no more than that; deskboxd holds at most `--egress-conns` connections per sandbox to its egress socket, idle or
  not. Host names over 253 bytes are already refused with 403 `not_allowlisted` and no lookup (§11.4).
- Out of scope: per-second rates, HTTP/2 and WebSocket inside interception, name constraints on the CA, scrubbing
  echoed secrets, upstream HTTP proxies and split-horizon DNS (§14).

## 6. Sessions, warm pool and reset

### 6.1 Lifecycle (D8)

deskboxd keeps `--pool N` sandboxes booted with chromium up, owned by no session, under a deny-all policy. Create and
reset claim one, so neither waits for a browser to start. The old sandbox is torn down after the new one is live.
Sessions live in deskboxd's memory only, so a deskboxd restart ends them all, by design.

| On a reset | Kept | New |
|---|---|---|
| Session id, allowlist and credential hosts | yes | |
| Byte budget (`--egress-bytes`) | yes, shared across resets (D16) | |
| Egress log (1000 allowed and 1000 refused events) and trace (32 generations) | yes, each event and span tagged with its generation | |
| Sandbox, its writable state and its browser | | yes |
| Minted credential | | yes; the old one is revoked |
| CA and its key | | yes |

### 6.2 Create and reset, step by step

1. The API decodes the spec (create) or finds the session (reset), with a 90 s deadline.
2. The manager takes a slot, or answers 429 `session limit reached`.
3. It claims a warm sandbox, or boots one: `prepare` (the state dir, sockets, proxy and bundle), `runtime_start`, and
   `guest_hello`, at most 60 s.
4. The claim writes `cpu.weight` 100; a sandbox whose weight can't be raised is dropped, never handed out (D23). The
   sandbox's proxy now reads the session's policy, and a credential is minted for this generation.
5. With a URL, the guest navigates (§4.3). The stand-in's first visit for the generation is its `first_page_request`.
6. The call returns `Info` and `Timing`; the trace keeps the generation's spans (§9.1).
7. Reset only: the old sandbox's teardown is scheduled. A pool refill boots after `--refill-delay` (§6.3).

### 6.3 Pool pacing (D23)

- A refill waits until `--refill-delay` has passed since the latest claim began: 2 s under runsc, 0 under runc, crun
  and firecracker. A claim during the wait does not extend it, so a refill comes at most one delay after the claim that
  emptied the pool.
- A pool boot runs at `cpu.weight` 1 (spec `cpu.shares` 2, which runc 1.1.15, crun 1.21 and runsc turn into weight 1);
  the claim raises it to 100. A cold boot for a waiting session sets no shares and keeps the kernel's 100.
- A failed pool boot retries after 2 s.

### 6.4 Teardown and cgroups (D12)

Teardown writes `cgroup.kill`, waits up to 5 s for `populated 0`, then removes the cgroup. deskboxd's start removes
empty leftovers. `hack/e2e.sh` fails if any sandbox cgroup is left after the daemon stops.

### 6.5 Density and CPU caps (D20)

`hack/density.sh` starts cold sessions one at a time with the stand-in page open, until one more, judged by the last
one's growth, would take the VM's `MemAvailable` under 20%, capped at 32 sessions. Pss is counted once per address
space, found with kcmp(2). Summed per process, gVisor's systrap stubs counted one sandbox's Pss as 1742.0 MiB against
509.7 MiB once per address space ([runsc/address-spaces.txt](../../results/runsc/address-spaces.txt)).

### 6.6 Evidence

- Warm against cold, N=20: a reset reaches the first page request in 47.31, 42.08, 194.28 and 317.47 ms p50 with a
  pool, against 375.48, 347.57, 1797.48 and 2680.09 ms without one, on runc, crun, runsc and firecracker. With a pool
  the swap itself is 0.09, 0.11, 0.15 and 0.20 ms p50; the rest is navigate
  ([runc](../../results/runc/bench-pool1.json), [crun](../../results/crun/bench-pool1.json),
  [runsc](../../results/runsc/bench-pool1.json),
  [firecracker](../../results/firecracker/bench-pool1.json); pool 0: [runc](../../results/runc/bench-pool0.json),
  [crun](../../results/crun/bench-pool0.json), [runsc](../../results/runsc/bench-pool0.json),
  [firecracker](../../results/firecracker/bench-pool0.json)). Every create and reset with a pool was warm
  (`warm_counts` 20 and 20).
- Pacing, #2's run: a warm sandbox read `cpu.weight` 1 and the claimed one 100 under runsc, runc and crun; under runsc
  the refill appeared 2.16 s after the create; a cold sandbox read 100
  ([pool-weights.txt](../../results/pool-weights.txt)).
- Density, #31's sweeps: 20 runc sessions at 209.7 MiB of VM memory each, stopping at 22.6% available; 15 runsc sessions
  at 272.8 MiB each, stopping at 24.2% ([runc](../../results/runc/density-sweep.json),
  [runsc](../../results/runsc/density-sweep.json)). crun, from #13's sweep on #13's code: 22 sessions at 202 MiB,
  stopping at 19.9% ([crun](../../results/crun/density-sweep.json)).
- Page sharing: the first sandbox's Pss_File falls from 234.1 MiB alone to 12 MiB at 20 runc sessions, and from 287.2
  to 20.5 MiB at 15 runsc sessions: chromium's files are one copy in the page cache (the same files).
- The CPU cap, #13's sweeps on #13's code: at 1.5 CPUs every sandbox read `150000 100000` and was throttled only while
  chromium started ([runc](../../results/runc/density-sweep-cpus1.5.json),
  [crun](../../results/crun/density-sweep-cpus1.5.json), [runsc](../../results/runsc/density-sweep-cpus1.5.json)). A
  capped cold session reached its page request 149 ms later on runc (654 against 505 ms p50), 127 ms on crun (602
  against 475) and 360 ms on gVisor (2377 against 2017) ([results/README.md](../../results/README.md), CPU cap). The
  uncapped baselines are #13's uncapped sweeps, which are in git only (`git show
  d04f31b:results/<runtime>/density-sweep.json`); the uncapped sweeps under `results/` now are #31's, on newer code,
  and don't compare.
- Not measured: parallel creates and resets (bench runs one at a time and waits for a warm pool before each claim);
  claims closer together than the refill delay (a unit test only, `TestSteadyClaimsDoNotStarveRefill`); why a runc
  session costs 12 MiB more than in #13's sweep ([results/README.md](../../results/README.md), Density).

### 6.7 Designed, not built

- **The reset leak fix (milestone 6).** When navigate fails after a reset's swap, `Manager.Reset` returns before it
  schedules the old sandbox's destroy, so the old sandbox and its slot leak until deskboxd restarts
  ([STATUS.md](../../STATUS.md), Next: "Tracing follow-ups (#14)"). The gate: 10 resets whose navigate fails leave no
  extra sandbox, cgroup or slot.
- **A noisy-neighbor test (milestone 6).** One sandbox runs a fork bomb, a memory hog up to its cap, a fill of every
  tmpfs and a spin on every CPU, each bounded by the sandbox's limits and 60 s. Another session's warm reset p50 stays
  within 2x of its p50 with no load beside it (alternated, N=20 per arm), `/healthz` answers within 1 s, MemAvailable
  stays above 20%, and the attacker's OOM kills stay in its own cgroup.
- **A parallel bench (milestone 7).** `deskbox bench --parallel K`: K=4 and K=8 with 0 failures, p50, p95 and pool
  misses per runtime, in the Lima VM and on the PC.
- **Idle and lifetime limits (milestone 9).** Daemon flags set an idle timeout and a lifetime, and a spec may lower
  them. A session idle past its limit is deleted, cgroup included, within 10 s. Today a crashed client keeps its
  session and slot until deskboxd restarts.
- **Drain on stop (milestone 10).** On SIGTERM or a drain call new creates get 503, and deskboxd waits up to a grace
  period for sessions to end.
- Out of scope: sessions that survive a deskboxd restart, pause and resume, and warming each pool browser with a first
  navigate (§14).

## 7. Firecracker and snapshots

### 7.1 A microVM per sandbox (D27)

- **Same interface, same bundle.** The runtime reads the OCI bundle the session manager writes, and takes the guest's
  arguments and limits from it. The bundle's mounts, namespaces, capabilities and filter are a container's, and the
  microVM does not use them.
- **What boots.** Firecracker v1.18.0, the release binary, checked against its published sha256. A guest kernel
  deskbox builds: Linux 6.18.62 from kernel.org, checked against the sha256 in kernel.org's signed `sha256sums.asc`,
  with Firecracker's CI config (kept in `image/kernel/`) plus deskbox's options (`image/kernel/deskbox.config`: Yama,
  VMGENID). The build fails if one of deskbox's options does not survive olddefconfig. An initrd deskboxd writes at
  start from the installed guest. The rootfs as a read-only ext4 drive.
- **The guest as init.** It mounts the `oci.Mounts` table, with two changes: `/dev` is the guest kernel's devtmpfs,
  moved over, so it holds every device node that kernel made rather than the container's 64 MiB tmpfs, and the cgroup
  view is left out. It bind-mounts itself read-only, switches root with `MS_MOVE` and chroot, sets the host name,
  brings up lo, sets Yama scope 1 (a kernel without Yama fails the boot), and sets RLIMIT_NOFILE and RLIMIT_NPROC
  (from `--pids`). Then, on every thread, it drops the bounding set, the groups, gid and uid 1000, and sets
  no_new_privs and its filter. It reads `/proc/self/status` back and exits on any mismatch, which panics the kernel and
  ends the VM.
- **The guest's filter is a denylist** of 18 calls, each with the errno the container profile gives it: add_key,
  request_key, keyctl, io_uring_setup, io_uring_enter, io_uring_register, bpf, perf_event_open, userfaultfd, clone3,
  setns, init_module, finit_module, delete_module, kexec_load, kexec_file_load, chroot, open_by_handle_at. clone and
  unshare with `CLONE_NEW*` get EPERM. A foreign arch, or x32 on amd64, kills the process. The guest kernel is the
  boundary. The denylist covers the probed calls the container profile refuses outright, except socket families,
  which it does not restrict at all (AF_PACKET and AF_VSOCK included). The other probes (ptrace of PID 1, mounts,
  packet and raw sockets, device nodes, setuid, and the `/proc` and `/sys` probes) are refused by the guest kernel's
  own checks: the session user's empty capability sets, root-owned files, the read-only mounts and Yama (§3.3). The
  container's allowlist would need a syscall table per arch.
- **vsock instead of Unix sockets.** Firecracker maps a guest's connection to host port P onto the Unix socket
  `<uds_path>_P`, so deskboxd listens on `v.sock_1024` (ctl) and `v.sock_1025` (egress). Firecracker does not pass a
  guest's half-close on, so the guest's forwarder closes a connection whole when the browser is done sending; after a
  failed write to the host it keeps reading the browser's side, since a close over unread bytes is a TCP reset.
- **Exec on vsock port 1026,** only with `--allow-exec`, answering CID 2 only. A run ends 1 s after its command does.
- **The VMM on the host** runs as the sandbox's unprivileged host uid with `/dev/kvm`'s group (refused if that group
  is root's or can't open the device read-write), starts inside the sandbox's cgroup (`CLONE_INTO_CGROUP`: memory is
  the guest's plus 128 MiB, pids, weight and cap), in a network namespace with only lo, under Firecracker's seccomp
  filters, and dies with deskboxd (Pdeathsig). It is not jailed: no chroot, no mount namespace. deskboxd makes what it
  reads with explicit modes, whatever its umask: dirs 0711, the initrd dir 0755, the initrd and `vm.json` 0644.
- **Defaults.** `quiet` on the kernel command line, 2 vCPUs, 1024 MiB, `--max` 3, the memory budget check (§2.7), and
  no refill delay.

### 7.2 Snapshots (D28)

`--snapshot`, off by default, restores every sandbox from one snapshot instead of booting it.

1. **The template.** A goroutine boots a template like a pool sandbox (deny-all, weight 1). After its hello it is
   raised to weight 100 and must be idle: under a twentieth of a CPU for two quarter-seconds in a row, 60 s at most.
2. **The snapshot.** Its cgroup's `memory.max` is lifted, the VM paused, and a Full snapshot written with no fsync to
   `/var/lib/deskbox/snapshot/run-<pid>/<id>/`. The files become root:kvm 0640. The template is destroyed, its CA's
   key with it, so no session ever used it.
3. **Retakes.** A new template is snapshotted in the background every 15 minutes, while clones restore from the one
   before. No clone is restored from a snapshot 30 minutes old. Old files go once no restore is loading them.
4. **A clone.** Its own VMM (uid, cgroup, netns) with an API socket in its 0700 sock dir loads the snapshot with the
   memory file as a `File` backend, mapped copy-on-write, and `vsock_override` set to the sandbox's own `v.sock`.
5. **The restore message.** The guest listens on vsock port 1027 before the snapshot. After the load, deskboxd sends
   the sandbox CA's certificate, its clock and a 32-byte seed. The guest swaps the CA into chromium's NSS store
   (`certutil -D`, then `-A`; chromium reads the store live), attaches to chromium again (within 30 s), and dials with
   a new hello.
6. **A snapshot dir per deskboxd** (`run-<pid>`): a deskboxd still shutting down can't remove the next one's.
   Shutdown cancels the boots no caller waits on.

### 7.3 Clone hygiene (D29)

Each restore makes the clone's clock and its kernel's random number generator its own before the clone says hello.

- **The clock.** The guest sets `CLOCK_REALTIME` from deskboxd's message: a restored arm64 guest's wall clock resumes
  at its snapshot's time. For that one call a guest that may be snapshotted keeps `CAP_SYS_TIME`, in PID 1's
  permitted and effective sets only, with empty bounding, inheritable and ambient sets and no_new_privs, and gives it
  up on every thread as it sets the clock.
- **The kernel's generator.** Firecracker 1.18 gives the arm64 guest a VMGenID device and writes a new generation ID
  at each snapshot load. The vmgenid driver reseeds the kernel's generator in that interrupt and logs
  `random: crng reseeded due to virtual machine fork`. The guest refuses the restore unless its log holds one more
  such line than at boot (it waits up to 10 s). It also writes deskboxd's 32 bytes to `/dev/urandom`, which enter the
  generator at its next reseed.
- **verify on clones** compares two clones of one snapshot, or three when a retake split the first two across
  snapshots.

| What | In each clone | Evidence |
|---|---|---|
| The kernel's random number generator: `/dev/urandom`, `/proc/sys/kernel/random/uuid`, `getrandom` | The clone's own, from its restore | [cloned.txt](../../results/firecracker/snapshot/hygiene/cloned.txt) (UUID, urandom bytes); verify's randomness check |
| The wall clock | The clone's own: deskboxd's, set at the restore | cloned.txt; verify's clock check |
| The boot ID | The clone's own | cloned.txt |
| Uptime | Goes on from the template's: on `b93bb1e` a clone's went on from the template's 4.0 s ([before.txt](../../results/firecracker/snapshot/hygiene/before.txt)), and two clones read 49.80 and 70.46 s side by side | before.txt, cloned.txt |
| The monotonic clock and boot time | Not read in any clone | Not measured |
| The text and stack of a process started after the restore | The clone's own | cloned.txt (a `grep` started for the probe) |
| Stack canaries of processes started after the restore | The clone's own, by design: they come from the reseeded kernel | Not measured |
| uid, cgroup, sockets, credential and CA | The clone's own (D28) | verify on clones |
| chromium's browser process and Xvfb, from before the snapshot | The template's: the same PID, start, text, libc and stack for the browser, the same text for Xvfb, and 8 chromium processes in each | cloned.txt |
| chromium's profile: `Local State` randomization sources, autofill's ablation seed, the session ID counter, its singleton cookie and socket dir | The template's | cloned.txt |
| The pre-snapshot processes' stack canaries and in-process random state; chromium's zygotes, services, renderers and crash handlers; deskbox-guest | The template's, by design: a restore resumes them as they were | Not measured |
| Renderers chromium forks after the restore | The template's zygote's layout and canary, by fork | Not measured |
| The NSS store but for its CA; the host name and the machine ID | The template's; the host name and the machine ID are every sandbox's | Not measured |

### 7.4 Evidence

- Booted microVMs, #31's run: demo 17/17, verify 27/27, probes 23/23, one process per sandbox cgroup (the VMM), not
  root, 0 cgroups left ([demo](../../results/firecracker/demo/demo.json),
  [verify](../../results/firecracker/verify.json), [probes](../../results/firecracker/probes.json),
  [host-uids](../../results/firecracker/host-uids.txt), [cgroups-left](../../results/firecracker/cgroups-left.txt)).
- The VMMs, in a run from #4's first day, on Firecracker's CI kernel and before #5 added template and clone VMMs with
  API sockets: each runs as its sandbox's own uid with the kvm group (992), in a lo-only netns, under seccomp on every
  thread, its cgroup's
  `memory.current` 533-551 MiB of the 1152 MiB it allows. After `kill -9` of deskboxd it reads
  `firecracker processes 1 s later: 0` ([vmm.txt](../../results/firecracker/vmm.txt)). Not run again on main's code.
- The kernel build made the provision take 462 s, the 155 MB download included; vmlinux is 18430464 bytes
  ([kernel.txt](../../results/firecracker/kernel.txt)). In an A/B under one load, kernel and init took 244.2 and 239.5
  ms p50 on deskbox's kernel against 371.6 and 251.1 ms on the CI kernel
  ([kernel-ab.txt](../../results/firecracker/ab/kernel-ab.txt)).
- `quiet`: without it, kernel and init took 1906 ms p50 (N=5 runs,
  [trace-noquiet.json](../../results/firecracker/ab/trace-noquiet.json)), against 169 ms with it in the first full run.
  With 1 vCPU a cold boot took 2103 ms p50 ([trace-vcpus1.json](../../results/firecracker/ab/trace-vcpus1.json)),
  against 1812 ms with 2 in that run ([results/README.md](../../results/README.md), Firecracker microVMs, holds both
  of that run's figures).
- A cold boot is mostly chromium's start: of 2320 ms p50 to the hello, 1753 ms is the browser window, against 199 of
  308 ms on runc ([figures.txt](../../results/figures.txt)). Why is not measured; first touches through two
  hypervisors are the likely cause.
- Found while building #4 and in its review, each with its evidence: the half-close
  ([vsock-halfclose.txt](../../results/firecracker/vsock-halfclose.txt): no EOF 3.0 s after the guest's
  `shutdown(SHUT_WR)`); the umask ([umask.txt](../../results/firecracker/umask.txt): under umask 077 every boot ended
  "firecracker exited before its vsock was up"); the forwarder's close
  ([review-tests.txt](../../results/firecracker/review-tests.txt): `TestPipeHostShutsDownFirst` failed on the old
  close and passed with the fix).
- Snapshots, on #5's code (`76f1552`), before #6 added the clock set, the seed and the reseed wait to each restore:
  clones pass verify 27/27 and the 23 probes ([verify](../../results/firecracker/snapshot/verify.json),
  [probes](../../results/firecracker/snapshot/probes.json)). Restore to the guest's hello took 1951.2 ms p50 against
  2065.2 ms for a boot, alternated, n=20 each ([hello-ab.txt](../../results/firecracker/snapshot/hello-ab.txt)).
  Firecracker loaded the snapshot in 4 ms p50, and the CA swap took 2.6 s p50
  ([results/README.md](../../results/README.md), Firecracker snapshots;
  [deskboxd-log.txt](../../results/firecracker/snapshot/deskboxd-log.txt)). No restore-against-boot A/B has run on
  main's code.
- A clone's first page is slow in the nested Lima VM, on #5's code; bare metal is not measured (#16). Create to first
  page request took 6597.75 ms p50 cold and 9268.85 ms warm, n=10
  ([pool 0](../../results/firecracker/snapshot/bench-pool0.json),
  [pool 1](../../results/firecracker/snapshot/bench-pool1.json)), against 2219.32 and 270.11 ms for booted microVMs on
  the same code ([pool 0](../../results/firecracker/snapshot/regression/firecracker/bench-pool0.json),
  [pool 1](../../results/firecracker/snapshot/regression/firecracker/bench-pool1.json)). No clone page bench has run on
  main's code: #6's run stopped at its demo's first page, as #5's did, and ran no bench after it. A clone's memory is
  the snapshot's file in 4 KiB pages: its first read of a page costs 46.4-48.1 µs and a copy-on-write 368.0-864.4 µs,
  against 2.0-4.8 µs for a booted guest's first write to huge-page memory
  ([faults.txt](../../results/firecracker/snapshot/faults.txt)).
- Clones share memory, on #5's code: an idle clone's VMM is 254-264 MiB resident, 190-199 MiB of it shared, against
  538-548 MiB for a booted microVM's ([results/README.md](../../results/README.md), Firecracker snapshots;
  [clone-memory-snapshot-idle.txt](../../results/firecracker/snapshot/clone-memory-snapshot-idle.txt),
  [clone-memory-boot-idle.txt](../../results/firecracker/snapshot/clone-memory-boot-idle.txt)).
- Clone hygiene (#6's code as merged with main, `d8b05d8`): verify on clones passes 29/29, and 29/29 again after a
  retake, with three clones ([verify](../../results/firecracker/snapshot/hygiene/verify.json),
  [retake](../../results/firecracker/snapshot/hygiene/retake/verify.json)). Each kernel logged one reseed
  (`vm_forks` 1); the two clones' UUIDs, boot IDs and urandom bytes differ; they resumed 557 ms and 2m25.541s behind
  deskboxd's clock and read within 5 s of it after their restores; the session user's `date -s` fails. The probes pass
  23/23 ([probes](../../results/firecracker/snapshot/hygiene/probes.json)). Two clones side by side differ and match
  in what [cloned.txt](../../results/firecracker/snapshot/hygiene/cloned.txt) reads, as the table above says; the rows
  marked "Not measured" are not in that file.
- The new restore steps cost 152 ms p50 to set the clock, 20 ms for the seed and 35 ms for the reseed check, about 0.2 s
  in all (D29); the CA swap took 2.09 s; restore to hello 3.47 s p50, n=10, at a load of 20-23
  ([results/README.md](../../results/README.md), Clone hygiene;
  [restore-steps.txt](../../results/firecracker/snapshot/hygiene/restore-steps.txt),
  [hello-snapshot.txt](../../results/firecracker/snapshot/hygiene/hello-snapshot.txt)).
- A chromium started fresh in a clone took 216.0 s p50 to print a page, against 2.25 s in a booted microVM, n=3 each
  ([results/README.md](../../results/README.md), Clone hygiene;
  [fresh-chromium.txt](../../results/firecracker/snapshot/hygiene/fresh-chromium.txt)). The two arms were not
  alternated: the booted one ran at 08:20Z at a load of 26, the clones from 08:25Z while the load rose from 27 to 59
  ([hygiene/e2e.txt](../../results/firecracker/snapshot/hygiene/e2e.txt)). The file calls each figure a lower bound
  on a restart, since the session's first chromium kept running beside it. It is where #34 starts.

### 7.5 Snapshot rule (designed, milestone 7)

`--snapshot` stays in v1, opt-in, only if all of these hold on the x86 PC at N=20:

1. A clone's cold create to first page request p50 is at most half of a booted microVM's.
2. A clone's warm reset to first page request p95 is at most 1.2 times a booted microVM's.
3. Clones pass demo 17/17, verify 29/29, the probes and the attacks.
4. One of these is done, and 1-3 still hold: #34 makes chromium's pre-snapshot state each clone's own; or
   DECISIONS.md records why sharing it is acceptable, and the threat model states it.

Otherwise the flag stays, marked experimental, and the docs make no claim for it. Rule 1 failed in the Lima VM on #5's
code (`76f1552`, before #6): 6597.75 ms p50 for a clone
([bench](../../results/firecracker/snapshot/bench-pool0.json), n=10) against 2219.32 ms for a booted microVM on the
same code ([bench](../../results/firecracker/snapshot/regression/firecracker/bench-pool0.json), n=10). No clone page
bench has run on main's code. Like the default-runtime rule (§3.4), it is merged into DECISIONS.md before #16's run.

### 7.6 Designed, not built

- **Firecracker on amd64 (milestone 7):** an x86_64 guest kernel from Firecracker's x86_64 CI config plus deskbox's
  options; an ELF vmlinux on amd64, the Image on arm64; the amd64 binary in the manifest.
- **A KVM probe and Firecracker in CI (milestone 7):** `/dev/kvm` and a `KVM_CREATE_VM` test recorded on both runner
  types; where `/dev/kvm` exists, a firecracker e2e job that fails, never skips, without it.
- **A jailed VMM (milestone 7; required if the verdict makes firecracker a default anywhere, and a gate item then):**
  each VMM in its own mount namespace, chrooted to a dir with only its kernel, initrd, drive and sockets, through
  Firecracker's jailer or the same steps in deskboxd. `/proc/<vmm>/root` is that dir, and a probe run as the VMM's uid
  finds no other host file.
- **#34:** what a fresh chromium costs a clone, on bare metal; then build what pays, so verify fails when two clones
  share a pre-snapshot identity, or record why they keep sharing it.
- Out of scope: an allowlist filter in the microVM guest, and huge pages for clone memory unless snapshots ship (§14).

## 8. API, auth and clients

### 8.1 Today (D10, D18)

- **TCP on loopback only, with no token (D10).** deskboxd refuses a listen address that is not loopback, and Lima
  forwards the port only to the Mac's 127.0.0.1. A home-made bearer secret would be invented auth, and the sandboxes
  hold only fake credentials. Anyone with a shell on the Mac or in the VM can drive the sandboxes: that is v0's stated
  trust boundary.
- **The Unix socket with the kernel's peer credentials (D18).** `--socket` serves the same API to the callers the
  kernel names: SO_PEERCRED's uid and gid and SO_PEERGROUPS's supplementary groups (up to 1024; more refuses), against
  `--allow-uid` and `--allow-gid`. Nothing the caller sends is part of the decision, and there is no secret to mint,
  store or rotate, as in PostgreSQL's peer auth and containerd's socket. A remote caller comes in over
  `ssh -L local.sock:/run/deskbox/api.sock`.
- **Two gates.** The socket is 0660, owned by root and the `--allow-gid` group, so the kernel refuses anyone else at
  connect(2). The peer check is the second gate: anyone not allowed gets 403, `Connection: close` and one log line
  (`api: refused unix peer uid=… gid=… groups=… pid=…`), `OPTIONS *` included. No one is allowed by default, root
  included. A non-root uid needs the group, and 65534 is refused.
- **The path is checked.** Every dir from the socket's up to / must be a real dir, not a symlink, that only root (or
  deskboxd's user) can change; a sticky dir may sit above the socket's own. bind makes the socket 0660 under a umask,
  so root never chmods the path. D18 also says deskboxd never changes the mode of a dir that already exists; that no
  longer holds for the state dir, which deskboxd makes 0711 at every start since #4 (`cmd/deskboxd/main.go`).
- **All allowed callers are equally trusted.** There is no per-session owner.

Evidence: the socket was `660 0:4242` and its dir `711 0:0`. Root and a uid in the group only as a supplementary one
were served; a uid outside the group failed at connect(2) (curl exit 7); with the socket chmod 0666 by hand it got 403
and one log line per request, `OPTIONS *` included ([api-socket.txt](../../results/api-socket.txt)).

### 8.2 The v1 API (designed)

| Surface | Today | v1 | Milestone |
|---|---|---|---|
| Default listener | TCP 127.0.0.1:18170, no auth | `/run/deskbox/api.sock` for the `deskbox` group only, and no TCP. A uid outside the group gets EACCES at connect(2). | 8 |
| TCP | the default | Off unless `--listen 127.0.0.1:<port>`. It answers 403 to a Host that is not its listen address or `localhost:<port>`, to any request with an Origin header, and to a body without `Content-Type: application/json`. | 6, 8 |
| Test hooks | `GET /v1/sessions/{id}/standin`; `POST /v1/sessions/{id}/exec` with `--allow-exec` | `/test/sessions/{id}/standin`; `/test/sessions/{id}/exec`, which exists only with `--allow-exec` and is refused with a TCP `--listen`. The stand-in serves on root-only Unix sockets. | 8 |
| `/healthz` | `ok: true` whenever the server answers | Not ready, with the failing check or the last pool boot error, until the pool can boot; the version, commit, image digest and kernel digest | 8 |
| Errors | `{"error": "<text>"}` from the routes; `text/plain` 404 and 405 from Go's router; 403 with a JSON error from the socket's peer check (§2.3) | `{"error": <text>, "code": <code>}`, the code from an append-only list in the spec, for every error answer: the router is wrapped, so an unknown path or a wrong method also answers in JSON with a code | 9 |
| Spec | none; the README lists the 12 routes by hand, with no field types or error codes | `api/openapi.yaml` (OpenAPI 3.1) lists every `/v1` route, field, error code and action; the `/test/` routes apart, as unstable. A Go test fails on a route the spec lacks or a spec path with no route; another sends each example to the real handler on the fake runtime. | 9 |
| Credentials | minted only | caller secrets (§5.7) | 9 |
| Session life | until DELETE | an idle timeout and a lifetime (§6.7) | 9 |
| Stop | servers get 5 s, then every session ends | drain: new creates get 503 for up to a grace period (§6.7) | 10 |

**Compatibility promise (milestone 9).** Within v1, changes only add: routes, optional fields, actions and codes.
Removals wait for `/v2`. Unknown request fields get 400, so an old server tells a new client at once. The action set
follows named versions of Anthropic's computer-use tool. The guest protocol is internal. A CI job diffs
`api/openapi.yaml` against the last tag's (or main's before the first tag) and fails on a removed path, field, enum
value or code.

### 8.3 Clients (designed, milestones 8 and 9)

- **`--api unix:/path`** in the Go client and every `deskbox` subcommand; the default is the installed socket
  (milestone 8). The start script health-checks over the socket.
- **A public Go module (milestone 9).** The module path becomes `github.com/dbabi/deskbox`, and the client moves out of
  `internal/`, so `go install` works from outside the module. Today the path is `deskbox`, which is not go-gettable.
- **A Python client (milestone 9).** `clients/python`, standard library only, over the Unix socket and TCP, covering
  every `/v1` route; `pip install "git+https://github.com/dbabi/deskbox#subdirectory=clients/python"` needs no
  account.
- **A driver for the SDK's computer-use toolset (milestone 9).** It subclasses the SDK's abstract computer toolset
  (its name read on 2026-12-01 as `BetaAbstractComputerToolset20260801`; checked at build time) and maps the
  toolset's tool calls onto deskbox actions. Only the driver needs the `anthropic` package.
- **CLI session commands (milestone 9):** `deskbox create`, `act`, `screenshot`, `reset`, `egress`, `ls` and `rm` over
  the socket, printing JSON or writing the PNG.
- Out of scope: a remote TCP API or mTLS (remote callers use `ssh -L`), per-session owners, a TypeScript client and an
  MCP server (§14).

## 9. Observability

### 9.1 Traces (D24)

Every create and reset records its steps as spans on deskboxd's clock, served by `GET /v1/sessions/{id}/trace` (§2.3).
Offsets are from the call, so a warm sandbox's boot is negative: it happened in the pool. The guest reports X ready
and the browser window as durations from its start, and its hello says when it was sent; deskboxd places them by
counting back from the hello. The guest is untrusted, so times out of order or outside the runtime start to the hello
are dropped, not clamped. The trace's `first_page_request` is when the stand-in got the generation's first visit, on
deskboxd's clock. The stand-in records a visit only for a request whose bearer token is a live credential, and
`navigate` is a span only for a session with a URL; so all 11 spans come only for a session whose page is the stand-in,
with a credential for it, and other sessions get up to 10. A reset whose navigate fails is recorded with its error.
`deskbox bench --trace` saves every run, and `hack/trace-svg.py` draws the median one as an SVG timeline.

**Two measures of "first page request".** The docs' headline timings are `deskbox bench`'s: from the API call, on the
caller's machine, until the caller sees the stand-in's record of the new browser's request for the session's page.
bench polls the stand-in once the call returns, then every 50 ms. The trace's own figure, the stand-in's arrival time,
is earlier: for a warm reset in #31's run, 31.5, 34.0, 113.6 and 198.2 ms p50 on runc, crun, runsc and firecracker,
against bench's 47.3, 42.1, 194.3 and 317.5 ([trace-check.txt](../../results/trace-check.txt)). Every gate, rule and
kill-test figure in this file means bench's measure, and milestone 7 times other products the same way.

Evidence: all 320 traced generations of #31's run, on all four runtimes, had all 11 spans, and the API's `claim_ms`
and `navigate_ms` equal the spans to within 1.5 µs ([results/README.md](../../results/README.md), Traces;
[trace-check.txt](../../results/trace-check.txt): "all checks passed"). Tracing costs nothing measurable in #14's A/B,
which compared `1460e23` with #14's branch (`52ffb91`), before #1 added the `devtools_attach` span: reset to page means
332.0 and 343.0 ms without and with it (permutation p=0.72), create 323.5 and 318.8 ms (p=0.87), n=20 per arm
([runsc/trace-ab/ab.txt](../../results/runsc/trace-ab/ab.txt)). It has not been run again on main's code.

### 9.2 Recording (D22)

`deskbox demo --record` takes the guest's own screenshots through the API at 4 fps by default (at most 10), and writes
`recording.gif` and `trace.jsonl` beside `demo.json`. Nothing new runs in the sandbox, and the host-guest channel is
unchanged. Frames are halved onto a fixed palette, and each holds only the rectangle that changed. Every file is
bounded, since the guest is untrusted: a screenshot over 4096 px a side is refused before decoding, kept frames are
capped at 16 MiB, an error in the trace at 512 bytes, and the trace at 1 MiB. The rate holds only between actions: a
screenshot waits behind any action in flight, and the demo fails on a gap over 4 intervals (1000 ms). mp4 would need
ffmpeg in the image.

Evidence: in each runtime's kept pass of #31's run, 4.35, 4.21, 4.00 and 4.14 fps on runc, crun, runsc and
firecracker, longest gaps 299, 259, 369 and 347 ms, and no screenshot dropped
([results/README.md](../../results/README.md), Checks; [runc](../../results/runc/demo/demo.json),
[crun](../../results/crun/demo/demo.json), [runsc](../../results/runsc/demo/demo.json),
[firecracker](../../results/firecracker/demo/demo.json)). The gap check is flaky on Firecracker. Its first pass in
#31's run, which started at a load of 29 and ended at 31.7, so the load rule counts it, failed it: a 1364.299 ms gap
and 2.88 fps behind a 1.5 s reset ([e2e.txt](../../results/e2e.txt)). That is 1 failed pass of 3 in that run, and
#5's regression run failed the same check once, behind a 1.1 s navigate.

### 9.3 Egress log (D17)

`GET /v1/sessions/{id}/egress?format=jsonl` serves one decision per line, in the order the proxy logged them, each with
the generation of the sandbox it came from. The proxy logs each decision through a binding to the session and the
generation, so a decision still in flight at a reset is logged under the old generation, not lost. Allowed and
refused decisions are kept apart, 1000 of each per session: an off-list refusal costs a sandbox nothing, so with one
cap a burst of them could push allowed decisions out. An event keeps at most the last 253 bytes of the host and 32
bytes of the method, as copies. Both formats carry `Deskbox-Egress-Dropped-Allowed` and
`Deskbox-Egress-Dropped-Refused`, the counts the caps dropped. The client fails closed: an answer over its 64 MiB cap,
a last line with no newline, or missing count headers are errors, never a shorter log. The format, the caps and the
client's reads are unit tests in `internal/api`, `internal/session` and `internal/client`, run in CI; the demo's log
shows the intercepted CONNECT and the injected GET on all four runtimes (§4.4). D17 gives a size for a full log; no
file under `results/` holds that measurement yet (milestone 6).

### 9.4 Logs, health and versions (designed)

- **Logs that name the session (milestone 10).** deskboxd logs through `log/slog` to the journal; every line of a
  create, reset and delete carries the session id and generation; JSON output is an option; after a demo with a caller
  secret the journal holds no secret, minted credential or CA key. Today it uses `log.Printf` to a file with no
  rotation.
- **Readiness and versions (milestone 8):** §8.2. One SemVer from the git tag covers the binaries, the image and the
  kernel; `deskboxd`, `deskbox-guest` and `deskbox` print it with `--version`, with the commit, the image digest and
  the kernel digest.
- Out of scope: a metrics endpoint and an egress audit file that outlives its session (§14).

## 10. Host: VM, install and release

### 10.1 Today: one Lima VM on a Mac (D1)

- **The VM.** `vm/deskbox.yaml`: Lima 2.0.0 or later, the Debian 13 template, `vmType: vz`, `nestedVirtualization:
  true`, 4 CPUs, 6 GiB, a 20 GiB disk. Its ssh port is 18179, and it forwards only 18170 to the Mac's 127.0.0.1,
  ignoring every other guest port. Debian, because chromium is a real .deb there (Ubuntu ships it as a snap, which does
  not run in a container) (D1).
- **The checkout mount.** The VM mounts the repo checkout writable, at a path that is the owner's own. With it, a
  sandbox escape to VM root could change scripts that the Mac runs later. In v1 the installed Mac VM has no host
  mount, and the dev VM mounts the checkout read-only (milestone 8, §10.3).
- **`vm/up.sh`** creates and starts the VM, waiting while the Mac's free memory is under 25%, then runs
  `vm/provision.sh`.
- **`vm/provision.sh`** installs debootstrap, runc, crun, curl, ca-certificates and bzip2 with apt; builds the rootfs
  when chromium or certutil is missing; sets Yama scope 1 (D21); installs the latest aarch64 gVisor, with its sha512
  from the same server; installs Firecracker v1.18.0, with the sha256 from its release; builds the guest kernel when
  its inputs change; and builds `base.ext4` when the rootfs is newer.
- **`vm/deskboxd.sh start [flags] | stop`** installs the binaries and starts deskboxd with nohup. `stop` waits up to 30
  s after SIGTERM, then sends SIGKILL; `start` waits 1 s after a stop (a Lima forwarder race), then polls TCP
  `/healthz` for 10 s.
- **arm64 only, in practice.** `hack/e2e.sh` and `hack/density.sh` build with `GOARCH=arm64`; provision fetches the
  aarch64 gVisor and Firecracker; the kernel build makes an arm64 Image. The seccomp profile and the CI unit tests
  cover amd64 too.
- **What it cost in older runs.** A provision that built the kernel took 462 s, its 155 MB download included
  ([kernel.txt](../../results/firecracker/kernel.txt), #4's day). A provision on #7's code that rebuilt only the rootfs
  took 45.509 s and made 918M ([rootfs.txt](../../results/rootfs.txt)); that was before provision built the kernel and
  `base.ext4`. Today a rootfs rebuild also rebuilds `base.ext4`, 1125122048 bytes
  ([firecracker/vm.txt](../../results/firecracker/vm.txt)), and that step has not been timed. Neither file records
  the Mac's load. Install time on a clean machine: not measured.
- **chromium never updates** after the first image build: provision rebuilds the rootfs only when chromium or
  certutil is missing.
- **Seen once:** Apple's Virtualization framework stopped the VM in a cold bench, at a load of 34-41
  (`VirtualMachineStateError`, [vm-crash.txt](../../results/firecracker/vm-crash.txt)). It has not recurred, and why
  is not known.

### 10.2 Platforms for v1

| Platform | Status | Runtimes | Default runtime |
|---|---|---|---|
| Apple silicon Mac, M3 or later, macOS 15 or later, through Lima (vz, nested virtualization) | The only platform measured ([results/README.md](../../results/README.md)). An install for other people: designed (milestone 8). | runc, crun, runsc, firecracker | By the rule (§3.4) |
| Apple silicon Mac, M1 or M2 | Not measured. Containers by design; claimed only if a tester passes the quickstart on one. | runc, crun, runsc | The "Linux without KVM" default |
| Linux with KVM, amd64: Debian 13, Ubuntu 26.04 | Not measured. The bare-metal run is #16 (milestone 7), into `results/x86/`. | all four | By the rule, on #16's numbers |
| Linux without KVM (GitHub's runners), amd64 and arm64 | Not measured. Container e2e in CI: designed (milestone 6), into `results/ci/`. | runc, crun, runsc | By the rule, on the CI numbers |
| arm64 bare metal, Windows, Intel Macs, SELinux distributions | Out of scope (§14) | | |

### 10.3 Install (designed, milestone 8)

1. **The floor first.** On a clean cache, the time and bytes of each step are recorded (the VM's create and boot, the
   release download, its check, the install, the first screenshot), on a Mac and on a Linux host, and the total is
   computed at 50, 100 and 500 Mbit/s. If it is over 5 minutes at 100 Mbit/s, the download is cut before the
   installers are written.
2. **Versions and build stamps.** One SemVer for every artifact (§9.4).
3. **Images and kernels built in CI per arch,** with SHA256SUMS, on dispatch and on a tag; an install from them needs
   no debootstrap and no compiler on the host.
4. **Candidate builds in CI,** signed with a minisign key made for that run, and kept as workflow artifacts. Nothing is
   tagged, attested or released. But on a public repo any signed-in GitHub user can download workflow artifacts until
   they expire, the kernel and the Debian image with chromium among them, so the owner decides first (PLAN.md, Needs
   you) and the GPL source offer is settled before the first candidate. A clean machine fetches a candidate with
   `gh run download` after `gh auth login`, a prerequisite the timed quickstart does not count.
5. **deskboxd under systemd.** `deskboxd.service` with `Delegate=yes`, so the sandbox cgroups (Firecracker VMMs
   included) sit in its own subtree; `KillMode=mixed`, `Restart=on-failure`, `LimitCORE=0`; a stop timeout longer
   than the drain grace period; flags from `/etc/default/deskboxd`. Ten restarts in a row leave 0 sandbox cgroups and
   0 runtime containers.
6. **The socket by default, and no test listener** (§8.2).
7. **Host checks.** `deskboxd check` prints one line per requirement and exits non-zero on any failure: cgroup v2,
   Yama scope 1 or more for runc and crun, each runtime at its manifest version, the image and kernel hashes, free
   disk, and for firecracker a `/dev/kvm` whose group is not root's. deskboxd runs the same checks at start.
   `deskbox doctor` on a Mac also checks Lima's version, the VM and the socket.
8. **The Linux installer.** `install.sh` verifies SHA256SUMS and its minisign signature before it writes anything;
   installs into a versioned dir with `current` and `previous` links; makes the `deskbox` group and the dirs
   (sysusers.d, tmpfiles.d); sets `kernel.yama.ptrace_scope = 1` (sysctl.d); installs runc and crun from apt; places
   gVisor, Firecracker, the image and the kernel from the release; enables the unit with the platform's default
   runtime; and adds the invoking user to `deskbox`. That membership takes effect at the user's next login, so the
   quickstart runs `newgrp deskbox` (or says to log out and in) before the first `deskbox demo`, and the timed run
   includes that step. A second run changes nothing. `--uninstall` leaves no unit, group, `/var/lib/deskbox`,
   `/run/deskbox` or sandbox cgroup.
9. **The Mac.** One documented command makes a Debian 13 VM from a Lima template shipped in the release, with
   `mounts: []`. The Linux installer runs inside it. Lima forwards no TCP port; it forwards the API socket to a path in
   the Mac user's home that only that user can open. A darwin/arm64 CLI ships. Nested virtualization is on only when
   the default runtime or the user's choice needs KVM. The dev VM, for working on deskbox, takes the checkout's path at
   create time and mounts it read-only.
10. **Install tests in CI** on fresh `ubuntu-26.04` and `ubuntu-26.04-arm` runners, and a Debian 13 VM under KVM where
    the probe found it: install, then demo, verify and the probes, then uninstall; a flipped byte and another key's
    signature are refused.
11. **The quickstart,** timed with `time` on those runners and on a Mac account that never ran deskbox, from the first
    command after the prerequisites to the first screenshot, in 5 minutes or less, with the download speed recorded.
    It says what the desktop is, and that upstream proxies and names resolving to private addresses are not
    supported.

### 10.4 Releases and updates (designed, milestone 10)

- **Reproducible binaries and tarball,** modeled on agentbox's release tool: `-trimpath`, `CGO_ENABLED=0`,
  `GOENV=off`, fixed `GOAMD64` and `GOARM64`, the version through `-ldflags -X`, sorted tar entries with a fixed
  mtime and owner, and a BUILDINFO file. Two builds of one commit, in CI and on the owner's Mac, give byte-identical
  tarballs per arch.
- **SBOM and notices.** An SPDX or CycloneDX SBOM per binary and image (Go modules from `go version -m`, packages from
  dpkg-query); CI fails if the image SBOM's chromium version differs from `chromium --version` in the image. A notices
  file per image gives each package's version, license and source link, plus the kernel tarball and config.
- **Signing.** The release workflow builds with a read-only token; on a tag, which only the owner pushes, a second job
  attests provenance and drafts the release. `hack/sign-release.sh` on the owner's machine checks the provenance and
  the CI runs, rebuilds, compares the bytes, and signs with a minisign key that never leaves that machine. The public
  key is committed as `keys/release-minisign.pub`, and the installers default to it.
- **Upgrade, rollback and drain.** `install.sh` switches `current` and `previous`; `--rollback` goes back. A test
  installs N-1, starts a session, installs N (the session drains, `/healthz` shows N), rolls back, and passes demo
  after each step.
- **Security updates.** A weekly job compares the manifest's chromium with Debian trixie-security's, and the kernel,
  Firecracker and gVisor pins with their upstreams, and opens an issue naming each newer version. An image update moves
  new sessions and the pool to the new image while a live session keeps working.
- **The crash gate.** deskboxd's start clears every dead run's snapshot dir and kills the processes of every `dbx-*`
  cgroup, whatever its runtime and flags. Today it clears snapshot dirs only on a start with `--snapshot`, and a
  container start kills only its own runtime's leftovers (§2.7). SIGKILL of deskboxd during a cold create, a reset
  and (if snapshots ship) a snapshot retake leaves no sandbox process, runtime container, VMM, `dbx-*` cgroup or dead
  run's snapshot file 30 s after the next start, on the same runtime, on another one, and without `--snapshot`.
- **SECURITY.md** names the supported versions, the response target, the update target and how fixes ship.
- Optional, not a gate item: an image vulnerability scan of the SBOM, on every release and weekly.

### 10.5 CI and the test harness

- **Today.** `ci.yml` runs on pushes to main, pull requests, dispatch and weekly: `unit` on `ubuntu-26.04` and
  `ubuntu-26.04-arm` (`go vet`, `go test -race -count=1 ./...`, static builds of the three binaries), `test` (passes
  only if both unit legs pass; the ruleset requires it) and `lint` (gofmt, vet, staticcheck v0.8.2, shellcheck,
  govulncheck v1.10.0, a reproducible mascot build). Actions are pinned by commit. `fuzz.yml` runs FuzzReadMsg,
  FuzzRoundTrip, FuzzParseRule and FuzzProxy for 30 s each on every pull request and weekly; it is not a required
  check, and the two `internal/cdp` fuzz functions run only as seed tests. Dependabot covers Go modules and actions. No
  CI job boots a sandbox: `hack/e2e.sh` runs only on the owner's Mac.
- **The e2e run.** `N=<runs> hack/e2e.sh <runtime>…` builds, then per runtime runs `demo --record`, `verify --probes
  --direct <VM ip>:22`, `hack/host-uids.sh`, `bench` with and without a pool (`--trace`), the trace SVGs, a cgroups-left
  check, and `vm.txt`. It checks no load. The density files come from `hack/density.sh`, not from `hack/e2e.sh`.
- **How the Mac's evidence was taken.** The owner's Mac also runs other workflows' VMs. So the passes in `results/`
  were started by a wrapper outside the repo once the Mac's load average was under 30 (1 minute) and 35 (5 minutes),
  and were redone if they failed or ended at 35 or more; each pass's load is in its log, and the redone passes are kept
  at the end of it ([e2e.txt](../../results/e2e.txt)). This is how the evidence on this Mac was taken, not a milestone
  rule: another machine, a CI runner or the x86 PC needs no such wait, and the wrapper is not in the repo.
- **The stand-in (D9).** deskboxd serves a stand-in web app on the VM's loopback, 127.0.0.1:18171 and, with a CA made
  per deskboxd run, 18172 for HTTPS. Sandboxes reach it only as `app.deskbox.test` and `other.deskbox.test`, through
  their proxy's static map, which no session can set (§2.4). It checks each request's credential against the manager,
  counts a cookie, records what the page's text box got, and keeps each session's first visits, so the demo and the
  benches judge a page by what the server saw. Tests reach nothing else; refusal checks use names the proxy refuses
  before any lookup. Its TCP listeners move to root-only Unix sockets in milestone 8 (§8.2).
- **v1 (designed).** e2e on any Linux host as root, without Lima (milestone 6); container e2e and the attacks in CI on
  both arches, cached rootfs, failing rather than skipping, with one run per arch copied to `results/ci/<arch>/`
  (milestone 6); a skip not on a checked-in list fails the job (milestone 6); each of the 6 fuzz targets 3 h nightly
  with a kept corpus, into `results/fuzz/` (milestone 6); docs lint for `results/` paths, links, unbacked numbers and
  author paths (milestone 6); the KVM probe and Firecracker e2e (milestone 7); `hack/bare-metal.sh` (milestone 7);
  install tests (milestone 8); the spec checks (milestone 9); the upgrade and crash tests (milestone 10); 24 h per
  fuzz target on the release code (milestone 11).

## 11. Security model

### 11.1 Assets and attackers

**Assets:** the host and its kernel; other sessions; credentials and CA keys; control of the API, which drives every
session; the caller's model key.

**Attackers:** code in a sandbox, as the session user (a hostile page, or a renderer exploit); a hostile guest PID 1
(code that has taken the guest over); a web page in the host's own browser, aimed at the loopback API; another local
user on the host; an upstream that echoes or answers garbage; a compromised download.

### 11.2 Trust boundaries per platform

- **A Mac with Lima.** The sandbox's boundary (namespaces and seccomp, gVisor's Sentry, or a microVM), then the Lima
  VM as an outer wall around everything, the host kernel of runc and crun included. Only the API port is forwarded to
  the Mac. The VM's writable checkout mount weakens that wall today (§10.1).
- **Linux with KVM.** The sandbox's boundary is the only wall. With runc or crun, nothing stands between a kernel
  exploit in a sandbox and the host. A microVM puts its own kernel and Firecracker's VMM in between.
- **Linux without KVM.** Containers only: runc, crun or gVisor.

### 11.3 Threats and what holds

| Threat | What holds today | Evidence |
|---|---|---|
| Code in the sandbox reaches the network without the proxy: raw IPv4 or IPv6, UDP, QUIC, DNS, the host's addresses | The netns has loopback only, with no device, route or resolver (D4). The profile allows only AF_UNIX, AF_INET, AF_INET6 and AF_NETLINK protocol 0 sockets (D3). A microVM has no network device; its vsock reaches only deskboxd's two listeners (D27). | verify on all four runtimes: `lo` only, no DNS, and a direct connection to the VM's sshd fails ([runc](../../results/runc/verify.json), [crun](../../results/crun/verify.json), [runsc](../../results/runsc/verify.json), [firecracker](../../results/firecracker/verify.json)). UDP, QUIC, raw addresses, IPv6, the host's resolvers and vsock to other host ports: not tested (milestone 6). |
| Exfiltration through the proxy to a host off the list: odd names, IP literals, private addresses, rebinding, redirects | The allowlist is checked before any lookup; rules match LDH host names only, with no all-digit last label (D15). deskboxd resolves once per connection, refuses a name with any non-public answer, and dials only what it checked; redirects go back unfollowed (D4, D16). | verify: an off-list host, CONNECT to it and an allowed host on another port get 403 (the same files). Fuzzing found and fixed two allowlist bugs (D15); unit tests pin rebinding and redirects. IP literal forms and smuggling: not tested live (milestone 6). |
| The sandbox reads its credential, another session's, or a CA key | The credential is minted per generation, added on the way out, and revoked at reset and delete (D5). Each CA key lives only in its proxy, in deskboxd's memory; the guest gets the certificate (D26). | verify: `dbx_fake_` nowhere in the writable dirs or PID 1's environment; no private key in the sandbox; `--ca` holds no key; a reset brings a new CA (the same files). |
| State kept across a reset: files, cookies, browser storage | A reset swaps in another sandbox from the read-only image; all writable state was tmpfs (D2, D8). | verify: marker files gone, a live credential and a new CA after the reset; demo: the cookie jar empty ([runc](../../results/runc/demo/demo.json), [crun](../../results/crun/demo/demo.json), [runsc](../../results/runsc/demo/demo.json), [firecracker](../../results/firecracker/demo/demo.json)). localStorage, IndexedDB, Cache Storage and service workers: not tested (milestone 6). |
| Escape to the host: ptrace, mounts, keyrings, io_uring, bpf, perf events, userfaultfd, new namespaces, kexec, modules, device nodes, `/proc` and `/sys` writes | A user namespace with a host uid range per slot; uid 1000, empty capability sets, no_new_privs; the tightened profile; masked and read-only paths; a read-only rootfs; Yama scope 1 (D3, D21). gVisor's Sentry in front of the host kernel (D13). A microVM's own kernel with Yama, and a guest dropped to uid 1000 under a denylist (D27). | All 23 probes refused by an expected errno on all four runtimes (§3.3); no sandbox process is host root (§3.3); at Yama scope 0 the probe seized PID 1 on runc and crun ([ptrace-scope.txt](../../results/ptrace-scope.txt)). |
| One sandbox reaches another's sockets, or forges the control channel | Built, not tested (milestone 6): each sandbox sees only its own sock dir, 0700 and owned by its own guest uid; a microVM sees only its own vsock device; each slot has its own host uid range (D3, D27). The exec port answers only CID 2, and only with `--allow-exec`. | Not tested from inside a sandbox (milestone 6, §11.4). Distinct host uids per sandbox: two VMMs at 1180648 and 1049576, in a run from #4's first day ([vmm.txt](../../results/firecracker/vmm.txt)). |
| A hostile guest attacks deskboxd: parser bugs, oversize messages, memory | Framing with caps, one request in flight, and a dead sandbox on any mismatch (D6, §2.6). Fuzz targets cover the framing, the allow rules and the proxy (D15). | `.github/workflows/fuzz.yml`: 30 s per target per pull request and weekly. No `results/` file holds fuzz hours yet (milestone 6). |
| A hostile page or a compromised chromium attacks the guest | The guest's DevTools client caps each message at 4 MiB, puts a deadline on every call and write, and sends only its three commands (D25). The guest runs as the session user, so it holds nothing the page's code can't already reach. | Unit and seed tests in `internal/cdp`, run in CI. |
| One session starves the others: fork bomb, memory hog, CPU spin, egress floods | 1 GiB without swap, 1024 pids and an optional CPU quota per sandbox (D3, D20); refills at weight 1 (D23); 64 in flight per sandbox and 1 GiB per session (D16). | [egress-caps.txt](../../results/runc/egress-caps.txt): `200 200 000 403 403 403 000 000`; [cpu-cap-nproc.txt](../../results/cpu-cap-nproc.txt): `150000 100000`; [pool-weights.txt](../../results/pool-weights.txt): 1, then 100. No noisy-neighbor test (milestone 6). |
| A local user or process drives sessions through the API | TCP listens on loopback only (D10). `--socket` admits only the uids and the group given, as the kernel names them, on a 0660 socket (D18). | [api-socket.txt](../../results/api-socket.txt): an outsider refused at connect(2), and with the mode widened by hand, 403 and a log line. TCP stays open to every local user (§11.4). |
| Snapshot clones share secrets or randomness | The template is destroyed before any clone runs, its CA key with it; each clone gets its own CA, credential, uid, cgroup and sockets (D28). Each restore requires the kernel's VMGenID reseed and sets the clock from deskboxd (D29). | 29/29 on clones, and after a retake ([verify](../../results/firecracker/snapshot/hygiene/verify.json), [retake](../../results/firecracker/snapshot/hygiene/retake/verify.json)): one reseed per kernel, and different UUIDs, boot IDs and urandom bytes. |
| A compromised download: runtimes, kernel, image | Firecracker is checked against the sha256 its release page publishes (`vm/provision.sh`); the kernel tarball against the sha256 in kernel.org's signed sums, pinned in the repo (`image/build-kernel.sh`); the seccomp profile by sha256; CI actions by commit (D27, D3). | The kernel tarball's check: `linux.tar.xz: OK` ([kernel.txt](../../results/firecracker/kernel.txt)). No `results/` file shows Firecracker's check; [firecracker/vm.txt](../../results/firecracker/vm.txt) has only its version. gVisor and the Debian archive: not pinned (§11.4). |
| The model key leaks | `deskbox agent` keeps the key on the caller's side and sends it only in `X-Api-Key` to the Messages API, with redirects off (D19). | Unit tests against a fake Messages API, run in CI. Never run with a real key (#10). |

### 11.4 What does not hold today

Each item names its path: a milestone that fixes it, or a decided limit in §14.

- **runc and crun share the host kernel.** A kernel exploit in such a sandbox is a host escape. Path: the
  default-runtime rule prefers firecracker, then runsc (§3.4); runc and crun stay available by flag.
- **chromium runs `--no-sandbox`.** A renderer exploit runs as the session user across the whole sandbox; the sandbox
  is the boundary (D3). Decided for v1 (§14).
- **The TCP API has no authentication, and it is the default.** Anyone with a shell on the host, or on the Mac through
  Lima's forward, can drive every session. deskboxd checks no Host, Origin or Content-Type header, so a page in a
  browser on the same machine could in principle POST `text/plain` to `/v1/sessions` with no CORS preflight, or read
  and drive sessions after a DNS rebinding to 127.0.0.1. Not tested. Path: the browser checks (milestone 6); the
  socket by default and no TCP listener (milestone 8).
- **Every allowed caller can drive every session** (D18). Path: v1 trusts every member of the `deskbox` group equally
  and says so; per-session owners are out of scope (§14).
- **Every request from the sandbox to a credential host gets the credential, pages included.** A credential host that
  echoes request headers shows the credential to the sandbox; only TRACE and TRACK are refused (D26). Path: stated in
  the threat model (milestone 6) and the caller-secret docs (milestone 9); scrubbing is a v2 path (§14).
- **deskboxd's proxy can read and change HTTPS to credential hosts,** and each sandbox's CA has no name constraints,
  since it is made before a claim (D26). v2 path (§14).
- **wss:// to a credential host fails:** intercepted HTTPS is HTTP/1.1 only (D26). v2 path (§14).
- **Credentials are minted fake tokens only.** A caller can't give a real one, so no agent can log in to the caller's
  own app, and the system-roots path for real hosts has no test. Path: caller secrets and the leak proof
  (milestone 9).
- **Plain-HTTP injection is on** (D5). Path: opt-in only (milestone 9).
- **What a hostile guest or sandbox can make deskboxd hold:** the guest's error text passes through up to 32 MiB per
  answer; demo's check for a painted text box decodes the guest's PNG with no size check; the proxy keeps net/http's
  1 MiB `MaxHeaderBytes`, so each request in flight can hold up to 1 MiB of deskboxd's memory; idle keep-alives to the
  egress socket don't count against the in-flight cap ([STATUS.md](../../STATUS.md), Next: the items on video capture,
  egress rates and idle connections, and `MaxHeaderBytes`). Hosts over 253 bytes are already refused, 403
  `not_allowlisted` before any lookup: no allow rule matches them (`validName` in `internal/egress/policy.go`). Path:
  milestone 6.
- **The caps are totals and a concurrency limit, not rates,** and an intercepted tunnel costs the budget nothing until
  its first request, though it holds a slot under the in-flight cap (D16, D26). Path: decided for v1; per-second rates
  are §14's named upgrade.
- **deskboxd does not refuse Yama scope 0.** At scope 0 a runc or crun sandbox can seize its PID 1
  ([ptrace-scope.txt](../../results/ptrace-scope.txt)), and only `vm/provision.sh` sets scope 1. Path: milestone 6.
- **The microVM's own limits:** the guest's filter is a denylist, not the container's allowlist (decided, §14);
  RLIMIT_NPROC stands in for pids.max (decided, D27 and §14); the VMM is not jailed (milestone 7, required if the
  verdict makes firecracker a default anywhere); `--allow-exec` opens vsock port 1026 (test-only: from milestone 8
  deskboxd refuses it with a TCP `--listen`, §8.2).
- **Snapshot clones share their template's userspace state:** chromium's random state, layouts, stack canaries and
  profile identifiers (D29, #34). The snapshot files hold the template's whole memory, root:kvm 0640, until deskboxd
  stops; each clone's VMM keeps an API socket in its 0700 sock dir. Path: `--snapshot` stays off by default, and the
  snapshot rule decides whether it ships (§7.5).
- **No test reaches for another sandbox's sockets or forges the control channel.** Path: milestone 6.
- **Fuzzing is shallow:** 30 s per target per change, and the corpus is not kept. Path: nightly fuzzing (milestone 6)
  and 24 h per target on the release code (milestone 11).
- **Downloads are not all pinned.** gVisor is "latest", with its hash from the same server; Firecracker's hash comes
  from its own release page; the Debian archive is not pinned; chromium never updates after the first image build.
  Path: the manifest (milestone 6), security updates (milestone 10).
- **On a Mac the VM mounts the checkout writable.** Path: the installed Mac VM has no host mount, and the dev VM mounts
  the checkout read-only (milestone 8).
- **No outside review.** Path: milestone 11.

### 11.5 Test-model limits

What the evidence can't show; these are not product limits.

- Every number comes from one Lima VM under nested virtualization, on a Mac that also runs other workflows' VMs.
  Timings move with the Mac's load ([results/README.md](../../results/README.md)). MicroVMs and clones are the
  slowest here; how much of that is the nesting is not measured until #16's bare-metal run.
  [faults.txt](../../results/firecracker/snapshot/faults.txt) times a clone's page faults inside the nested VM only.
- Tests reach only the stand-in. No test sends third-party traffic, so no real credential host and no real
  system-roots chain is exercised.
- No real model has driven a session (#10).
- The probes test known escape classes. They don't find unknown kernel or hypervisor bugs.
- No sandbox has run on amd64, and no CI job boots one.
- Density is swept with idle sessions, each holding one open page.

## 12. Failure modes

| Failure | What users see | Recovery |
|---|---|---|
| Xvfb or chromium exits in the guest | The guest's PID 1 exits and the sandbox ends (a microVM's kernel panics). The next action, screenshot or navigate gets 409 `sandbox exited: …`; deskboxd learns only at that call. | `POST …/reset` claims a fresh sandbox, or `DELETE` the session. |
| The guest sends garbage: a bad frame, an oversize message, a wrong ID | That call and every later one get 409; the sandbox is marked dead (D6). | Reset or delete. |
| The guest's own action fails | 400 with the guest's error text, today unbounded up to 32 MiB; capped at 4 KiB in milestone 6. | Fix the action and retry. |
| A bad hello, or none within 60 s | Create or reset gets 500. A failed runtime start or a missing hello carries the last 600 bytes of `guest.log`. A pool boot logs `pool: boot: …`. | The pool retries every 2 s on its own; the caller retries. |
| The pool is empty | The claim boots cold, with `timing.warm` false: a reset to first page request takes 375.48 ms p50 on runc against 47.31 warm, 1797.48 on runsc against 194.28, and 2680.09 on firecracker against 317.47 ([runc](../../results/runc/bench-pool0.json), [runsc](../../results/runsc/bench-pool0.json), [firecracker](../../results/firecracker/bench-pool0.json)). | The pool refills after `--refill-delay`. |
| A pool sandbox died before its claim (not seen in `results/`) | It is still handed out. A create with a URL fails its navigate (409) and the session is deleted; one without a URL succeeds, and its first action gets 409. A reset whose navigate fails returns 409, and the old sandbox and its slot leak. | Reset again, or delete. The leak lasts until the next deskboxd start; milestone 6 fixes it. |
| Too many sessions, or no free slot | 429 `session limit reached` | Delete sessions, or raise `--max`. |
| A crashed client leaves its sessions | They hold their slots until deleted or until deskboxd restarts; four of them block a default `--max` of 4. | Delete them. Idle and lifetime limits: milestone 9. |
| A refill starves at weight 1 while sessions keep every vCPU busy | The refill can pass the guest's 20 s X wait or the 60 s hello wait; claims boot cold meanwhile. Not measured. | The pool retries every 2 s. |
| A sandbox cgroup outlives its processes' kill | Nothing, as a rule: teardown writes `cgroup.kill`, waits up to 5 s for `populated 0`, then removes the cgroup (D12). A cgroup still populated after 5 s is logged and stays. | The next start removes empty leftovers. e2e fails on any leftover: 0 left on every runtime ([runc](../../results/runc/cgroups-left.txt), [crun](../../results/crun/cgroups-left.txt), [runsc](../../results/runsc/cgroups-left.txt), [firecracker](../../results/firecracker/cgroups-left.txt)). |
| deskboxd crashes or is killed | Every session is gone (404). Firecracker VMMs die at once ([vmm.txt](../../results/firecracker/vmm.txt), #4's run: 0 a second after `kill -9`). Containers keep running, with no egress, until the next start on the same runtime. A `--snapshot` run's snapshot files, the template's whole memory, stay on disk. | The next start on the same runtime kills the leftover sandboxes and removes their dirs and empty cgroups; a firecracker start kills the processes of every `dbx-*` cgroup. A start on another container runtime leaves the old containers running. The snapshot files go only at the next start with `--snapshot`. The crash gate tests a start on another runtime and one without `--snapshot` (milestone 10). |
| deskboxd stops or upgrades | Every session ends at once: the servers get 5 s, then every sandbox is torn down. | Recreate sessions. Drain with 503 for new creates: milestone 10. |
| A fast restart on a Mac | Lima's forwarder once dropped port 18170, and the Mac lost the API. | `vm/deskboxd.sh start` waits 1 s after a stop. The socket forward replaces it in milestone 8. |
| An old deskboxd still shutting down beside a new one | Nothing: each deskboxd keeps its snapshot in a dir of its own (`run-<pid>`), so neither removes the other's (D28). | `vm/deskboxd.sh stop` waits 30 s, then sends SIGKILL. |
| Host memory runs low (containers) | No start check. A sandbox is capped at 1 GiB with no swap. An OOM kill inside it crashes a page, or ends the sandbox (next call 409) if it hits Xvfb or the browser process. In the 6 GiB VM, #31's sweeps stopped above 20% available at 20 runc and 15 runsc sessions; crun's sweep, #13's on #13's code, went to 19.9% at 22 (§6.6). | Lower `--max`. Free-disk and memory checks: milestone 8. |
| The microVM memory budget does not fit | deskboxd refuses to start: 4 sessions and a pool of 1 need 5760 MiB of the VM's 5927 (D27). A retake's template is one microVM more, and is not counted. | Lower `--max`, `--pool` or `--memory`. |
| A clone's first page is slow in the nested Lima VM | On #5's code, 6597.75 ms p50 from a cold create ([bench](../../results/firecracker/snapshot/bench-pool0.json)), a restore beside another busy clone 20.9 s p50, and pool refills failing at 60 s ([results/README.md](../../results/README.md), Firecracker snapshots). On #5's and #6's code alike the demo stops at "text box never painted". | `--snapshot` stays off by default; the snapshot rule decides on bare metal (§7.5). |
| A clone's DevTools is slower than navigate's 2 s | The guest types the URL; in a slow clone the first key can be lost, and the page never comes ([typed-url-lost.txt](../../results/firecracker/snapshot/hygiene/typed-url-lost.txt)). | The guest attaches again within 30 s after a restore, before its hello. Reset if it still happens. |
| The DevTools first exchange fails at boot (5 s) | The sandbox types every URL for its life; `timing.devtools` is false, and demo fails on it. | Reset for a fresh sandbox. |
| A snapshot retake fails | Restores go on from the snapshot before. With none under 30 minutes old, boots fail with the latest attempt's error. | Retries every 2 s. |
| A clone's kernel logs no VMGenID reseed within 10 s, or its log can't be read | The restore fails at once, and the create or reset errors. A kernel or VMM without VMGenID fails every restore, closed by design (D29). | deskbox's kernel build pins `CONFIG_VMGENID`, so its kernel has the driver. With another kernel or VMM, use one that has VMGenID. |
| Egress over the caps | 429 `conn_limit`, or 403 `byte_limit`; a connection that crosses the cap is cut there; the browser shows "Blocked by deskbox egress policy". | A new session: the byte budget lasts across resets. |
| A host off the list, or a name with a private answer | 403 with `not_allowlisted`, `non_public` or `no_such_name`, and the refusal page. | Create a session that allows the host. Names that resolve to private addresses are refused by design (§14). |
| An upstream answers garbage, or a status under 100 | 502 `bad_response`; the log keeps the injected header, since the request went out (D15). | None needed. |
| A credential host's certificate does not verify | 502 `upstream_cert_invalid` | Fix the host's certificate or the system roots. |
| A recording gap over 1000 ms | demo fails "recording held its rate". On Firecracker this is flaky: 1 of 3 passes in #31's run failed it behind a 1.5 s reset ([e2e.txt](../../results/e2e.txt)), and #5's regression run once behind a 1.1 s navigate. | Rerun. Capture independent of actions is out of scope for v1 (§14). |
| The client reads an incomplete egress log | `EgressJSONL` errors; it never returns a shorter log (D17). | Retry. |
| `deskbox agent` is interrupted | Ctrl-C ends the run and deletes the session it created; a second Ctrl-C exits at once. | None needed. |
| The socket's path or dir modes are unsafe | deskboxd refuses to start and names the dir (D18, [api-socket.txt](../../results/api-socket.txt)). | Fix the mode. |
| Yama ptrace scope 0 on the host | Nothing refuses today; a runc or crun sandbox can seize its own PID 1 ([ptrace-scope.txt](../../results/ptrace-scope.txt)). | Set scope 1. deskboxd refuses to start at scope 0: milestone 6. |
| A stranger's host lacks a runtime: no runc, crun or runsc binary, or for firecracker no VMM, kernel, image or guest | deskboxd does not start: it exits with that error (§2.7). | Install what it names. `deskboxd check` lists every missing requirement at once: milestone 8. |
| A stranger's host lacks another requirement: cgroup v1, a wrong image hash, a full disk, no `/dev/kvm` or a root-owned one | Today deskboxd starts, a sandbox fails at boot with the runtime's error, and `/healthz` still says ok. | `deskboxd check` names each failure, and `/healthz` says not ready: milestone 8. |
| The first `deskbox demo` after an install (designed) | `connect: permission denied` on the socket: the installer added the user to the `deskbox` group, which takes effect only at the next login. | `newgrp deskbox`, or log out and back in. The quickstart states this step, and its timed run includes it (milestone 8). |
| The installer meets a bad hash or signature (designed) | `install.sh` stops before it writes anything, and names the file that failed. | Download the release again. If it fails again, report it privately (SECURITY.md). |
| An upgrade's new version won't start (designed) | `/healthz` gives no answer or says not ready, with the error. | `install.sh --rollback` goes back to the previous version (milestone 10). |
| On a Mac, the VM or the socket forward doesn't come up (designed) | The CLI can't reach the socket; `deskbox doctor` names the failing part: Lima's version, the VM, or the socket. | `limactl start deskbox`, then `deskbox doctor` again (milestone 8). |
| A caller secret file is missing, unreadable or empty (designed) | `403 credential_unavailable`; nothing is sent without the secret. | Fix the file (milestone 9). |
| Apple's Virtualization framework stops the VM | The run dies (`VirtualMachineStateError`), seen once at a load of 34-41 ([vm-crash.txt](../../results/firecracker/vm-crash.txt)). | Rerun. The cause is not known. |
| Heavy load on the Mac from other VMs | Timings move a lot; at a load of 47-58 a gVisor page never loaded and e2e failed ([e2e-contended.txt](../../results/e2e-contended.txt)). | Wait for the load to fall, then rerun. The evidence in `results/` was taken that way, by a wrapper outside the repo (§10.5); `hack/e2e.sh` checks no load. |
| The Mac's free memory is under 25% | `vm/up.sh` waits ("free memory N% < 25%, waiting"). | Wait, or free memory. |

## 13. Build order and gates (about 72-100 engineer-days of required work; about 14-20 weeks for one engineer)

**Milestones 1-5 results (2026-12-01).** Every item of milestones 1-5's gates passed, on files under `results/` or,
where the gate says so, on tests in CI. They were built in parallel before any gate was written, so their gates
restate each issue's done-when and its evidence. Most of it is #31's run on `b93bb1e` and #6's on `d8b05d8`. Items
last measured on older code are marked "not re-run on main's code": #6 (`1478839`) changed the guest, verify, the
session manager and the wire format, and #6's own run covers Firecracker only.

- **1. Faster, steadier reset** (#1, #2, #3): warm reset to first page request p50 47.31 ms on runc and 42.08 ms on
  crun, n=20; runsc's warm p95 441.94 ms ([runc](../../results/runc/bench-pool1.json),
  [crun](../../results/crun/bench-pool1.json), [runsc](../../results/runsc/bench-pool1.json)); `devtools_counts` 20
  and 20 in every bench (#31's run). Only PID 1 and the browser process hold the pipe, on runc, crun and runsc in #1's
  run on `ab28d80` ([devtools-path.txt](../../results/devtools-path.txt)); refills at weight 1 and claims at 100 in
  #2's run ([pool-weights.txt](../../results/pool-weights.txt)); neither re-run on main's code. The fuzz item is done
  in CI (`.github/workflows/fuzz.yml`); no `results/` file holds a run yet.
- **2. Firecracker backend** (#4, #5, #6): demo 17/17, verify 27/27, probes 23/23, one non-root VMM, 0 cgroups left
  (§7.4, #31's run). 0 VMMs a second after `kill -9`, in a run from #4's first day, before #5 added template and clone
  VMMs with API sockets ([vmm.txt](../../results/firecracker/vmm.txt)); not re-run on main's code. Restore 1951.2 ms
  p50 against 2065.2 ms for boots, on #5's code (`76f1552`), before #6 added the clock set, the seed and the reseed
  wait to each restore ([hello-ab.txt](../../results/firecracker/snapshot/hello-ab.txt)); on main's code only restore
  to hello was measured, 3470.9 ms p50 with no boot arm (n=10, load 20-23,
  [hello-snapshot.txt](../../results/firecracker/snapshot/hygiene/hello-snapshot.txt)). Clones 29/29, and 29/29 after
  a retake, on #6's code ([verify](../../results/firecracker/snapshot/hygiene/verify.json),
  [retake](../../results/firecracker/snapshot/hygiene/retake/verify.json)).
- **3. Egress and credentials** (#7, #8, #9): verify 26/26 on the containers and 27/27 on firecracker (§5.6, #31's
  run); `200 200 000 403 403 403 000 000` in #8's run ([egress-caps.txt](../../results/runc/egress-caps.txt)); p=0.44
  in #8's A/B on `a6525bb` ([caps-ab](../../results/runsc/caps-ab/ab.txt)), not re-run on main's code; `06-https.png`
  on all four runtimes (§5.6). Rebinding, redirects, the old credential refused after a reset and the generation on
  each log line are unit tests in CI (`internal/egress`, `internal/session`, `internal/api`, `internal/client`), with
  no `results/` file.
- **4. Recording, socket API and evidence** (#11, #12, #31): 4.00-4.35 fps, longest gap 369 ms, 0 dropped, in each
  runtime's kept pass (§9.2). The gap check is flaky on Firecracker: it failed 1 of 3 passes in #31's run, and once in
  #5's regression run. [api-socket.txt](../../results/api-socket.txt) is #12's run. `N=20 hack/e2e.sh runc crun runsc
  firecracker` ran on `b93bb1e` ([e2e.txt](../../results/e2e.txt)), and
  [results/README.md](../../results/README.md) was regenerated from it.
- **5. Density, tracing, hardening** (#13, #14, #15): 20 runc sessions at 209.7 MiB and 15 runsc sessions at 272.8 MiB
  in #31's sweeps (§6.6); `150000 100000` in every sandbox of #13's 1.5-CPU sweeps (§3.3); all spans and "all checks
  passed" ([trace-check.txt](../../results/trace-check.txt), #31's run); p=0.72 and 0.87 in #14's A/B, which compared
  `1460e23` with `52ffb91` ([trace-ab](../../results/runsc/trace-ab/ab.txt)), not re-run on main's code; 23/23 probes
  on all four runtimes (#31's run) and the scope-0 escape on runc and crun (#15's run, §3.3).

Not run: any sandbox on amd64 or bare metal, any CI job that boots a sandbox, a real model, an install on a clean
machine, and an outside review. Every gate from milestone 6 on is open.

**Rules.**

- From milestone 6 on, each gate must pass before the next milestone starts. Milestones 1-5 were built in parallel,
  and their gates were written afterwards from what they delivered.
- This plan sets each GitHub milestone's description to `Gate:` and its Gate cell below, word for word. Until a
  milestone's description is set, this table is its gate.
- A milestone closes when its gate passes and its issues are closed, or moved with a reason.
- Inside a milestone, issues run in parallel where their order allows.
- Milestone 7's rules decide three things: the default runtime per platform (§3.4), whether `--snapshot` ships,
  opt-in (§7.5), and whether the VMM jail is required (§7.6: it is if the verdict makes firecracker a default
  anywhere).
- A failed check is reported, not hidden. A pass that is run again keeps the failed one beside it in its log, as
  `results/e2e.txt` does.

**Effort.** Effort is focused engineer time. The owner's hands-on time is listed apart. The owner's steps, the PC,
the nights of fuzzing, the review and the testers set the calendar.

| Order | Milestone | Build | Gate | Effort |
|---|---|---|---|---|
| done | 1. Faster, steadier reset | Navigate the browser without the keyboard (#1); pace warm-pool refills behind active sessions (#2); fuzz the host-guest framing, proxy parsing and allow rules (#3) | warm reset to first page request p50 under 100 ms on runc (47.31 ms) and crun (42.08 ms), n=20; gVisor warm reset p95 under 1 s (441.94 ms); every create and reset opens its page over DevTools (20 of 20 per bench), and only PID 1 and chromium's browser process hold the pipe; a pool refill boots at cpu.weight 1 and its claim raises it to 100; 4 fuzz targets run 30 s each on every pull request and weekly. Evidence: results/{runc,crun,runsc}/bench-pool1.json, results/devtools-path.txt, results/pool-weights.txt; .github/workflows/fuzz.yml. | Done |
| done | 2. Firecracker backend | Boot a microVM session (#4); snapshot and restore per session (#5); clone hygiene after snapshot restore (#6) | --runtime firecracker passes demo 17/17, verify 27/27 and 23/23 escape probes, its VMM runs as an unprivileged host uid, and 0 cgroups are left; the guest kernel is kernel.org 6.18.62, sha256-pinned, with Yama; 1 s after kill -9 of deskboxd no VMM is left; --snapshot restore to the guest's hello has a lower p50 than a boot (1951 against 2065 ms, alternated, n=20 each); two clones of one snapshot each log one VMGenID reseed, differ in UUIDs, boot IDs and urandom bytes, and read deskboxd's clock within 5 s: verify 29/29, and 29/29 after a retake. Evidence: results/firecracker/, results/firecracker/snapshot/hello-ab.txt, results/firecracker/snapshot/hygiene/verify.json, results/firecracker/snapshot/hygiene/retake/verify.json. | Done |
| done | 3. Egress and credentials | HTTPS credential injection with a per-session CA (#7); egress abuse tests: rebinding, redirects, rate caps (#8); export the egress log as JSON Lines (#9) | verify on every runtime: an off-list host, CONNECT to it and an allowed host on another port get 403, the sandbox has loopback only and no DNS, and a direct connection to the VM fails; tests show DNS rebinding and off-list redirects fail; a 4096-byte budget gives 200 200 000 403 403 403 000 000; a permutation test finds no reset-time cost from the caps at p<0.05 (p=0.44, n=20 per arm); HTTPS to a credential host chains to the sandbox's own CA with a live minted credential, no private key or credential is in the sandbox, other hosts stay opaque tunnels, and a reset brings a new CA and a live credential, with the old one refused (a unit test); every egress log line carries its generation. Evidence: results/<runtime>/verify.json, results/<runtime>/demo/06-https.png, results/runc/egress-caps.txt, results/runsc/caps-ab/ab.txt; egress and session tests in CI. | Done |
| done | 4. Recording, socket API and evidence | Session recording: video and action trace (#11); API authentication for non-loopback use (#12); refresh results after the roadmap work (#31) | demo --record keeps a GIF and an action trace with no gap over 1000 ms on all four runtimes (4.00-4.35 fps, longest gap 369 ms, 0 dropped); the API on a Unix socket serves root and a uid in --allow-gid's group, a uid outside it fails at connect(2), and with the socket chmod 0666 by hand it gets 403 and a log line per request, OPTIONS * included; N=20 e2e of runc, crun, runsc and firecracker ran on one commit, and results/README.md was regenerated from it. Evidence: results/<runtime>/demo/demo.json, results/api-socket.txt, results/e2e.txt, results/README.md. | Done |
| done | 5. Density, tracing, hardening | Density sweep and CPU caps (#13); per-session tracing (#14); escape probe suite per runtime (#15) | runc and gVisor density sweeps stop before VM memory available falls under 20% (20 runc sessions at 209.7 MiB each, 15 gVisor at 272.8 MiB), counting Pss once per address space; --cpus 1.5 gives every sandbox cpu.max 150000 100000; every traced create and reset has all 11 spans, and the API's timings match them; a permutation test finds no tracing cost at p<0.05 (p=0.72 and 0.87, n=20 per arm); all 23 escape probes get their expected refusal on all four runtimes, and at Yama scope 0 the ptrace probe escapes and verify fails on runc and crun. Evidence: results/{runc,runsc}/density-sweep.json, results/{runc,crun,runsc}/density-sweep-cpus1.5.json, results/cpu-cap-nproc.txt, results/trace-check.txt, results/runsc/trace-ab/ab.txt, results/<runtime>/probes.json, results/ptrace-scope.txt. | Done |
| 6 | 6. Isolation under attack | Pin every upstream download in one manifest; containers on amd64; the e2e suite on any Linux host, without Lima; container e2e and the attacks in CI on amd64 and arm64; no silent skips; a kept fuzz corpus, nightly fuzzing and the cdp targets; network escape, proxy, page and cross-sandbox attacks; bounds on what a hostile guest can make deskboxd hold; the reset-leak fix; the noisy-neighbor test; browser checks on the TCP API; the Yama refusal; the threat model; docs lint; backing or removing the numbers with no file; the stand-in task with a real key (the owner's); the final check run | on all four runtimes every attack gets its listed refusal: UDP and QUIC; raw IPv4 and IPv6; DNS to any resolver; a host abstract socket; IP literals in CONNECT or absolute form; request smuggling; a page's WebRTC, DNS-over-HTTPS, fetch, XHR, WebSocket and iframes to off-list names; a forged control connection; another sandbox's sockets; storage or service workers kept across a reset; 32 MiB of guest error text returns at most 4 KiB; over 64 KiB of request headers gets 431; 10 resets with a failed navigate leak no sandbox, cgroup or slot; beside a fork bomb, memory hog and CPU spin, a neighbor's warm reset p50 is under 2x its p50 alone; a foreign Host, any Origin or a text/plain body gets 403; runc and crun refuse Yama scope 0; an unpinned or flipped-byte download fails; containers pass it in CI on both arches; docs lint passes; results/fuzz/ has a nightly run per target; each threat-model claim has a test. Evidence: results/<runtime>/attacks.json, results/{security,ci,fuzz}/. | 16-21 days (15-19 after the design PR, #35). Owner: about 35 minutes (the stand-in task with a real key, 30; a required check, 5). |
| 7 | 7. Bare metal and a real model | Firecracker on amd64; a KVM probe and Firecracker e2e in CI on amd64; gVisor's KVM platform as an option; one command for the bare-metal run; a parallel bench; fixture pages and a 10-task agent suite; CJK and emoji fonts; the snapshot and default-runtime rules written down before the run; the verdict applied; the VMM jail, if the verdict needs it; the market check; #16, #34, and #10's 10 fixture tasks | on an x86 PC with KVM, demo, verify, the probes and the attacks pass for runc, crun, runsc (systrap and kvm), firecracker and firecracker --snapshot, with N=20 benches, density sweeps, and 4 and 8 parallel creates and resets with 0 failures; firecracker passes the same in CI on amd64, or results/ci/kvm-probe.txt shows no /dev/kvm there; the snapshot and default-runtime rules were in DECISIONS.md before that run, and results/x86/verdict.txt applies them; if firecracker is a default anywhere, each VMM is chrooted to its kernel, initrd, drive and sockets; a real model runs the 10 fixture tasks on the PC's default runtime, graded from the stand-in record, with no API 5xx or 409, dead sandbox or refused allowlisted host, and the key in no file; on the PC, E2B Embed's install to first screenshot, new desktop to first page request, credential path and deskbox's network attacks in it are recorded, and Anthropic's demo is timed the same way. Evidence: results/{x86,ci,agent,baselines}/. | 9-12 days, plus 2 (the VMM jail) and 1-3 (#34) if the verdict needs them. Owner: about 4 hours (the PC, 2 plus a Debian install; the fixture tasks, 1; the baselines, 1). The owner's PC sets the calendar. |
| 8 | 8. Install and first success | Measure the quickstart's floor; versions and build stamps; images and guest kernels built in CI per arch; candidate builds signed with a throwaway key; deskboxd under systemd with cgroup delegation and a config file; the socket API by default and clients over it; no test listener on a default install; `deskboxd check`, `deskbox doctor` and readiness; the Linux installer and uninstaller; the macOS install through Lima with no host mounts; install tests on fresh hosts; the quickstart timed on clean machines; outside testers on a CI candidate | the quickstart's floor is measured first and fits 5 minutes at 100 Mbit/s; on fresh ubuntu-26.04 runners (amd64 and arm64) and a Mac account that never ran deskbox, the quickstart installs a CI-built candidate and deskbox demo saves its first screenshot within 5 minutes, with the download speed recorded; deskboxd runs under systemd with its sandbox cgroups under the unit; a default install has no TCP listener, and a uid outside the deskbox group gets EACCES at connect(2); the installed Mac VM's Lima config has no mounts; the installer refuses a flipped byte or another key's signature before it writes anything; a second install changes nothing; uninstall leaves no unit, group, /var/lib/deskbox or cgroup; deskboxd check names each missing requirement and exits non-zero, and /healthz says not ready, with the error, while the image is missing. Evidence: results/install/, results/quickstart/. | 16-21.5 days. Owner: about 2 hours (a clean Mac account, 30 minutes; a required check, 5; the artifact and GPL source choices, 20; the early testers, about 1 hour), plus finding 3 testers. The measured floor sets the calendar. |
| 9 | 9. API v1, clients and credentials | Stable error codes; the OpenAPI spec, checked against the handler; the compatibility promise and a spec diff in CI; the public Go module and client; the Python client; the driver for the SDK's computer-use toolset; CLI session commands; caller secrets on HTTPS only, failing closed; the proof that a caller's secret leaks nowhere; idle and lifetime limits | api/openapi.yaml matches every /v1 route both ways, and each example gets its documented status from the real handler; every error answer carries a code from an append-only list; CI fails on a removed path, field, enum value or code; go install of the CLI and an import of the Go client work from outside the module; the Python client and its computer-use toolset driver pass in CI and drive a scripted fixture task over the socket against a fake Messages API; a caller's secret reaches a local HTTPS upstream checked against the system roots and appears in no log, egress log, trace, API answer, sandbox file or results/ file; a missing secret refuses the request; plain-HTTP injection is off unless asked; an idle session is gone, cgroup included, within 10 s of its limit. Evidence: results/clients/, results/credentials/, results/ops/ttl.txt. | 11.5-16.5 days. Owner: none. |
| 10 | 10. Signed releases and updates | Reproducible binaries and tarball; SBOM and license notices; the signed release pipeline (CI drafts and attests, the owner signs); upgrade, rollback and drain; security updates for chromium, the image, the kernel, Firecracker and gVisor; the crash recovery gate, with a start that cleans up whatever the runtime and flags; logs that name the session; the security policy for releases; an image vulnerability scan (optional, not a gate item) | two builds of one commit, in CI and on the owner's Mac, give byte-identical tarballs per arch; every binary and image has an SBOM whose chromium version matches the image's, and a notices file gives every package a license and a source link; a dry-run release signed with a throwaway key passes minisign -V, with nothing tagged, attested or published; install N-1, start a session, install N: it drains, /healthz shows N, --rollback returns to N-1, and demo passes after each step; a watch job names a newer chromium than the manifest's, and an image update moves new sessions while a live one keeps working; SIGKILL of deskboxd during a create, a reset and a snapshot retake leaves no sandbox, VMM, cgroup or snapshot file 30 s after a restart on the same runtime, on another one, or without --snapshot; every log line of a create, reset and delete names its session. Evidence: results/release/dry-run/, results/ops/. | 9-13.5 days, plus 0.5-1 of optional work. Owner: about 1 hour (the key; the update target; booking the reviewer). |
| 11 | 11. Benchmark and first release | Guides; README, STATUS and the roadmap matching the release; CONTRIBUTING.md, a code of conduct, a triage page and an install-problem template; 24 h of fuzzing per target on the release code; v1.0.0-rc.1, then an rc from the release commit after the fixes, then v1.0.0; the outside security review of the candidate; outside testers on the quickstart; the release benchmark on the release commit; the quickstart from the last rc, timed on clean machines | from the signed v1.0.0 artifacts, or an rc whose commit and SHA256SUMS equal v1.0.0's, the quickstart saves a first screenshot within 5 minutes on a Mac account that never ran deskbox, a fresh ubuntu-26.04-arm runner, and fresh Ubuntu 26.04 and Debian 13 amd64 hosts, recording the download speed; on the release commit, N=20 benches, density sweeps and the parallel bench are measured in the Lima VM and on the x86 PC, each with its load; each fuzz target has 24 h on the release code with 0 crashes; docs lint finds a results/ file for every speed, density, safety or ease number; an outside review is in results/security/, every finding has an issue, and none rated high or critical is open; of 3 outside testers on rc.1, 2 reached a first screenshot within 10 minutes and 1 drove sessions from their own code; v1.0.0 is signed with the owner's key, and every artifact passes minisign -V and gh attestation verify. Evidence: results/{quickstart,x86,fuzz,security}/, results/release/1.0.0/. | 10.5-16 days, of which fixes after the review are 2-5, a guess. Owner: about 4-5 hours, plus finding a reviewer and 3 more testers. The reviewer's slot, the testers and the nights of fuzzing set the calendar. |

Total: about 72-100 engineer-days of required work, about 14-20 weeks of focused time for one engineer. Add 3-5 days
that depend on milestone 7's verdict, and 0.5-1 day of optional work. The owner's hands-on time is about 12-13 hours,
plus finding a reviewer and 6 testers. The kill test, with its three checks and the course changes, is in
[PLAN.md](PLAN.md).

**Order of work.**

1. Pin the downloads, then amd64 containers and e2e on any Linux host, then CI on both arches. The attacks run beside
   them; the final check run is last.
2. Firecracker on amd64 and the bare-metal script, then #16 on the PC, then #34 and the verdict (and the VMM jail if
   it is required). The fixture pages, then #10's fixture tasks. The market check after the owner's yes.
3. The quickstart's floor (the time and bytes of each install step on a clean cache), then images in CI, then
   candidates, then the Linux installer, then the Mac install and the install tests, then the timed quickstart and
   the early testers.
4. Error codes, then the spec, then the compatibility check. The Python client, then the toolset driver.
5. Reproducible builds, then the signing pipeline. Upgrade and drain, then security updates.
6. rc.1, then the review and the testers at once. Then the fixes, and an rc from the release commit. Then, on that rc,
   the timed quickstart, the release benchmark and (if the fixes touched fuzzed code) the fuzzing again. Then v1.0.0,
   from that rc's commit.

The owner's preparation is not milestone work: setting up the x86 PC for #16 can happen during milestone 6, and must
be done when milestone 6's gate passes, or milestone 7 waits. The stand-in task with a real key is milestone 6 work,
an issue of its own that needs the owner.

**Where the evidence goes.** Each new text file keeps the command and its output, with the commit, the date and the
machine's load in its header. This is a rule from milestone 6 on; some older files lack the load or the commit
(§2.6).

| Path | Written by | Holds |
|---|---|---|
| `results/<runtime>/` | `hack/e2e.sh` in the Lima VM; the density files `hack/density.sh` | demo, verify, probes, attacks, benches, traces, density, fixture compatibility |
| `results/ci/<arch>/<runtime>/` | milestones 6 and 7 | one CI run per arch, copied |
| `results/ci/kvm-probe.txt` | milestone 7 | `/dev/kvm` on each runner type |
| `results/security/` | milestones 6 and 11 | the noisy neighbor, the API browser checks, the Yama refusal, the outside review |
| `results/fuzz/<target>.txt` | milestones 6 and 11 | hours, executions, corpus size and crashes |
| `results/x86/` | #16, through the bare-metal script | the bare-metal runs and `verdict.txt` |
| `results/agent/` | milestone 6's stand-in run; #10 | real-model runs and the task suite |
| `results/baselines/` | milestone 7 | other products, timed on the same PC |
| `results/install/` | milestones 6 and 8 | pins, the floor, versions, systemd, listeners, checks, installs |
| `results/quickstart/` | milestones 8 and 11 | timed transcripts |
| `results/clients/` | milestone 9 | client runs |
| `results/credentials/` | milestone 9 | caller secrets and the leak checks |
| `results/ops/` | milestones 9 and 10 | idle limits, drain, upgrade, image update, crash, logs |
| `results/release/<version>/` | milestones 10 and 11 | reproducibility, SBOM, notices, signature checks |

## 14. Out of scope for v1 (decided)

Hosts and scale:

- More than one host (a scheduler, a cluster, Kubernetes): v1 is one host; scale-out is a different product.
- A hosted service: deskbox is self-hosted.
- Sessions that survive a deskboxd restart; pause and resume: sessions live in memory by design, and a stop drains,
  then ends them (§6.7).
- Hosts we can't test: Windows, Intel Macs, SELinux distributions (Fedora) and arm64 bare metal have no test machine.

Callers and the API:

- Callers who distrust each other on one host (per-session owners): v1 trusts every member of the `deskbox` group
  equally and says so. Owners can be added later without breaking the API.
- A remote TCP API, or mTLS: remote callers use `ssh -L` to the socket, and TCP stays loopback-only (D18).
- Other vendors' action sets, `zoom`, and modifier keys on a drag (D19): v1 follows Anthropic's computer-use tool,
  and the action set grows by adding.
- A TypeScript client and an MCP server: the Go and Python clients, plus HTTP over the socket, cover v1. Both can come
  later without a break.
- Per-session screen size and labels: the pool boots one size.
- A metrics endpoint, and an egress audit file that outlives its session: logs that name the session and the in-memory
  egress log cover v1.

The desktop:

- A full desktop (a window manager, office apps, sudo, OSWorld-style images or providers): v1 is one chromium on Xvfb.
  Each extra app widens the attack surface and the image.
- Files into or out of a session: a new data path across the boundary, with no v1 task that needs it.
- A live view (VNC, noVNC, WebRTC): it needs a new listener. `deskbox demo --record` keeps a GIF and a trace.
- mp4 recording, and capture independent of actions: mp4 needs ffmpeg in the image (D22).
- Warming each pool browser with a first navigate: the containers' warm resets meet the default-runtime rule's 1 s
  p95 target (gVisor's p95 is 441.94 ms in #31's run, [bench](../../results/runsc/bench-pool1.json)). Firecracker's
  did in #31's run (426.48 ms) but not in #6's regression run (1779.53 ms, N=10, §3.4); if the bare-metal run shows
  the same, milestone 7 reopens this.
- GPUs, audio, Windows or macOS guests: browser tasks don't need them.

Egress and credentials:

- Per-second egress rates (a token bucket): totals and an in-flight cap bound abuse (D16). The token bucket is the
  named upgrade.
- HTTP/2 and WebSocket inside intercepted HTTPS: wss:// to a credential host fails, and the threat model says so
  (D26). Each is a v2 path.
- Name constraints on the per-sandbox CA: the CA is made before a session claims the sandbox (D26). A v2 path.
- Scrubbing secrets that an upstream echoes back: the threat model states the limit. A v2 path.
- Upstream HTTP proxies and split-horizon DNS: names that resolve to private addresses are refused by design (D4).
  Both are documented as unsupported.

Isolation inside the sandbox:

- chromium's own sandbox inside the deskbox sandbox: it needs user namespaces, which the filter denies (D3). The
  container or the microVM is the boundary.
- An allowlist seccomp filter in the microVM guest: the guest's own kernel is the boundary. The denylist covers the
  probed calls the container profile refuses outright, except socket families, and the guest kernel's own checks
  refuse the rest of the probes (D27, §7.1).
- A pids cgroup inside the microVM guest: the session user owns every task in it, so its RLIMIT_NPROC counts the same
  tasks, and a fork bomb stops at 1024 as in a container (D27).
- Huge pages (userfaultfd) for clone memory: this matters only if snapshots ship, and the snapshot rule decides
  (§7.5).

Release and channels:

- Reproducible images and kernels: 3-5 days, with real risk. Images are built in CI, signed and listed in an SBOM, and the
  docs say they are not reproducible.
- Package channels that need accounts (an apt repository, a Homebrew tap, PyPI, npm, Apple notarization): each needs
  an account, which only the owner can open. GitHub Releases, `go install` and `pip install git+…` cover v1. The owner
  may still open one (PLAN.md, Needs you).
