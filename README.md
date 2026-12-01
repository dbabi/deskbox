<p align="center"><img src="mascot/banner.png" alt="deskbox banner: Dex, a pixel-art CRT monitor with an unplugged plug, next to the wordmark" width="640"></p>

<p align="center">
  <a href="https://github.com/dbabi/deskbox/actions/workflows/ci.yml"><img src="https://github.com/dbabi/deskbox/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/dbabi/deskbox" alt="License: Apache-2.0"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/dbabi/deskbox" alt="Go version"></a>
  <a href="docs/Roadmap.md"><img src="https://img.shields.io/badge/status-early%20alpha-orange" alt="Status: early alpha"></a>
  <a href="results/README.md"><img src="https://img.shields.io/badge/runtimes-runc%20%7C%20crun%20%7C%20gVisor%20%7C%20Firecracker-2fbfa8" alt="Runtimes: runc, crun, gVisor, Firecracker"></a>
</p>

# deskbox

> [!WARNING]
> **Early alpha.** Tested only in a Lima VM on one Mac, with fake credentials and a local stand-in web app. The TCP
> API has no authentication and listens on loopback only; `--socket` serves it on a Unix socket to the callers you
> allow. Do not point it at anything that matters.

[Results](results/README.md) · [Decisions](DECISIONS.md) · [Roadmap](docs/Roadmap.md) · [Security](SECURITY.md) · [Mascot](mascot/README.md)

A disposable Linux desktop with a browser, for computer-use agents. An agent drives it through a small HTTP API that
takes Anthropic's computer-use tool input as is (`screenshot`, `left_click`, `type`, `key`, `scroll`, ...). Every
session:

- starts from a clean image: one read-only rootfs shared by all sandboxes, all writable state on tmpfs
- has no network: its only way out is a Unix socket to a proxy that enforces the session's egress allowlist
- has its own credential, minted per session and added by the proxy on HTTP and HTTPS, so the secret never enters
  the sandbox
- resets in about 45 ms at the median (0.2 s under gVisor, 0.3 s in a Firecracker microVM), by swapping in a
  pre-booted sandbox from a warm pool and opening the page over the browser's DevTools pipe

Measured numbers, with the commands that made them, are in [results/](results/README.md).

## How it works

```
 Mac (127.0.0.1:18170) ── Lima VM "deskbox" (vz) ─────────────────────────────────────────────────────
                          deskboxd (root)
                            API :18170 ─ session manager ─ warm pool
                            egress proxy (one per sandbox) ── allowlist, pinned dial, credential injection,
                                                              TLS for credential hosts with the sandbox's own CA
                            stand-in upstream :18171 http, :18172 https (app.deskbox.test, other.deskbox.test)
                               │ ctl.sock     │ egress.sock      (per-sandbox Unix sockets, bind-mounted in)
                          ┌────┴──────────────┴─────────────────────────────┐
                          │ sandbox: OCI container (runc | crun | runsc)     │
                          │  userns, netns with lo only, seccomp, no caps    │
                          │  deskbox-guest (PID 1) ─ Xvfb ─ chromium         │
                          │   actions via XTEST/GetImage; :3128 -> egress    │
                          └──────────────────────────────────────────────────┘
```

With `--runtime firecracker` the sandbox is a Firecracker microVM instead: no network device, the same guest as its
init, a guest kernel built from pinned sources (`image/build-kernel.sh`), and vsock in place of the two sockets
(Firecracker maps the guest's vsock ports onto them). With `--snapshot` too, deskboxd boots one microVM, snapshots it
once it is idle, and restores every sandbox from that snapshot, so clones share its memory pages; under this Mac's
nested virtualization a restore takes about as long as a boot, and a clone's first page several times longer
([results/](results/README.md) has why). Each clone sets its clock to deskboxd's and has its kernel's random number
generator reseeded at its restore; what the template's processes made before the snapshot, chromium's random state
and profile identifiers among it, every clone shares ([SECURITY.md](SECURITY.md)).

- `cmd/deskboxd`: the daemon. Loopback-only API, warm pool, per-sandbox egress proxy, stand-in upstream.
- `cmd/deskbox-guest`: PID 1 in the sandbox. Starts Xvfb and chromium, puts the sandbox's CA certificate in
  chromium's NSS store, runs actions on the X display, opens pages over chromium's DevTools pipe (no TCP port),
  forwards chromium's proxy port to the egress socket.
- `cmd/deskbox`: the scripted driver (`demo`; `--record` also keeps the session as an animated GIF and an action
  trace), isolation checks (`verify`; `--probes` adds the escape probes of `internal/probe`), timings (`bench`; with
  `--trace` it also saves every run's timeline, which `hack/trace-svg.py` draws) and a Claude computer-use loop
  (`agent`).
- `internal/egress`: the proxy. `internal/session`: lifecycle and pool. `internal/oci`, `internal/seccomp`: the
  container spec. `internal/firecracker`, `internal/vsock`: microVMs. `internal/x11`, `internal/keys`, `internal/guest`: actions. `internal/cdp`: the DevTools pipe.
  `internal/record`: session recording.

Why each piece is the way it is: [DECISIONS.md](DECISIONS.md). What works and what's next: [STATUS.md](STATUS.md).

## API

```
POST   /v1/sessions                 {"allow":["app.deskbox.test"], "credentials":[{"host":"app.deskbox.test"}], "url":"http://app.deskbox.test/"}
POST   /v1/sessions/{id}/actions    {"action":"left_click","coordinate":[400,314]}   {"action":"type","text":"hi"}   {"action":"screenshot"}
GET    /v1/sessions/{id}/screenshot image/png
POST   /v1/sessions/{id}/reset      fresh sandbox, fresh credential, same session id
GET    /v1/sessions/{id}/egress     every proxy decision: host, port, allowed, reason, injected header, intercepted, generation
                                    ?format=jsonl: the same as JSON Lines (application/x-ndjson), one event per line
GET    /v1/sessions/{id}/trace      a timeline per create and reset: claim, boot, X, browser, DevTools, navigate, first page request
DELETE /v1/sessions/{id}
```

The egress log keeps a session's last 1000 allowed and last 1000 refused decisions, across resets, each tagged with the
sandbox generation it came from. Refusals have a cap of their own because they cost a sandbox nothing, so a flood of
them cannot push an allowed decision out. Both formats carry `Deskbox-Egress-Dropped-Allowed` and
`Deskbox-Egress-Dropped-Refused` headers: how many older decisions of each kind the caps have dropped, so `0` in both
means the log is whole.

Allow entries are `host`, `*.suffix` or either with `:port` (no port means 80 and 443). The proxy checks the entry
before it looks anything up, refuses a name whose answers include a non-public address, and dials only the addresses
it checked. It also caps each sandbox's requests and tunnels in flight (`--egress-conns`, default 64), and the bytes a
session carries both ways over its whole life, resets included (`--egress-bytes`, default 1 GiB). Each connection also
costs 512 bytes plus its host name, for the lookup and the handshake. The egress log shows those refusals as
`conn_limit` and `byte_limit`.

A credential host (an exact allow entry) gets the session's credential on plain HTTP and on HTTPS. For HTTPS the
proxy terminates the browser's TLS with a certificate from a CA deskboxd made for that sandbox, and opens its own TLS
to the host. The guest puts the CA's certificate, never its key, in chromium's NSS store. CONNECT to any other host is
an opaque tunnel.

## Run it

```
vm/up.sh                    # create and provision the Lima VM (Debian 13, rootfs, runc/crun/gVisor/Firecracker)
hack/e2e.sh runc crun runsc firecracker # build, then demo + verify + bench per runtime; evidence in results/<runtime>/
hack/density.sh runc        # density sweep: add sessions until one more would take VM memory under 20% (cap 32)
limactl stop deskbox
```

`deskbox agent` lets Claude drive a session: it creates one on the stand-in app (or takes `--session <id>`) and
loops screenshot, model, actions until Claude ends its turn or `--max-steps` (30) model calls have run. Each step,
with its timings and screenshots, goes to `--out`, which must not hold an earlier run, and so does what the stand-in
page received by the end. The key comes from `ANTHROPIC_API_KEY` on the Mac and goes only to Anthropic's API, never
to deskboxd or the sandbox. `DESKBOX_MODEL` overrides the model (`claude-opus-5-5`). Ctrl-C stops a run and still
deletes the session it created.

```
limactl shell deskbox -- sudo /deskbox/vm/deskboxd.sh start --runtime runc --pool 1
go run ./cmd/deskbox agent --task "Type hello into the text box" --out results/agent
```

## Related projects, and how this differs

- **Anthropic's computer-use reference container** (`anthropic-quickstarts/computer-use-demo`): one Docker
  container with Xvfb, a VNC viewer and xdotool, driven by the agent loop inside it. It is a demo, not a sandbox: full
  network, no reset, the API key lives in the container. deskbox keeps the same action vocabulary and moves the loop
  and the secrets outside the box.
- **E2B Desktop**: hosted Firecracker sandboxes with a desktop and an SDK. Closest in spirit. It is a cloud service;
  deskbox is a local, inspectable version focused on the isolation layer: per-session egress allowlist, credentials
  that never enter the sandbox, and measured reset.
- **OSWorld, WindowsAgentArena**: benchmark harnesses that run full VMs (QEMU/VMware/Docker+KVM) with snapshot revert.
  Their reset is a VM snapshot revert measured in seconds to tens of seconds; their focus is the task suite.
- **cua (trycua)**: VMs for computer-use agents on macOS (Apple Virtualization) and Linux containers, with an agent
  SDK. Broader OS coverage; no egress policy or per-session credential model.
- **Browserbase, Steel, Kasm Workspaces**: hosted or self-hosted remote browsers and desktops. They solve streaming
  and scale for humans or browser automation (CDP), not a computer-use action API with per-session egress control.

deskbox is small on purpose: it is a testbed for the sandboxing layer under computer use (isolation, egress control,
credential handling, start and reset latency, density), with every claim backed by a stored measurement.

## Status

v0, early alpha: see [STATUS.md](STATUS.md) for what works now and [docs/Roadmap.md](docs/Roadmap.md) for what is next.

Apache-2.0. Some code and data come from [agentbox](https://github.com/dbabi/agentbox) (same owner, Apache-2.0):
podman's seccomp profile and the seccomp tightening, the special-purpose address ranges, and the mascot renderer;
each file says so.

<p align="center"><img src="mascot/deskbox-mascot.png" alt="Dex, the deskbox mascot" width="128"><br><sub>Dex keeps its plug out. <a href="mascot/README.md">Meet Dex</a>.</sub></p>
