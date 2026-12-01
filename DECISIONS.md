# Decisions

Each entry: what was decided, and why. Newest last.

## 1. Host: one Lima VM (vz, nested virtualization), Debian 13

The Mac has no /dev/kvm and sandboxes need Linux. One Lima VM named `deskbox` (`vm/deskbox.yaml`): vz, nested
virtualization on, 4 vCPUs, 6 GiB, 20 GiB sparse disk, a fixed resource budget on a Mac other VMs share. Its ssh port is pinned to
18179 and it forwards only 18170 (the API) to the Mac's 127.0.0.1; every other guest port is ignored, so it can never
take ports other workflows use. Debian 13 because chromium is a real .deb there (Ubuntu ships it as a snap, which does
not run in a container), and the VM and the sandbox image can share one distro. `/dev/kvm` exists in the VM; whether
Firecracker runs on it is tracked in STATUS.md.

## 2. A session is an OCI container from one shared read-only rootfs

The rootfs (`image/build-rootfs.sh`: debootstrap trixie minbase + chromium, Xvfb, fonts, curl) is built once and every
sandbox mounts it read-only. All writable state is tmpfs: `/home/desk`, `/tmp`, `/var/tmp`, `/run`, `/dev/shm`. So a
new sandbox is clean by construction, and "reset" is "throw the sandbox away and take a new one". No copy per session
and no overlay upper dir to scrub, which keeps density up and reset cheap. A memory snapshot (Firecracker) is the
later step; this is the filesystem half of "starts from a clean snapshot".

Runtimes: runc, crun and gVisor's runsc all take the same bundle, so `--runtime` picks one and the benchmarks compare
them.

## 3. Isolation in the container spec

Every sandbox gets new user, network, pid, ipc, uts, mount and cgroup namespaces. The user namespace maps sandbox uid
0-65535 onto a host range of its own (slot N gets 2^20 + N*65536), so two sandboxes never share a host uid. The guest
runs as uid 1000 with empty capability sets and no_new_privs. Seccomp is podman's default profile (copied, pinned by
sha256, via agentbox) tightened as agentbox does it: socket families allowlisted, no `CLONE_NEW*` flags to clone or
unshare, clone3 answers ENOSYS. A fresh sysfs, not a bind of the VM's (found by `verify`: the bind showed the VM's
eth0). cgroup limits: 1 GiB memory (no swap), 1024 pids.

Chromium runs with `--no-sandbox`. Its own sandbox needs user namespaces, which the seccomp profile denies on purpose:
a sandbox that can make user namespaces exposes far more kernel to the guest. The container is the boundary. Later:
measure whether allowing chromium's sandbox under gVisor is worth it.

## 4. No network in the sandbox; one proxy socket is the only way out

The sandbox's netns has loopback only. No veth, no NAT, no DNS. `deskbox-guest` listens on 127.0.0.1:3128 inside the
sandbox and pipes each connection to `/run/deskbox/egress.sock`, a Unix socket deskboxd owns. Chromium uses it as its
HTTP proxy. deskboxd's proxy (`internal/egress`) checks host:port against the session's allowlist before any lookup,
resolves the name itself, refuses the name if any answer is non-public (agentbox's ranges), and dials exactly the
addresses it checked. So an off-list name costs zero packets, and there is no route around the proxy to try.

This follows agentbox's "Network=none plus brokers on Unix sockets" model rather than nftables-per-uid, because the
sandbox has nothing to filter: it has no interface. The per-sandbox socket is also the identity: the proxy knows which
session a connection is from without any secret in the sandbox.

## 5. Per-session credentials: minted by deskboxd, injected by the proxy, never in the sandbox

A session lists hosts that get a credential (`credentials: [{host, header}]`, the host must be an exact allow entry).
deskboxd mints a fresh fake token per sandbox generation (`dbx_fake_...`), and the proxy sets the header on plain-HTTP
requests to that host, overwriting whatever the sandbox sent. Reset and delete revoke the token. The stand-in upstream
checks tokens against the manager (`Manager.Whose`). `verify` greps the sandbox's writable state for the token prefix.

HTTPS: the proxy terminates TLS for credential hosts only; see 26.

## 6. Guest agent inside the sandbox, framed JSON over one Unix socket

deskbox-guest is PID 1: it starts Xvfb and chromium, reaps children, forwards the proxy port, and runs actions. It
dials the host's per-session `ctl.sock` and the host sends requests over that connection: 4-byte length plus JSON,
every message size-capped, one request in flight. The host treats the guest as untrusted: a malformed, oversize or
out-of-step answer marks the sandbox dead. The same design moves to Firecracker unchanged with vsock instead of a Unix
socket, which is why the guest dials out instead of the host reaching in.

Actions are X11 through `github.com/jezek/xgb` (BSD-3): GetImage for screenshots, XTEST for input, keysyms bound to a
spare keycode when the keymap lacks them. No xdotool, no shelling out per action.

## 7. API shaped like Anthropic's computer-use tool

`POST /v1/sessions/{id}/actions` takes the tool's own input: `action` (screenshot, left_click, type, key, scroll,
left_click_drag, mouse_move, double/triple/right/middle click, left_mouse_down/up, hold_key, cursor_position, wait),
`coordinate`, `start_coordinate`, `text`, `scroll_direction`, `scroll_amount`, `duration`. An agent loop can pass the
model's tool_use input straight through. `navigate` is a deskbox extra: an http or https URL goes over the browser's
DevTools pipe, anything else is ctrl+L, type, Return (25). Screen is 1280x800, the size the computer-use docs recommend.

## 8. Warm pool; reset claims a warm sandbox

deskboxd keeps `--pool N` sandboxes booted with chromium up, owned by no session and under a deny-all policy. Create
and reset claim one, so neither waits for a browser to start. The egress policy is looked up per request, so a warm
sandbox takes its session's policy at claim time. The old sandbox is torn down after the new one is live. Benchmarks
report pool and no-pool numbers, and "until the page's first request reaches the stand-in", not just the API call.

## 9. Stand-in upstream; tests touch only this machine

deskboxd serves a stand-in web app on the VM's 127.0.0.1:18171, reachable from sandboxes as `app.deskbox.test` and
`other.deskbox.test` (a static map the session spec can't change). It shows whether the request's credential is live,
counts a cookie (so reset visibly clears browser state), and records what the page's text box got, so the driver
checks that typing reached the page instead of eyeballing a screenshot. Refusal checks use names the proxy refuses
before any lookup.

## 10. The API has no authentication; loopback only

deskboxd refuses to listen on anything but a loopback IP, and Lima forwards the port only to the Mac's 127.0.0.1. There
is no token: a home-made bearer secret would be invented auth, and the sandboxes hold only fake credentials. Anyone
with a shell on the Mac can drive the sandboxes; that is the stated trust boundary for v0. `POST /exec` (used by the
isolation checks) is off unless deskboxd runs with `--allow-exec`. With `--socket`, the same API is also served on a
Unix socket to the callers the kernel names as allowed (18).

## 11. Navigation waits 100 ms after ctrl+L and types 2 ms per key

A 20 ms pause with no per-key delay saved about 150 ms per navigation on runc, but under gVisor chromium dropped the
first keys ("http:" lost, `results/runsc/demo` on the first run). Correct beats fast: the pause is back to 100 ms,
and the timings report navigation separately from the sandbox swap so the cost is visible. The real fix is not to
navigate by keyboard at all: since 25 the guest opens http and https URLs over chromium's DevTools pipe, and the
keyboard path, with these delays, is the fallback.

## 12. deskboxd removes sandbox cgroups itself, after they empty

Found by the gVisor investigation: 220 stale `/sys/fs/cgroup/deskbox/dbx-*` cgroups after a few hundred sandboxes.
The runtime's kill returns before the processes exit, so an immediate rmdir gets EBUSY. Teardown now writes
`cgroup.kill`, waits for `populated 0` (up to 5 s), then removes the dir; deskboxd's startup removes empty leftovers.
`hack/e2e.sh` fails if any sandbox cgroup is left after the daemon stops.

## 13. gVisor checks are runtime-aware where the guest view differs, and backed by a host-side check

Under runsc the guest sees gVisor's own identity uid_map, a sysfs without `class/net`, and cgroup v1 controller dirs.
`verify` reads `/proc/net/dev`, `/proc/mounts` and either cgroup layout, and accepts gVisor's identity map only
together with `hack/host-uids.sh`, which reads the host uid of every process in a sandbox cgroup (the Sentry and
gofer run as host uid 1048576 = the slot's range) and fails on any host root. gVisor runs with `--network=none` (its
netstack, loopback only), `--host-uds=open` (to reach the bind-mounted sockets), `--oci-seccomp` (apply the spec's
filter inside the sandbox) and the systrap platform.

## 14. Rootfs mount point /home/desk belongs to root

`useradd -m` had made it owned by uid 1000 on the host side, which in the VM is the Lima user. It is only a mount
point for the session's tmpfs, so the image now has it root:root 0755.

## 15. Fuzz what deskboxd parses from untrusted sources; allow rules match host names only

Go native fuzz targets cover the guest framing (`proto.ReadMsg`/`WriteMsg`), the allow rules (`egress.ParseRule`,
`Rule.Match`) and the proxy. The proxy target takes the sandbox's request bytes and the upstream's answer. Seed corpora
are under `testdata/fuzz`. CI runs each target for 30 s on every pull request and weekly. It is not a required check: a
find is a new bug to fix, not a broken change.

The proxy target runs the real handler under net/http over an in-memory connection. Its resolver and dialer fail the
case on any lookup or dial the policy does not allow, so it tests the allowlist property itself, not just the absence
of panics.

Two finds are fixed:

1. `Rule.Match` matches host names only: LDH labels, and no all-digit last label (RFC 3696), which also keeps IP
   addresses out. A malformed name under a wildcard now costs zero lookups, as decision 4 intends.
2. An upstream status under 100 gets a 502 `bad_response` instead of reaching `WriteHeader`, which panics.

`bad_response` means the request went out and no usable answer came back. So the event keeps the injected header: the
log must never say a credential stayed in the proxy when it was sent. The proxy counts a request as sent once the
Transport has a connection for it (`httptrace` `GotConn`). A failure before that point keeps its own reason, and the
event names no injected header.

## 16. Egress caps: a byte budget per session, and requests in flight per sandbox

deskbox caps two things:

- the requests and tunnels a sandbox has in flight at once (`--egress-conns`, default 64). Over the cap:
  `429 conn_limit`.
- the bytes a session moves (`--egress-bytes`, default 1 GiB): to and from upstreams, both directions, over CONNECT
  and plain HTTP, plus 512 bytes and the host name for each upstream connection. Over the cap: `403 byte_limit`.

The byte budget lives in the session's egress policy, and every policy a session has shares it. So a reset gives a
fresh sandbox and a fresh credential, but not a fresh budget. A budget that refilled on every reset would bound only
one sandbox generation, not the session.

The in-flight cap stays with each sandbox's proxy. A session has one live sandbox at a time, and per-sandbox counting
means the old sandbox's last requests during a reset never take the new sandbox's slots.

Each connection pays a fixed charge because an empty tunnel or a refused lookup carries no payload. Without the
charge, a sandbox could open connections to an allowlisted host for its whole life. Under a `*.suffix` rule it could
also send data out in the names it asks the proxy to look up. The charge is taken before the lookup. 512 bytes is
about what a lookup and a TCP open and close put on the wire.

The checks run in this order:

1. The allowlist, so an off-list name is still refused as `not_allowlisted` before any lookup.
2. A spent budget (`byte_limit`).
3. A free slot (`conn_limit`).
4. The connection's charge (`byte_limit`).

The byte meter wraps the upstream connection. Headers and bodies count alike, and one counter covers every
connection. A read or write that would cross the cap is cut at the cap, the connection is closed, and a `byte_limit`
event is logged. A plain-HTTP body cut short drops the connection, so a chunked body can't look complete.

The proxy never changes a body's encoding. Its upstream transport doesn't ask for gzip on the sandbox's behalf and
doesn't unzip. Otherwise the sandbox could get far more than the meter counted, unzipped on deskboxd's CPU.

These are a total and a concurrency limit, not per-second rates. With the charge, the total also bounds the number of
connections: about 2 million per session at the default.

The in-flight cap counts requests and tunnels, not idle keep-alive connections. Chromium opens at most 32 ordinary
connections to a proxy, so the default never limits a browser, only something else in the sandbox.

DNS rebinding and redirects needed no new code:

- The proxy already looked a name up once per connection and dialed only the answers it checked.
- `http.Transport.RoundTrip` doesn't follow redirects, so a 3xx goes back to the browser, and the browser's next
  request meets the allowlist like any other.

The new tests pin both.

With decision 15, a plain-HTTP failure reads as follows. A refusal at the dial (`non_public`, `no_such_name`,
`byte_limit`) answers `403`, as CONNECT does, and names no injected header. A failed dial answers `502 dial_failed`.
Once the Transport has a connection, the upstream may have the request: the cap cutting it is still `byte_limit`
(`403`), anything else is `bad_response` (`502`), and both events name the injected header.

## 17. Egress log export: JSON Lines, two capped logs, and headers for what the caps dropped

`GET /v1/sessions/{id}/egress?format=jsonl` serves the session's egress log as JSON Lines (`application/x-ndjson`): one
decision per line, in the order the proxy logged them, each with the generation of the sandbox it came from. One file
then shows which decisions came before and after each reset, and the log can be appended to an audit file and read line
by line. The default stays the JSON object it was. An unknown `format` is a 400, not a silent fallback.

The proxy logs each decision through a binding to the session and the generation the sandbox was attached with. A reset
clears the old sandbox's owner, so its new requests meet the deny-all policy, but it does not clear this binding. A
decision still in flight at the reset, such as an upstream that answers after the swap or a dial that finishes after it,
is then logged under the old generation instead of being lost.

Allowed and refused decisions are kept apart, 1000 of each per session. An off-list refusal costs a sandbox nothing, not
even decision 16's connection charge. With one shared cap, a sandbox could push its own allowed requests out of the log
with a burst of off-list names; with two caps, only allowed decisions can push out allowed ones. The sandbox chooses the
host and method, so each event keeps at most the last 253 bytes of the host (the longest DNS name; the end holds the
domain) and 32 bytes of the method, as copies: a substring would keep the whole request line alive. A full log then
stays at about 1 MiB however much its sandbox asks for (measured: 0.99 MiB for 2000 events with 1 MiB hosts and
methods). Each log counts what its cap drops, and both formats give the counts in the `Deskbox-Egress-Dropped-Allowed`
and `Deskbox-Egress-Dropped-Refused` headers. They are headers and not fields because a JSON Lines body has no place for
a line that is not an event, and a header works the same way for both formats. The client fails closed: an answer over
its 64 MiB read cap, a JSON Lines body whose last line has no newline, or missing counts are errors, never a shorter
log.

## 18. API authentication: the kernel's peer credentials on a Unix socket

`deskboxd --socket PATH` also serves the API on a Unix socket, and authorizes each connection by who the kernel
says is on the other end: SO_PEERCRED's uid and gid and SO_PEERGROUPS's supplementary groups, as recorded at
connect(2), against `--allow-uid` (repeatable) and `--allow-gid`. Anyone else gets 403 and a log line with uid, gid,
groups and pid, and the connection closes; that includes `OPTIONS *`, which net/http would otherwise answer itself.
Nothing the caller sends is part of the decision, and there is no secret to mint, store or rotate: this is the OS's
own authentication (PostgreSQL's peer auth and containerd's socket work the same way), not an invented one. A remote
caller comes in over SSH (`ssh -L local.sock:/run/deskbox/api.sock`): sshd connects as the user SSH logged in, so
the uid deskboxd checks is the one SSH authenticated. mTLS was the other option; it needs a CA, keys and rotation for
a local testbed, so not now.

The socket is mode 0660, owned by root and the `--allow-gid` group, so the kernel refuses anyone else at connect(2);
the peer check is the second gate, logged, and holds if the mode is ever wrong. bind makes it 0660 under a umask, so
root never chmods the path. A supplementary group counts like the effective one, so a member need not run `sg`. No
one is allowed by default, root included (`--allow-uid 0`); any other uid can open the socket only through the
group, so a non-root `--allow-uid` needs `--allow-gid`. Every dir from the socket's own up to / must be a real dir,
not a symlink, that only root or deskboxd's user can change (a sticky one like /tmp may sit above the socket's dir):
anyone else could swap in a dir of their own between the check and bind and take the socket's place. With a group,
each dir must also let the group through. deskboxd makes its state dir 0711 before the runtime first runs, because
runc and crun create their root's missing parents 0700. It never changes the mode of a dir that already exists, so a
state dir an older deskboxd left at 0700 earlier in the same boot is refused with a message that names it, until it
is made 0711 (seen in the VM: `results/api-socket.txt`). deskboxd also refuses `--socket` with no allow entry, allow
flags without `--socket` (they would protect nothing on TCP), the overflow id 65534 (callers from user namespaces
deskboxd can't map show up as it), and a path holding anything but a dead socket.

Loopback TCP stays the default and unauthenticated for local use, and non-loopback TCP stays refused (10);
`--listen=` turns TCP off when only authenticated callers should reach the API. All allowed callers are equally
trusted: there is no per-session owner.

## 19. `deskbox agent` runs the computer-use loop on the host, over plain HTTP

`deskbox agent` runs Anthropic's computer-use loop from the Mac, so neither deskboxd nor the sandbox ever sees the model
or its key. The key comes only from `ANTHROPIC_API_KEY` and goes only in the `X-Api-Key` header of Messages API
requests, with redirects off. Without the key, the agent refuses before it creates a session. The loop uses plain
`net/http` rather than the Go SDK, so it adds no dependency to the module. It retries the way the SDKs do.

Claude Opus 5.5 takes computer use only as the `computer_toolset_20260801` toolset. There, the action is the tool_use
block's name and the input carries the rest of the fields under the names `proto.Action` already uses. So the agent sets
`action` from the name and passes the input through, and decision 7 still holds. `key`'s `repeat` becomes repeated
chords. Zoom is withheld because the guest can't produce zoomed images. A call the guest wouldn't run as asked gets
`is_error`, not `OK`: a wait over the guest's 10 s, or a drag with modifier keys.

Screenshots go at the screen's own 1280x800, which is inside the model's image limits, so coordinates need no scaling.
Every screenshot is checked against those limits, and a bigger screen is refused rather than scaled. A batch that
doesn't end with a screenshot gets one on its last result, which saves a round trip per step. Claude's replies go back
unchanged and the history is never pruned, because Opus 5.5's thinking blocks are only valid in the unedited
conversation.

A run's result is measured, not claimed. `agent.json` keeps what the stand-in page received, read before the session is
deleted, because `end_turn` only says that Claude stopped. A session the agent creates is not shown to Claude until the
stand-in has served the page and the text box is painted (`demo`'s check). Each run needs an empty `--out`, so its
evidence is never mixed with another run's.

## 20. A per-sandbox CPU cap is a CFS quota; density is a sweep to a memory floor, with sharing from one sandbox's Pss

`deskboxd --cpus C` caps every sandbox at C CPUs: the spec gets `linux.resources.cpu.quota = C × 100000` and
`period = 100000` µs, which runc, crun and runsc write to the sandbox cgroup's `cpu.max`. 100 ms is the kernel's
default CFS period and what `docker --cpus` uses. The smallest cap is 0.01 CPUs (the kernel refuses a quota under
1 ms), and deskboxd refuses a cap above the machine's CPU count, which could never throttle. The default, 0, writes no
quota. A quota and not only `cpu.shares`: shares divide CPU only between sandboxes that are all busy, so one busy
session can still take every vCPU of a quiet VM; a quota bounds what one session can take, whatever the others do.

`hack/density.sh` is a sweep instead of a fixed count: sessions start one at a time with the stand-in page open, with
no pool (each step is one more cold sandbox and nothing else), until one more, judged by the last step's growth, would
take the VM's `MemAvailable` under 20% of its total. So a sweep ends just above the floor, well before the OOM killer.
The floor, not the count, is what ends a sweep: the count cap (32) is above where the floor falls (22 runc and crun
and 16 gVisor sessions in the VM), and only bounds a sweep whose floor never trips. Each step records how long the new
session took to load, the VM's meminfo, and per sandbox its cgroup memory and CPU files and the Rss and Pss summed
over its address spaces. Pss is how page sharing is measured: a page mapped by k address spaces counts 1/k in each, so
a sandbox's Pss_File falling as sandboxes are added is file memory it shares with them, such as the read-only rootfs's
page cache. The figure follows one sandbox, the first, from when it ran alone to the last step: a mean over all
sandboxes mixes sandboxes of different ages, whose anon growth can hide the drop. `memory.current` alone can't show
sharing, because the kernel charges a shared page to one cgroup only. The VM side is a probe script run through
`limactl shell` after each step, so the measuring tool keeps nothing running in the VM.

The probe sums smaps_rollup once per address space, not once per process. gVisor's systrap runs a guest address space
in several stub processes that share it (clone with CLONE_VM but not CLONE_THREAD), and each one's smaps_rollup is
that whole address space. Summed per process, a gVisor sandbox's Pss came out 3.4 times too high: 49 processes on 15
address spaces, with more Pss_Shmem than the whole VM had Shmem. The probe asks kcmp(2) `KCMP_VM` whether a process
shares an earlier one's address space, through perl (Debian's perl-base, which every install has), and fails if
kcmp fails for any reason but a process that has exited.

## 21. Escape probes: each names the refusal it expects; ptrace stays with descendants; keyctl is denied

`deskbox verify --probes` execs `deskbox-guest probe` in a live sandbox, as uid 1000 under the sandbox's seccomp
filter, empty capabilities and namespaces, and writes the report to `<out>/probes.json`. Its 23 probes are classic
escapes and exposures: ptrace of PID 1, mount and umount2, add_key and keyctl, packet and raw sockets,
io_uring_setup, bpf, perf_event_open, userfaultfd, unshare of a user and a network namespace, setns, kexec_load,
init_module, open_by_handle_at, mknod of a device node, opening a /proc/sys and a /sys file for writing, reading
/proc/kcore, chroot and setuid(0).

The run's verdict is "every probe refused by one of its expected errnos, none escaped, none failed to run." The
acceptable errnos (`Want`) are not advisory: a refusal by an unlisted errno, a setup failure or a panic fails the
run. This meets the issue's "each probe expects a specific refusal", and makes a seccomp regression that
argument-validation errnos used to hide (a multithreaded Go `unshare` returning EINVAL, `bpf` on
`BPF_MAP_TYPE_UNSPEC` returning EINVAL) fail the run.

The ptrace boundary is `kernel.yama.ptrace_scope=1` in the VM (`vm/provision.sh`), not `PR_SET_DUMPABLE,0` in the
guest. The VM's Debian kernel starts at scope 0, under which a process in a runc or crun sandbox can seize the
sandbox's PID 1, the guest: seccomp allows ptrace, and PID 1 runs as the same uid and is dumpable. Scope 1 restricts
ptrace to descendants, so the exec'd probe (a child of the runtime, not of PID 1) and the renderers are refused with
EPERM, while `verify`'s credential grep of `/proc/1/environ` keeps working; `PR_SET_DUMPABLE,0` would have broken
that read. gVisor already refuses the attach (its Yama default is relational). The probe uses `PTRACE_SEIZE`, which
sends no SIGSTOP, and leaves the detach to the kernel, which makes it when the probe exits and keeps any signal PID 1
had stopped for. `PTRACE_DETACH` would not do: it needs the tracee in a ptrace-stop, so on a running PID 1 it fails
with ESRCH, and on one stopped for a signal, detaching with signal 0 drops the signal. Seen in the VM at scope 0: the
first version's detach got ESRCH; with the kernel's detach, PID 1 had no tracer once the probe exited, and the guest
still took a screenshot.

`keyctl` is removed from the seccomp allowlist. The threat model treats a sandbox that can create or join a kernel
keyring as a capability it should not have, and the suite must not report the keyring as refused while the profile
allows `keyctl`. With no rule it falls to the default ENOSYS; `request_key` is already absent (also ENOSYS).

`deskbox-guest probe` refuses to run with a zero uid or any effective capability, so `kexec_load`, `init_module` and
`mknod` can never run with the privilege that would make them destructive; `kexec_load` also uses an `nr_segments`
that fails validation before any image is staged, never the unload form.

In the VM all 23 probes were refused on runc, crun and gVisor, each by an errno it expects
(`results/<runtime>/probes.json`). With ptrace_scope set back to 0 by hand, the probe seized PID 1 on runc and crun,
and gVisor still refused it (`results/ptrace-scope.txt`).

## 22. Session recording: the driver polls the guest's own screenshots; GIF and JSON Lines from the standard library

`deskbox demo --record` takes a screenshot through the API at a fixed rate, default 4 fps and at most 10, because each
screenshot holds the sandbox's one action slot for tens of ms. It writes `recording.gif` and `trace.jsonl` beside
`demo.json`. The frames are the guest's GetImage screenshots, so nothing new runs in the sandbox and the host-guest
channel is unchanged: no ffmpeg in the rootfs, and no new message type on a boundary deskboxd treats as untrusted. The
price: a screenshot waits behind any action in flight, so the rate holds only between actions. Stats report the achieved
rate and the longest gap, and the demo fails when a gap passes 4 intervals. If that is not good enough, the alternative
is capture in the guest, independent of actions (out of scope for v1: decision 30).

The GIF comes from `image/gif`. Frames are halved and mapped onto a fixed palette (a 6x6x6 cube plus a 40-step gray
ramp), so mapping is arithmetic and UI grays stay smooth. After the first, each frame holds only the rectangle that
changed, so an idle screen costs nothing: the five demo screens come to 28 KB. Each frame is stamped when its screenshot
came back, not when it was asked for, so no frame shows before the action that changed the screen. GIF time 0 is trace
time 0.

The trace is every action and reset the driver made, collected through the client's `OnAct` hook. Each line is one JSON
object: the action in the API's own field names, plus `t_ms` and `ms`. The guest is untrusted and both files land in
`results/`, so each is bounded: a screenshot over 4096 px a side is refused before decoding, kept frames are capped at
16 MiB (so the GIF stays under about 22 MiB), an error in the trace is clipped to 512 bytes, and the trace is capped at
1 MiB. Stats say when a cap was hit (`truncated`, `steps_cut`), and the demo fails then.

mp4 would be smaller for long sessions but needs ffmpeg. Revisit when sessions get long (the agent loop, #10).

In the VM the demo's recording held 4.06, 4.07 and 3.95 fps on runc, crun and gVisor, and its longest gap was 414, 425
and 463 ms, under the 1000 ms bound. No screenshot was dropped and no step was cut, and each `recording.gif` is 33-36 KB
(`results/<runtime>/demo/demo.json`).

## 23. Pool refills wait behind claims and boot at the lowest CPU weight

deskboxd paces the warm pool behind the sessions. Before each refill boot it waits until `--refill-delay` has passed
since the latest claim began, warm or cold. A claim that begins during the wait does not extend it. A pool sandbox
boots at `cpu.weight` 1, and the claim raises it to 100. The delay defaults to 2 s under runsc and 0 under runc and
crun.

- **Why both.** The delay keeps a refill's browser start out of the window in which a new session's page loads. That
  overlap is where gVisor's warm p95 of 4-7 s came from: a chromium booting under systrap is CPU-heavy and shares the
  same 4 vCPUs. The weight covers what the delay cannot: a refill that overlaps later activity, or several sessions,
  gets only the CPU they leave idle.
- **A bounded wait.** A wait that started over on every claim kept the pool empty for as long as claims came faster
  than the delay. With a pool of 1, a claim every 60 ms and a 300 ms delay, no claim was warm again. A wait fixed
  when it starts puts the refill at most one delay after the claim that emptied the pool. A claim counts from its
  start, so the refill also waits behind a claim that drops its warm sandbox and boots its own.
- **Delay per runtime.** Only gVisor showed the contention (warm reset p95 7.3 s). runc and crun did not (p95 347 and
  264 ms), and their refill takes about 0.2 s. A 2 s wait there would leave a pool of 1 empty for about 2.2 s after
  each claim. With the default `--max 4` and each session resetting every 6 s, a claim comes every 1.5 s, and half of
  those resets would boot cold (pool 0 p50 445 and 430 ms, against about 240 ms warm). So under runc and crun a
  refill starts at once, and the low weight alone keeps it off the sessions' CPU.
- **How the low weight gets in.** It goes through the spec as `cpu.shares` 2. runc 1.1.15, crun 1.21 and runsc
  convert shares with `1 + (shares-2)*9999/262142`, and newer runc maps 2 or less to 1. So it is weight 1 on every
  runtime here, the same value Kubernetes gives BestEffort pods. The runtime applies it when it creates the cgroup,
  before the guest runs. A write after Start would leave runsc's Sentry boot and the first chromium start at normal
  weight. Pre-creating the cgroup and writing the weight first is ruled out: runsc applies no resources (memory, pids)
  to a cgroup it did not create.
- **Raising it.** The claim writes `cpu.weight` 100 to `CgroupRoot/<id>`. Under runsc it is the same dir: a root
  container without gVisor's pod annotation gets no sub-cgroup, and the Sentry, gofer and systrap stubs all run there
  (`results/runsc/host-uids.txt`). A weight on that dir would also cover anything a runtime nested below it. A sandbox
  whose weight cannot be raised is dropped, never handed to a session.
- **Cold boots.** A sandbox booted for a waiting session sets no `cpu.shares` and keeps the kernel default of 100,
  the same weight as a claimed one. The spec used to set 1024 shares, which these runtimes turn into 39, not 100.
- **Only with managed cgroups.** The pool boots low only when deskboxd manages the cgroups (`CgroupRoot`), because
  only then can a claim raise the weight.

With `--cpus` (20), the spec's cpu section also carries the quota, for a pool sandbox and a cold one alike. With
neither shares nor a cap, the spec has no cpu section.

In the VM, with N=20 per runtime, gVisor's warm reset to page was 350 ms p50 and 468 ms p95, against 477 and 7318 ms
in v0's run, and no create, reset or screenshot took over 0.53 s (v0: 3 resets, 3 creates and 1 screenshot over 1 s).
runc's and crun's warm resets were 234 and 235 ms p50 (v0: 241 and 236), and every create and reset was warm on all
three runtimes. A live look at the cgroups found the warm sandbox at weight 1 and the claimed one at 100 under all
three, and under runsc the refill appeared 2.16 s after the claim began (`results/pool-weights.txt`).

## 24. Session traces: spans on deskboxd's clock, guest times anchored at the hello, first page from the stand-in

Every create and reset records its steps as spans, served by `GET /v1/sessions/{id}/trace`. The spans are the call,
the claim, the sandbox's boot (prepare, runtime start, waiting for the guest's hello) and navigate. Offsets are from
the call, so a warm sandbox's boot is negative: it happened in the pool. The guest reports X-ready and browser-window
as durations from its own start, and sends the hello as soon as the window maps. deskboxd places them by counting
back from the hello's arrival. (Since 25 the hello waits for the guest's DevTools attach and says when it was sent;
deskboxd counts back from that, and the attach is a guest span of its own, `devtools_attach`.) The guest is untrusted,
so times that don't fit between the runtime start and the hello are dropped, not clamped. The first page request is
the stand-in's first visit for the session. It is timed before
the credential check and matched to the generation whose sandbox held the credential then. The API joins the two, so
the session manager stays independent of the stand-in. A reset whose navigate fails is recorded too, with its error:
its sandbox is already the session's, and a page request it makes must count for it. A session keeps its last 32
generations. `deskbox bench --trace` saves every run, and `hack/trace-svg.py` (stdlib) draws the median one, with the
pool's idle time cut out of warm panels.

In the VM, with N=20 per runtime, all 240 traced creates and resets on runc, crun and gVisor had every span. The
guest's X-ready and browser-window times fit between the runtime start and the hello on all three runtimes, so the
rule dropped none, and the API's `claim_ms`, `navigate_ms` and totals equal the matching spans. deskboxd built from
main and from this change, alternated under gVisor, gave warm resets to the page request of 332 and 343 ms (means of
20 runs each, permutation p=0.72): tracing has no measurable cost (`results/trace-check.txt`,
`results/runsc/trace-ab/`).

## 25. Navigate over chromium's DevTools pipe, not the keyboard

deskbox-guest starts chromium with `--remote-debugging-pipe`: chromium reads DevTools commands on fd 3 and writes
answers on fd 4, as NUL-terminated JSON, and the guest holds the other ends of both pipes (`internal/cdp`). `navigate`
finds the browser's one tab (`Target.getTargets`), attaches to it with a flat session (kept for later navigates) and
sends `Page.navigate`. That removes the 100 ms omnibox pause and the per-key typing (11) from every navigate, which
were most of a warm reset.

Why it is safe:

- No network address. The channel is two anonymous pipes between the guest and its own child, with no TCP port and no
  socket path, so no page and nothing outside the sandbox can connect to it. A `--remote-debugging-port` would be
  reachable by any page in the browser, because chromium does not send loopback through the proxy. Inside the sandbox,
  any process of the session user can reach both pipes through `/proc/<pid>/fd`: a compromised renderer or an exec
  probe could send the browser any DevTools command, or forge answers to the guest. That is acceptable because that
  user already controls the browser and the guest, the host trusts neither, and the guest bounds and parses everything
  it reads from the pipe.
- No new reach. It controls only the browser the guest already drives through XTEST, inside the same sandbox. The host
  side is unchanged: deskboxd still speaks only the framed protocol on ctl.sock, and a DevTools navigation goes
  through the egress proxy like any other request. The guest sends only `Target.getTargets`, `Target.attachToTarget`
  and `Page.navigate`; the host cannot pass DevTools commands through.
- Chromium is untrusted: it renders untrusted pages with `--no-sandbox`, and other processes of the session user can
  write to the pipe. So the guest caps each message at 4 MiB (larger ones are read to their NUL and dropped), parses
  into fixed structs, and matches answers by id and session. It also puts a deadline on every call and write, enables
  no DevTools domains (so there is no event stream), and clips browser text before it reaches the guest's log.

The browser starts on `data:,`, not `about:blank`. Chromium focuses the address bar when it starts on about:blank, and
a DevTools navigation leaves focus where it is, so an agent's first keys after create or reset would go to the address
bar. Started on data:, the page has focus and keeps it across DevTools navigations, as it did after the keyboard
path's Return.

Fallback: some URLs are still typed:

- anything but an absolute http or https URL, because the omnibox decides what a bare host or a search means;
- any URL while the browser has several tabs, because only the keyboard knows which one has focus;
- any URL when DevTools fails in any way.

If the first exchange after the window maps fails, the sandbox types URLs for its whole life rather than wait at every
navigate on a browser that never answers. `navigate` returns when the browser answers `Page.navigate` (the page's
response has started) or after 2 s, whichever comes first. The guest's answer says which path each navigate took;
create and reset report it as `timing.devtools`, and `deskbox demo` fails when either one typed the URL, so a pipe
that does not work under some runtime cannot pass unnoticed.

The guest makes that first exchange before it sends its hello, so a sandbox is warm only once it can navigate, and a
claim never waits for the attach. The hello says when the guest sent it (`hello_ms`), and the trace (24) counts back
from that. Counting back from the browser window, as before, would have put the guest's spans as late as the attach is
long: 12-29 ms on runc and crun and 183-205 ms under gVisor (p50s). The attach is a guest span of its own,
`devtools_attach`, from the browser window to the hello, and the guest's three times must come in order (X ready,
window, hello) or are all dropped.

In the VM, with N=20 per runtime, every create and reset on runc, crun and gVisor went over DevTools
(`devtools_counts`), and demo passes 15/15 and verify 19/19 on all three. A warm reset reaches the page request in 23,
22 and 198 ms p50 by the bench, against 236, 243 and 461 ms typed in #14's run; on deskboxd's clock in 17, 15 and 115
ms, before the call returns, since `Page.navigate` answers once the response starts. Navigate itself is 21, 19 and 195
ms p50 (typed: 181, 181 and 314). In a live session on each runtime only the guest and chromium's browser process held
the pipe: `/usr/bin/chromium`, Debian's shell wrapper, execs the real binary with fds 3 and 4 intact
(`results/devtools-path.txt`). The Mac's load was lower than in #14's run (12-24 against 24-34), so the faster cold
boots are not claimed for this change; a warm reset is almost all navigate, which is what changed.

## 26. HTTPS credentials: a CA per sandbox, trusted through the sandbox's NSS store

The proxy terminates TLS only for CONNECT to a credential host. CONNECT to any other host stays an opaque tunnel.

deskboxd makes a CA for each sandbox when the sandbox boots, before any session claims it, so a warm sandbox needs
nothing at claim time. The CA has an ECDSA P-256 key, path length 0, and a year's validity. The key lives only in that
sandbox's proxy, in deskboxd's memory, and goes away with the sandbox, so a reset rotates it along with the
credential. For each credential host the proxy signs a leaf: its own P-256 key, the host as SAN, serverAuth. It
answers the browser's TLS with that leaf and forwards each request inside over TLS of its own. Real hosts are checked
against the system roots; a stand-in only against the stand-in's CA, made per deskboxd run and trusted for the
stand-in names only. A request inside a tunnel must name the tunnel's host and port, or it gets 421, so a shared front
end can't route the credential to another site. The policy is read per request, so a reset's deny-all reaches tunnels
that are already open.

The proxy terminates only TLS. After the 200 it reads the tunnel's first byte: a TLS handshake record (0x16) is
intercepted, and anything else is an opaque tunnel with no credential, dialled under the policy of that moment.
Browsers send ws:// through an HTTP proxy as CONNECT to port 80 with plain HTTP inside (RFC 6455 4.1), and a bare
allow entry allows port 80, so deciding by host alone broke ws:// to every credential host. Deciding by port would
guess wrong on explicit ports, which can carry either.

The proxy refuses TRACE and TRACK to a credential host (405, `bad_request`) before the credential goes in, in any
case, since some servers fold the method's case. An upstream that answers TRACE sends the request back, credential
included, and Apache does by default. Browsers never send either method (the Fetch standard forbids both), so no page
loses anything. Other hosts still get TRACE: there is no credential to leak.

An intercepted tunnel meets the egress caps (16) as any tunnel does. Its CONNECT passes the same checks first, in the
same order, and holds its connection slot for the tunnel's life; the requests inside come one at a time, so they take
no slots of their own. The proxy's own connection to the host is dialled and metered like any other: its 512-byte
charge and its TLS bytes both ways count against the session's budget, and a response the cap cuts drops the tunnel,
so a cut body can't look complete. Once the budget is spent, a request in a tunnel that is still open gets
`403 byte_limit` before the credential goes in. As on plain HTTP, the proxy's TLS asks the host for no encoding on the
sandbox's behalf and unzips nothing. Plain HTTP and intercepted HTTPS share one forwarding path, so the refusal codes
of 16 hold for both; a host certificate that does not verify is `502 upstream_cert_invalid`. Until its first request
an intercepted tunnel has dialled nothing, so it costs the budget nothing: its handshake with the proxy is deskboxd's
CPU, bounded by the slot cap.

The browser trusts the CA through its NSS store. The guest gets the CA's certificate as an argument (`--ca`, base64
DER). While Xvfb starts, it runs `certutil -N --empty-password` and `certutil -A -t C,,` on `$HOME/.pki/nssdb`. That
is the store chromium on Linux reads locally trusted roots from, with trust for TLS servers only: the store and flags
mkcert uses for Chrome. The cost is certutil (`libnss3-tools`) in the rootfs and two short commands per boot. PID 1's
reaper pauses while they run, so os/exec gets their exit status. They finish before the guest makes chromium's
DevTools pipe (25), so certutil never holds it.

Not chromium's `--ignore-certificate-errors-spki-list` with a pinned leaf key. Chromium's IgnoreErrorsCertVerifier
matches the listed hashes against every certificate the server sends, intermediates included, and on a match it
returns success without verifying anything, the name check included. The pinned public key is in every handshake the
sandbox sees. Anyone who learned it could add a certificate carrying that key to a chain of their own, and pass for
any HTTPS host the sandbox reaches through an opaque tunnel. With a real trust anchor, chromium still checks
signatures and names, and only the holder of the key can issue.

`deskbox verify` checks that the store trusts the CA, that the guest's argument is that certificate and no key, that
HTTPS to the credential host chains to it and carries a live credential, that the sandbox holds no private key, that
HTTPS to a host without a credential stays opaque, and that a reset brings a new CA.

In the VM, with N=20 per runtime, demo passes 17/17 and verify 25/25 on runc, crun and gVisor. The demo's
`06-https.png` shows the stand-in at `https://app.deskbox.test/` saying "credential valid for s-..., over HTTPS", with
no certificate interstitial, and the egress log has the intercepted CONNECTs and the GETs inside them with the
credential added. The two certutil commands took 7.6, 5.5 and 71 ms p50 on runc, crun and gVisor, and in all 30
measured cold boots they were done before X was ready, so chromium never waited for them (`results/nss-trust.txt`).
Cold boots did not slow down: 193, 201 and 1416 ms p50, against 187, 251 and 1986 in #1's run. The warm pool is
untouched, since a warm sandbox made its CA and store in the pool: a warm reset reaches the page request in 21, 17 and
133 ms p50.

## 27. Firecracker: a microVM per sandbox, the same guest over vsock, the VM as the boundary

`deskboxd --runtime firecracker` boots each sandbox as a Firecracker microVM (`internal/firecracker`), behind the same
`session.Runtime` interface. The runtime reads the OCI bundle the session manager writes for every runtime, and takes
the guest's arguments and the resource limits from it. The bundle's mounts, namespaces, capabilities and seccomp filter
are a container's, and the microVM does not use them.

What boots:

- Firecracker v1.18.0, the release binary, checked against its published sha256 (`vm/provision.sh`).
- A guest kernel deskbox builds in the VM (`image/build-kernel.sh`; 462 s to provision, the download included):
  Linux 6.18.62 from kernel.org, checked against the sha256 in kernel.org's signed `sha256sums.asc`, as an
  uncompressed arm64 Image. Its config is that of the kernel the release's `docs/getting-started.md` names,
  Firecracker's CI build of 6.18.62, kept in the repo (`image/kernel/firecracker-ci-aarch64-6.18.62.config`), with
  deskbox's options on top (`image/kernel/deskbox.config`: Yama). The build fails if one of deskbox's options does not
  survive olddefconfig, and provision builds again whenever the script or a config changes.
- An initrd that deskboxd writes at start from the installed deskbox-guest: /init, /dev/console and a mount point,
  in the kernel's newc cpio format. A changed guest needs no image rebuild.
- The shared rootfs as an ext4 image (`image/build-ext4.sh`: `mkfs.ext4 -d`, no journal; 4.2 s for 1.07 GB), on a
  drive Firecracker opens read-only, so the guest sees a read-only disk.

The guest as init. With `--microvm`, deskbox-guest is the kernel's PID 1, as root. It mounts the image (ro, nosuid,
nodev) and the kernel's devtmpfs for /dev. Then it mounts everything else the container spec mounts, from one table
(`oci.Mounts`): proc, devpts, /dev/shm, mqueue, a read-only sysfs and the five tmpfs dirs, but not the cgroup view.
It bind-mounts itself read-only where exec'd probes look for it, and switches root as switch_root does: `MS_MOVE` and
chroot, since an initramfs can't be pivoted away. It sets the host name, brings up loopback, and sets Yama's ptrace
scope to 1, as the VM has it for containers (21); a kernel without Yama fails the boot. It sets the spec's open-file
limit and environment, and the spec's pids limit as RLIMIT_NPROC, which the runtime passes as `--pids`. Then it
drops, on every thread:

1. every capability from the bounding set,
2. the groups, then gid and uid 1000,
3. no_new_privs and a seccomp filter.

It reads /proc/self/status back and exits if anything is left. That panics the kernel and ends the VM. From there the
same deskbox-guest runs as uid 1000.

vsock instead of Unix sockets. A microVM has no network device. Firecracker connects a guest's connection to host
port P to the Unix socket `<uds_path>_P`, so this runtime names deskboxd's listeners (`session.SocketNamer`):
`<sock dir>/v.sock_1024` for ctl and `v.sock_1025` for egress. The guest dials CID 2 on those ports instead of
`ctl.sock` and `egress.sock`. The protocol and the proxy are unchanged. Firecracker does not pass a guest's half-close
on to the host's socket (`results/firecracker/vsock-halfclose.txt`). So when the browser is done sending, the guest's
forwarder closes the egress connection whole. It does not when its write to the host failed: Firecracker turns the
host's half-close into a shutdown of both ways, and what the host sent before it is still to be read and passed on.
The forwarder then keeps reading the browser's side until it ends, since closing a TCP connection over unread bytes
is a reset, which drops what is still on its way to the browser.

Exec, for `deskbox verify`. The guest listens on vsock port 1026 only when deskboxd runs with `--allow-exec`, and
answers only CID 2. It runs each command as its child, so under its uid, limits and filter, and its reaper waits while
the command runs. A command's run ends at most 1 s after the command does, even if a child it left behind still holds
its output, so neither the reaper nor the next exec waits on such a child. deskboxd reaches it through Firecracker's
host socket (`CONNECT 1026`) and reads at most 4 MiB back.

The VMM on the host. Each Firecracker process:

- runs as the sandbox's unprivileged host uid (the one its container's session user would map to), with /dev/kvm's
  group, which deskboxd refuses if it is root's or can't open the device read-write;
- starts inside the sandbox's cgroup (`CLONE_INTO_CGROUP`), with the spec's limits: memory (the guest's plus 128 MiB),
  pids, CPU weight and cap, so the pool's low weight (23) and `--cpus` (20) work unchanged;
- runs in a network namespace that has only lo, under Firecracker's own seccomp filters;
- dies with deskboxd (Pdeathsig).

It is not jailed: there is no chroot or mount namespace, so it sees the VM's files as its uid does
(`results/firecracker/vmm.txt`). What it must pass or read, deskboxd makes with explicit modes, whatever its umask:
the state dirs and the sandbox's dir 0711, the initrd's dir 0755, the initrd and `vm.json` 0644.

Why:

- **The VM is the boundary.** The guest kernel is the sandbox's own, so namespaces inside it would protect nothing
  more. What still matters is that a renderer exploit can't become root in the guest: guest root can drive the
  virtio devices Firecracker emulates. So the sandbox's processes keep the container's identity and limits, and the
  calls that reach the most kernel are filtered.
- **The filter is a denylist.** It covers what the container profile denies and the escape probes test: keyrings,
  io_uring, bpf, perf events, userfaultfd, clone3, setns, new namespaces through clone and unshare, kernel modules,
  kexec, chroot and file handles. Each gets the errno the profile gives it, read from the profile: EPERM where a rule
  says so, else the default, ENOSYS. The mount calls are left out: the profile allows them, and the kernel's
  capability check refuses them, in a container and in a microVM alike. Compiling the container's allowlist to BPF
  would need a syscall table per architecture and libseccomp's rule semantics.
- **A kernel of deskbox's own, with Yama.** Firecracker's CI kernel has no Yama, so in a microVM a renderer could
  ptrace the browser process, which is dumpable and the same uid; ptrace scope 1 refuses that in a container (21).
  The config stays Firecracker's, so the kernel has what Firecracker tests. The source is kernel.org's, pinned by
  the hash kernel.org signs. The CI kernel instead comes from Amazon Linux's tree with Firecracker's patches, so
  olddefconfig drops the nine options only that tree has: four for its FIPS crypto module, SYSGENID, MICROVM,
  PARAVIRT_GUEST_CLOCK, ARCH_MEMORY_PROBE and a jitterentropy memory size (`results/firecracker/kernel.txt`). SYSGENID
  is a VM generation id for clones; clone hygiene (#6) did not need it back, since mainline's VMGenID reseeds the
  kernel's generator at each restore (29), and deskbox's options now pin VMGENID.
- **PID 1 is non-dumpable too.** The change of uid leaves it so, which keeps the session user from its /proc files,
  its DevTools pipe ends among them, even without Yama. verify therefore reads /proc/cmdline in place of PID 1's
  environment: in a microVM that environment is the kernel's, made from the boot command line.
- **RLIMIT_NPROC for the pids limit.** A container's cgroup counts the sandbox's tasks; the VMM's cgroup counts only
  Firecracker's threads. The session user owns every task in the microVM, so a per-user limit counts the same tasks,
  and a fork bomb stops at 1024 as in a container.
- **quiet** on the kernel command line: each console byte is an MMIO exit through the nested hypervisor. Without it,
  the kernel's part of a cold boot was 1906 ms p50 (N=5 runs, `results/firecracker/ab/`); with it, 169 ms (N=10, the
  full run).
- **2 vCPUs** by default: a cold boot took 2103 ms p50 with 1 (N=5, `ab/`) and 1812 ms with 2 (N=10).
- **1024 MiB per microVM by default, `--max` 3.** The range is 128 to 1536 MiB. deskboxd refuses a setup whose
  sessions and pool, each at its full memory plus its VMM's, would leave the machine under 1 GiB: four sessions and a
  pool of one need 5760 MiB of the VM's 5927. A booted microVM holds 533-551 MiB, but it keeps any guest memory it
  touches. It also refuses what would make that sum wrong or fail every boot: `--max 0`, which the session manager
  takes as 8, a negative pool, and a size outside the range.
- **No refill delay.** Warm resets showed none of gVisor's contention (p95 282 ms, the slowest of 10).

verify is runtime-aware where a VM differs (as in 13), and `/healthz` names the runtime. The user-namespace check
becomes "a kernel of its own": the first user namespace's identity map, and a boot with `--microvm`. The memory check
reads the VM's MemTotal (1007304 kB of 1 GiB). The rootfs check also reads the drive's ro flag. Two checks are new:
Yama scope 1 on every runtime, and for a microVM the pids limit as the session user's RLIMIT_NPROC. A container's
pids limit stays its runtime's: gVisor's own cgroup view shows none, since runsc puts the limit on the sandbox's host
cgroup.

In the VM, with N=10, demo passes 17/17 and verify 27/27, and every process in a sandbox cgroup is a VMM running as
an unprivileged uid. All 23 probes are refused as expected, 21 by the errno a runc sandbox gets; the other two by
the kernel's own checks: AF_PACKET wants a capability (a container's filter has no such family), and /proc/kcore is
root's (a container masks it). On the branch's first run, at a Mac load of 9 and on the CI kernel, a cold boot was
1812 ms p50: 2 ms of Firecracker, 169 ms of kernel and init, X ready 168 ms later, chromium's window 1366 ms after
that, and 135 ms of DevTools attach. A warm reset reached the page request in 229 ms p50, 282 p95, all of it
navigate: a fresh chromium's first navigate took 225 ms in a microVM, and a later one 10 ms. The run with the
review's fixes and deskbox's kernel was at a load of 21-33: a cold boot 2955 ms p50 (219 ms of kernel and init) and a
warm reset to the page 356 ms. An A/B that alternated the two kernels under one load showed no cost from deskbox's
(kernel and init 240-244 ms p50 against 251-372; `results/firecracker/ab/kernel-ab.txt`).

## 28. Firecracker snapshots: one template, a clone per sandbox, its CA swapped in after the restore

`deskboxd --runtime firecracker --snapshot`, off by default, starts every sandbox from one snapshot instead of a
boot.

- **The template.** The session manager keeps the runtime (`session.Snapshotter`) supplied with a snapshot under 30
  minutes old. A goroutine of its own boots a template as it would a pool sandbox (deny-all policy, the pool's CPU
  weight), through `StartTemplate`, which boots in full while `Start` goes on restoring from the snapshot before. Once
  the template's guest has said hello, the manager raises it to a live session's CPU weight, has the runtime snapshot
  it, and destroys it, so no session ever used it and its CA's key goes with it. The first snapshot is taken at
  start, and each next one when the last is 15 minutes old. A boot waits only while there is no snapshot under 30
  minutes old: at start, or after retakes have failed for 15 minutes; it fails with the latest attempt's error until
  the next attempt begins. The runtime waits until the template's cgroup uses under a twentieth of a CPU for two
  quarter-seconds in a row (60 s at most), lifts the cgroup's `memory.max`, pauses the VM and has Firecracker write a
  Full snapshot, with no fsync, to `/var/lib/deskbox/snapshot/run-<pid>/<id>/`. The files then become root's, 0640 to
  /dev/kvm's group. Restores use the new snapshot once it is written; the old one's files go once no restore is
  still loading from them.
- **The clones.** Every `Start` restores: a VMM as the sandbox's own uid, in its cgroup and network namespace, with
  its API socket in the sandbox's 0700 sock dir, loads the snapshot with the memory file as a File backend (mapped
  copy-on-write) and `vsock_override` set to the sandbox's own `v.sock`. Only a template's VMM and a clone's have an
  API socket; without `--snapshot` VMMs keep `--no-api`.
- **The guest.** With `--snapshot` the guest listens on vsock port 1027, host only, before the snapshot: its listeners
  outlive a restore, its connections do not. After the load the host sends the sandbox CA's certificate there. The
  guest swaps it for the template's in chromium's NSS store (certutil -D, then -A), keeps the message for verify,
  drops its ctl connection, attaches to its browser over DevTools again (within 30 s) and dials again with a new
  hello. It answers the host once the CA is in, so a failed swap fails the restore at once rather than at the
  hello's timeout.
- **A snapshot dir per deskboxd.** Each deskboxd keeps its snapshots in a dir of its own, `run-<pid>`, makes it again
  if it is gone, and removes only that dir when it stops; at start it removes what earlier ones left. Its shutdown
  cancels the boots no caller waits on, the pool's and the template's, and `vm/deskboxd.sh stop` waits until it has
  exited, with SIGKILL after 30 s.

Why:

- The session manager makes the template because it already makes all a booted sandbox needs: listeners, the
  deny-all proxy, the CA, the bundle, the hello. The runtime only pauses, saves and loads.
- A CA per clone, not one per snapshot, keeps decision 26: a reset still brings a new CA whose key never left
  deskboxd. One CA for all clones would share a key across sessions for the snapshot's life, and verify's "after reset
  the sandbox has a new CA" would fail. chromium reads its NSS store at each verification, so the swap needs no
  restart (`results/firecracker/snapshot/nss-live.txt`).
- `vsock_override` (Firecracker 1.18), not a working dir or a mount namespace per VMM: the clone's socket path is
  explicit and absolute.
- The memory file on disk, not the state dir's tmpfs: there it is page cache that clones share and the kernel can
  reclaim, where 1 GiB of tmpfs would not fit the VM beside four microVMs. The template's `memory.max` is lifted
  because under its 1152 MiB the file was written back and dropped as it was written, and a clone then read pages
  from disk (1774 major faults in one).
- An idle template: the hello comes while chromium is still starting, and every clone of a busy template finishes
  that start again. It is judged idle at a live session's CPU weight, since the check measures the CPU the template
  uses, not what it wants: at the pool's weight of 1, beside busy sessions, a template still starting reads as idle.
- The attach again before the hello: in the VM a clone's first DevTools exchange took longer than navigate's 2 s, so
  the guest typed the URL, and in a clone that slow the typed URL did not take: the browser stayed on `data:,` and
  the page never came. Made before the hello, that exchange is not a session's. 30 s, not boot's 5: a clone runs its
  vCPUs flat out for its first seconds, a minute on a loaded Mac, and one clone's attach took 22.8 s.
- Retakes in the background, 15 minutes ahead of the limit. In the first version the boot that found the snapshot
  too old dropped it and retook it inline: a restore that was loading from it lost its files, and a create waited for
  a whole template boot under the API's 90 s deadline, which a template took 108 s once at a high load.
- A dir per deskboxd: with one shared dir, a deskboxd still shutting down when the next one started would remove the
  dir as it exited, and every restore of the new one would fail from then on. The overlap happened in #5's first
  runs: an old deskboxd's pool boot ended 53 s after the next one had started.
- 30 minutes: a restored guest's wall clock resumed at the snapshot's time (on arm64; `clock_realtime` is x86 only),
  and a sandbox's CA is valid from an hour before it was made, so the clones of an older snapshot would have seen
  their own CA as not yet valid. Since #6 each clone sets its clock to deskboxd's at its restore, and the limit bounds
  how long clones share what their template's processes made instead (29).
- Off by default: clones share what their template's processes made before the snapshot, chromium's random state,
  memory layouts and profile identifiers among it (29; #34), and in this VM a clone's first page is slower than a
  booted microVM's.

In the VM, on #5's final code, at a Mac load of 10-35 (`results/firecracker/snapshot/`):

- Restore works. Firecracker loads the snapshot in 4 ms p50, the guest swaps its CA, attaches to chromium and says
  hello again, and clones pass verify 27/27, all 23 escape probes and the CA checks among them. Start to the guest's
  hello is 1.95 s p50 restored against 2.07 s booted (in alternated blocks, N=20 each), nearly all of it the CA
  swap. Clones share memory: of an idle clone's 254-264 MiB, 190-199 MiB is shared with the other clones, against
  538-548 MiB for a booted microVM, and with four microVMs the VM kept 1.8-1.9 GiB more available.
- A clone's first page is slow here: 6.6 s p50 from a create without a pool and 9.3 s with one, against 2.2 and
  0.27 s booted, and its first screenshot takes 3.6-6.0 s against 0.1. So the demo stops at its first page, which
  it gives 10 s. A booted guest's memory is 2 MiB transparent huge pages; a clone's is the snapshot's file in 4 KiB
  pages, and under nested virtualization a clone's first read of a page costs about 47 µs and its copy-on-write
  368-864 µs, against 2-5 µs per 4 KiB for a booted guest. Another clone at work beside it makes that worse: a
  restore beside a session's old clone took 20.9 s p50, against 1.5 s alone. Whether clones beat boots without
  nested virtualization is for the bare-metal runs; if they do not, the likely change is huge pages for clone memory,
  which Firecracker restores only through userfaultfd.

## 29. Clone hygiene: deskboxd's clock and a seed at each restore, and the kernel's VMGenID reseed, required

With `--snapshot`, each restore now makes the clone's clock and its kernel's random number generator its own before
the clone says hello again. What the template's processes made before the snapshot stays every clone's (the table
below); #34 is to change that.

- **deskboxd's message.** The restore message on vsock port 1027 carries, with the sandbox's CA, deskboxd's clock,
  read as the message is written, and 32 bytes from `crypto/rand`.
- **The clock.** The guest sets `CLOCK_REALTIME` to deskboxd's clock. A restored arm64 guest's wall clock resumes at
  its snapshot's time (Firecracker's `clock_realtime` is x86 only): on main a clone restored 6 min 40 s after its
  snapshot read 6 min 39 s behind. Setting the clock needs `CAP_SYS_TIME`, and the guest is the session user well
  before the snapshot, so a guest that may be snapshotted (`--snapshot`: a template) keeps that one capability, in
  PID 1's permitted and effective sets only, with empty bounding, inheritable and ambient sets and no_new_privs, so
  that no child of PID 1 can have it. As it sets the clock it gives the capability up on every thread and checks that
  none is left: a clone's PID 1 has no capability by its hello, as a booted microVM's.
- **The kernel's random number generator.** Firecracker 1.18 gives an arm64 guest a VMGenID device, a
  `microsoft,vmgenid` node in its device tree, and at each snapshot load writes a new 16-byte generation ID and raises
  the device's interrupt. deskbox's kernel has the vmgenid driver (`CONFIG_VMGENID`: Firecracker's CI config has it, and
  deskbox's options pin it, so a kernel without it fails its build). In that interrupt, as the VM resumes, the driver
  mixes the new ID into the kernel's pool and reseeds the generator at once (`add_vmfork_randomness`); the reseed also
  draws on the guest's arch seed source, KVM's SMCCC TRNG, which is the deskbox VM's kernel's generator. The kernel logs
  `random: crng reseeded due to virtual machine fork`. The guest refuses the restore unless its log holds more such
  lines than it did at boot, and waits up to 10 s for that. It also writes deskboxd's 32 bytes to `/dev/urandom`.
- **The record.** The guest keeps the restore message for verify without its seed, and with the clock it resumed
  with.
- **verify on clones** takes two clones of one snapshot: its first session's and the next one's, or, if those two
  come from two snapshots, one more. Each kernel must have logged one VMGenID reseed; no two of the clones may have
  the same random UUID, boot ID or urandom bytes; and each clone's clock must be within 5 s of deskboxd's (read from
  deskboxd's `Date` header) and refuse the session user's `date -s`.

Why:

- **The kernel's own reseed, required, not the host's bytes.** VMGenID reseeds as the VM resumes, in the interrupt
  Firecracker raises with the restore, and needs no privilege in the guest. deskboxd's bytes come only with the
  restore message, and could not reseed the generator without `CAP_SYS_ADMIN`: a write to `/dev/urandom` mixes them
  in uncredited; crediting them with `RNDADDENTROPY` does not reseed a generator that is already initialized (only
  the credit that initializes it does); only `RNDRESEEDCRNG` or a VM fork reseeds at once. Both ioctls need
  `CAP_SYS_ADMIN`, which PID 1 would have to keep from the template's boot to the clone's restore: root in all but
  name. So the guest requires the VM fork's reseed and fails without it, and deskboxd's bytes are in the pool for the
  generator's next reseed, at most a minute later.
- **The log is the signal.** 6.18's vmgenid driver sends no uevent for a new ID (the kernel image has no
  `NEW_VMGENID`) and has no sysfs file: the reseed's log line is the one trace it leaves, and the guest kernel leaves
  `kernel.dmesg_restrict` at 0, so PID 1 reads it as the session user. A kernel that restricts it fails the template's
  boot, before any snapshot, with an error that says so. A kernel without the driver, or a VMM without the device,
  would leave every clone of a snapshot one generator until its next reseed, and on main nothing caught that.
- **One capability for one call, in PID 1, not a root helper.** A helper that stayed root would be a privileged
  process for each clone's whole life. `CAP_SYS_TIME` lasts from the template's boot to the clone's restore message,
  while no session has used the VM, and only PID 1 has it, which no other process may trace: it is non-dumpable, and
  Yama's scope is 1.
- **The clock from deskboxd's message, not from inside the guest.** The guest's PTP clock (ptp_kvm) and RTC are
  root's, and the kernel reads the RTC only at boot. The message comes anyway, and deskboxd's clock is the one the
  sandbox's CA and the egress log are dated by. The clone's clock is behind it by the message's way to the guest,
  which verify's 5 s covers.
- **The restore port, not the ctl connection.** The ctl connection is the template's until the guest dials again
  after the restore; port 1027 is the one the guest listens on across it. Its answer comes before the hello, so a
  clone that can't set its clock or did not reseed fails its restore at once.
- **No SYSGENID.** Decision 27 left out Amazon Linux's SYSGENID, which clone hygiene might want back. It is not in
  mainline, and what it adds is a generation counter for userspace libraries that watch it (`/dev/sysgenid`, read by
  AWS-LC); chromium's BoringSSL does not. The kernel's own reseed is VMGenID's, which mainline has.
- **The 30-minute snapshot age stays.** It no longer bounds a clone's clock, which is right from its restore on. It
  bounds how long one template's processes, and what they hold, are shared: only clones restored within 30 minutes of
  one another share them.
- **One more clone when the first two come from two snapshots.** A pool clone waits for its claim however long, and
  the snapshot is retaken every 15 minutes, so on a deskboxd idle for longer verify's first session claims a clone of
  the snapshot before, and the next session's comes from the new one. Each template's arguments hold its own CA, so
  verify tells them apart: clones of two snapshots show nothing about one snapshot's, and failing on them would fail
  a healthy deskboxd. The session manager could drop the pool's clone at each retake instead, but that clone is no
  less its own: its clock and its kernel's reseed are its restore's.

What each clone has of its own, and what stays its template's (two clones of one snapshot side by side in
`results/firecracker/snapshot/hygiene/cloned.txt`; verify):

| Each clone's own, from its restore | Still the template's, in every clone |
|---|---|
| The kernel's random number generator: what `getrandom` (its vDSO form too: the reseed's new generation drops the state it keeps), `/dev/urandom` and `/proc/sys/kernel/random/uuid` give | Every process from before the snapshot, as it was: chromium's browser (the same PID, start and memory layout in both clones), its zygotes, GPU, network and storage services and renderers, Xvfb, the crash handlers and deskbox-guest. So are their memory layouts, stack canaries and pointer guards, and the random state they keep in process, such as BoringSSL's per-thread generators and the seeds of V8 isolates made before the snapshot |
| The memory layouts and stack canaries of the processes started after the restore | The renderers chromium forks after the restore: they come from the template's zygote, so they share its layout and canary across clones, as renderers do within one chromium (by fork; not measured here) |
| The boot ID: the kernel makes it at its first read, and nothing in the template reads it | chromium's profile from its start: in `Local State` its randomization sources (`limited_entropy_randomization_source`, `low_entropy_source3`), autofill's ablation seed and its session ID counter (written after the restore, from the template's memory), and its singleton cookie and socket dir |
| The wall clock | The monotonic clock, boot time and uptime, which go on from the snapshot's, as monotonic time must |
| uid, cgroup, sockets, credential and CA (decision 28) | The NSS store but for its CA; the host name and the rootfs's machine ID, which every sandbox of every runtime shares |

deskbox-guest draws no randomness after the restore; its Go runtime's map seeds are the template's, and nothing secret
rests on them. Restarting chromium in each clone would make most of the right column the clone's own, but that start is
what the snapshot saves, and the new chromium's memory would be the clone's own where clones now share their template's
(28). In this VM a chromium started fresh in a clone took 170-231 s to print a page, against 1.9-2.6 s in a booted
microVM (below). So #6 makes the clone's own what the kernel and the clock give, and verify's check says only that:
"randomness from the kernel". #34 is to measure a restart on bare metal (#16) too and decide; until then `--snapshot`
stays off by default (28).

In the VM (`results/firecracker/snapshot/hygiene/`): the integration run, on the integrated code (d8b05d8), each step
started once the Mac's load was under 30 (1 min) and 35 (5 min), and the build agent's run of a622cbe, the same
restore code, at 9-25, where noted:

- verify passes 29/29 on clones, the two new checks and all 23 escape probes among them. Its second clone resumed
  2 min 26 s behind deskboxd's clock and read within a second of it after its restore; its first, the pool's, had
  resumed 0.56 s behind. Each kernel logged one VMGenID reseed, and the two clones' UUIDs, boot IDs and urandom bytes
  differed. On main a clone restored 6 min 40 s after its snapshot read 6 min 39 s behind (`before.txt`, the build
  agent's).
- After a retake, on the same deskboxd 15 minutes on (`retake/verify.json`), verify passes 29/29 with three clones:
  the pool's, restored from the first snapshot 12 minutes before and still on deskboxd's clock, and two of the new
  snapshot, which it compared. Its first two came from two snapshots, which failed the check before the fix.
- The new steps cost about 0.2 s of a restore at a load of 20-23 (N=10, `restore-steps.txt`): the clock set 152 ms
  p50 (p95 310 ms), most of it the capability drop on every thread of a clone whose memory is still cold; the seed
  20 ms; the reseed check 35 ms. The CA swap took 2.09 s. The build agent's run, at a load of 9-13, had 76, 6 and
  9 ms, and 1.57 s. Restore to hello was 3.47 s p50 here (1.57-7.39 s, N=10, `hello-snapshot.txt`), against 1.92 s
  in the build agent's run and 2.23 s in #5's at 14-20: a clone's restore moves with the Mac's load.
- A clone's first page is alike with and without the clock set (the build agent's A/B, `first-page-ab3.txt`).
  Alternated at a load of 10-16, it was 8.2 s p50 for #6 (6 runs) and 8.1 s for #6's code without its
  `clock_settime` (6 runs); main had 6.3 s (4 runs). Every navigate went over DevTools. An earlier alternation at a
  load of 17-25 had #6 at 26.6 s against main's 19.7 s (`first-page-ab.txt`); the control's run shows that was the
  load.
- Two clones of one snapshot side by side (`cloned.txt`): the kernel's uptime, boot ID, UUID and urandom bytes, a new
  process's layout and the clock differ. chromium's browser process (PID, start, text, libc and stack), Xvfb's layout
  and chromium's profile identifiers are the same.
- A chromium started fresh, with the guest's flags, printed a page in 1.9-2.6 s in a booted microVM and in 170-231 s
  in a clone (N=3 each, at a load of 26-59; `fresh-chromium.txt`): the start a restart in each clone would add, and
  where #34 starts. Why a clone's is that slow is #34's to find.
- The guest kernel rebuilt with VMGENID pinned is the same image as before (sha256 5b864c49, `e2e.txt`).
- The booted microVMs' regression on the integrated code passes demo 17/17, verify 27/27 and the 23 probes, every
  create and reset over DevTools; a warm reset reached the page request in 437 ms p50 and a cold create in 3.81 s, at
  a load of 19-26 (`regression/`; the build agent's run had 300 ms and 2.93 s at 9-13).

## 30. v1: milestones with gates, designed in `docs/design/`

The design for v1 is `docs/design/ARCHITECTURE.md`, and the order of work is `docs/design/PLAN.md` (#35). v1 is a
signed release that other people install on a Mac or a Linux host and drive from their own code. The work is 11
milestones on GitHub. Milestones 1-5 are done. From milestone 6 on, each milestone's gate must pass before the next one
starts. A gate lists pass conditions that a test or a run can check, and where the evidence goes. PLAN.md holds each
gate, and the milestone's description on GitHub is the same text. Milestones have no due dates. ARCHITECTURE.md §14
lists what v1 leaves out, each with its reason. That closes decision 22's open point: capture in the guest,
independent of actions, is out of scope for v1.

Why:

- **Gates, not dates.** Milestones 1-5 were built in parallel, before any gate was written. A gate written first says
  what done means, and a run checks it. The owner's steps, the x86 PC, the nights of fuzzing, the outside review and
  the testers set the calendar. Dates set before those are known would only slip.
- **One home for each kind of fact.** PLAN.md holds the gates and what needs the owner. ARCHITECTURE.md holds each
  decision's reason and evidence. This file still logs each decision as it is made.

To change it: change a gate in PLAN.md and its milestone's description together. Set due dates once the PC is ready.

## 31. v1 platforms: Linux on amd64 and arm64, and Apple silicon Macs through Lima

v1 supports Linux hosts on amd64 and arm64 with Debian 13 or Ubuntu 26.04, and Apple silicon Macs with an M3 or later
on macOS 15 or later, through a Lima VM (ARCHITECTURE.md §10.2). An M1 or M2 Mac is not claimed unless a tester passes
the quickstart on one. v1 leaves out Windows, Intel Macs, SELinux distributions and arm64 bare metal. CI runs on
GitHub's `ubuntu-26.04` and `ubuntu-26.04-arm` runners. The owner's x86 PC with KVM runs the bare-metal gate
(milestone 7). It is never a self-hosted runner for this public repo.

Why:

- **Only what a machine tests.** A platform is claimed when a machine runs its quickstart and its checks. No such
  machine exists for the platforms left out.
- **M3 or later.** Firecracker on a Mac needs nested virtualization in the Lima VM (decision 1), and that needs an M3
  or later on macOS 15 or later. An M1 or M2 runs the containers only.
- **No self-hosted runner.** A fork's pull request could run code on the PC.

To change it: give the platform a test machine and a quickstart run.

## 32. The default runtime and `--snapshot`: two rules, written before the bare-metal run

deskboxd defaults to runc until milestone 7's verdict. Then each platform's default is the first of firecracker, runsc
and runc that passes the default-runtime rule in that platform's N=20 run (ARCHITECTURE.md §3.4): demo, verify, the
probes and the attacks pass; warm reset to first page request p95 is under 1 s; and cold create to first page request
p50 is under 3 s. `--snapshot` stays opt-in, and v1 claims it only if the snapshot rule passes on the x86 PC (§7.5).
Otherwise the flag stays, marked experimental. Every runtime stays available by flag. `results/x86/verdict.txt`
applies both rules (milestone 7).

Why:

- **runc is the weakest boundary.** runc and crun share the host's kernel with the sandbox (on a Mac, the Lima VM's).
  A stranger who installs deskbox gets the default, so the default is the strongest runtime that is fast enough on
  their platform.
- **Rules before numbers.** Two Lima runs of booted microVMs disagree on both bars (§3.4), and nothing has run on bare
  metal yet. A rule written before the run can't be bent to fit its result.

To change it: the owner may change a rule until #16's run starts, not after. #63 copies both rules into this file
before that run.

## 33. A default install serves the API only on its Unix socket

From milestone 8, a default install serves the API on `/run/deskbox/api.sock` to members of the `deskbox` group, and
opens no TCP port (ARCHITECTURE.md §8.2). TCP is on only with `deskboxd --listen 127.0.0.1:<port>`, and stays
loopback only. From milestone 6, the TCP API answers 403 to a foreign Host header, to any request with an Origin
header and to a body without `Content-Type: application/json` (#52). Remote callers use `ssh -L` to the socket. Every
member of the group can drive every session, and v1 says so.

Why:

- **The kernel names the caller.** On the socket, the kernel reports each caller's uid and groups (decision 18). The
  TCP API has no authentication: anyone with a shell on the host can drive every sandbox, and a web page in a browser
  on the same host may be able to call it (not tested yet; #52).
- **No new authentication to build.** ssh already authenticates remote callers. A remote TCP API, mTLS and
  per-session owners are out of scope for v1 (ARCHITECTURE.md §14).

To change it: start deskboxd with `--listen`.

## 34. Releases: one SemVer, signed with minisign on the owner's machine, on GitHub Releases

One SemVer from the git tag covers the binaries, the image and the kernel. The first tags are v1.0.0-rc.1, then an rc
from the release commit if the review's fixes change the code, then v1.0.0. Within v1 the `/v1` API only grows: CI
fails on a removed path, field, enum value or error code (milestone 9). CI builds the release, attests its provenance
and drafts it. The owner's machine rebuilds it, compares the bytes and signs with a minisign key that never leaves
that machine. Only the public key is in the repo (ARCHITECTURE.md §10.4). Releases ship on GitHub Releases, through
`go install` and through `pip install git+https://...`. None of these needs an account.

Why:

- **One version per report.** A bug report names one version, and the image and the kernel can't drift from the
  binaries.
- **The key stays off CI.** A compromised workflow could use a key held in CI. The rebuild checks CI's bytes against
  the tagged commit's.
- **No channel that needs an account.** An apt repository, a Homebrew tap, PyPI and the like each need an account,
  which only the owner can open.

To change it: sign in CI with a key held there, and accept that a compromised workflow could use it. Pushing tags,
making the key and opening a channel are the owner's (PLAN.md, Needs you).

## 35. Evidence: every number names its file, and new files carry their commit, date and load

Every speed, density, safety or ease number in the docs names its file under `results/`, and matches it. Where no file
exists, the docs say "not measured" or "designed, not built". From milestone 6 on, each new text file under
`results/` keeps the command and its output, with the commit, the date and the machine's load in its header
(ARCHITECTURE.md §2.6). Docs lint checks the paths and the links (#38).

Why: timings here move with the Mac's load, which other workflows' VMs set (`results/e2e.txt`). A number without its
commit and load can't be compared with another one.
