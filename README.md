# deskbox

A disposable Linux desktop with a browser, for computer-use agents. An agent drives it through a small HTTP API that
takes Anthropic's computer-use tool input as is (`screenshot`, `left_click`, `type`, `key`, `scroll`, ...). Every
session:

- starts from a clean image: one read-only rootfs shared by all sandboxes, all writable state on tmpfs
- has no network: its only way out is a Unix socket to a proxy that enforces the session's egress allowlist
- has its own credential, minted per session and added by the proxy, so the secret never enters the sandbox
- resets in about a quarter of a second, by swapping in a pre-booted sandbox from a warm pool

Measured numbers, with the commands that made them, are in [results/](results/README.md).

## How it works

```
 Mac (127.0.0.1:18170) ── Lima VM "deskbox" (vz) ─────────────────────────────────────────────────────
                          deskboxd (root)
                            API :18170 ─ session manager ─ warm pool
                            egress proxy (one per sandbox) ── allowlist, pinned dial, credential injection
                            stand-in upstream :18171 (app.deskbox.test, other.deskbox.test)
                               │ ctl.sock     │ egress.sock      (per-sandbox Unix sockets, bind-mounted in)
                          ┌────┴──────────────┴─────────────────────────────┐
                          │ sandbox: OCI container (runc | crun | runsc)     │
                          │  userns, netns with lo only, seccomp, no caps    │
                          │  deskbox-guest (PID 1) ─ Xvfb ─ chromium         │
                          │   actions via XTEST/GetImage; :3128 -> egress    │
                          └──────────────────────────────────────────────────┘
```

- `cmd/deskboxd`: the daemon. Loopback-only API, warm pool, per-sandbox egress proxy, stand-in upstream.
- `cmd/deskbox-guest`: PID 1 in the sandbox. Starts Xvfb and chromium, runs actions on the X display, forwards
  chromium's proxy port to the egress socket.
- `cmd/deskbox`: the scripted driver (`demo`), isolation checks (`verify`) and timings (`bench`).
- `internal/egress`: the proxy. `internal/session`: lifecycle and pool. `internal/oci`, `internal/seccomp`: the
  container spec. `internal/x11`, `internal/keys`, `internal/guest`: actions.

Why each piece is the way it is: [DECISIONS.md](DECISIONS.md). What works and what's next: [STATUS.md](STATUS.md).

## API

```
POST   /v1/sessions                 {"allow":["app.deskbox.test"], "credentials":[{"host":"app.deskbox.test"}], "url":"http://app.deskbox.test/"}
POST   /v1/sessions/{id}/actions    {"action":"left_click","coordinate":[400,314]}   {"action":"type","text":"hi"}   {"action":"screenshot"}
GET    /v1/sessions/{id}/screenshot image/png
POST   /v1/sessions/{id}/reset      fresh sandbox, fresh credential, same session id
GET    /v1/sessions/{id}/egress     every proxy decision: host, port, allowed, reason, injected header
DELETE /v1/sessions/{id}
```

Allow entries are `host`, `*.suffix` or either with `:port` (no port means 80 and 443). The proxy checks the entry
before it looks anything up, refuses a name whose answers include a non-public address, and dials only the addresses
it checked.

## Run it

```
vm/up.sh                    # create and provision the Lima VM (Debian 13, rootfs, runc/crun/gVisor)
hack/e2e.sh runc crun runsc # build, then demo + verify + bench per runtime; evidence in results/<runtime>/
limactl stop deskbox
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

v0: see [STATUS.md](STATUS.md). Not published.

Apache-2.0. Some code and data come from [agentbox](https://github.com/dbabi/agentbox) (same owner, Apache-2.0):
podman's seccomp profile and the seccomp tightening, and the special-purpose address ranges; each file says so.
