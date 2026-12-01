# Security policy

deskbox is early alpha: a testbed for the isolation layer under computer-use agents. Do not use it to protect
anything that matters yet.

## Reporting a vulnerability

Report security problems privately. Do not put any details in a public issue.

1. Open the repository's **Security** tab.
2. Choose **Report a vulnerability**, or go straight to `https://github.com/dbabi/deskbox/security/advisories/new`.

## What deskbox claims

A sandbox should not be able to:

- reach any network destination except through its egress proxy, and through the proxy only hosts on its session's
  allowlist, and only names that resolve to public addresses
- read the credential the proxy adds for it, or another session's
- read the private key of the CA its proxy terminates TLS with, or another sandbox's
- keep any state across a reset
- run anything as host root, or reach another sandbox's sockets

How each piece works is in [DECISIONS.md](DECISIONS.md); the checks that test these claims are `deskbox verify` and
`hack/host-uids.sh`, with results in [results/](results/README.md). Nothing tests the last claim, another sandbox's
sockets, from inside a sandbox yet (#48).

## Known limits

- The TCP API on 127.0.0.1:18170 has no authentication: anyone who can reach it can drive every sandbox.
  `deskboxd --socket` serves the API on a Unix socket that admits only the uids and the group given with
  `--allow-uid` and `--allow-gid`, as the kernel reports them (SO_PEERCRED, SO_PEERGROUPS); `--listen=` turns the TCP
  API off. Every allowed caller can drive every session. deskboxd doesn't check the Host or Origin header on the TCP
  API yet, so a web page in a browser on the same machine may be able to call it. That is not tested (#52).
- For credential hosts the proxy terminates the sandbox's TLS. Each sandbox's browser trusts a CA of that sandbox's
  own for every name, so deskboxd's proxy can read and change that sandbox's HTTPS to its credential hosts. The CA's
  key lives only in deskboxd's memory and goes away with the sandbox. TLS to any other host is an opaque tunnel.
- Intercepted HTTPS is HTTP/1.1 only and drops WebSocket upgrades, so wss:// to a credential host fails. Browsers
  send ws:// through CONNECT too, and since the proxy terminates only TLS, ws:// to a credential host is an opaque
  tunnel without the credential.
- A credential host that sends request headers back, such as a debug endpoint, shows the sandbox its credential. The
  proxy refuses TRACE and TRACK to credential hosts, the methods that do this on any server that answers them.
- Under Firecracker (`--runtime firecracker`) the microVM is the boundary and its kernel is the sandbox's own. Inside
  it the guest drops to the session user and filters a denylist of calls, which takes its errnos from the container
  profile but is not its allowlist. deskbox builds that kernel itself (`image/build-kernel.sh`: kernel.org's source,
  Firecracker's CI config, and Yama), and the guest sets ptrace scope 1, as the VM does for containers. The session
  user's tasks are capped by RLIMIT_NPROC in place of a container's pids.max. The VMM is not jailed: it has no chroot
  or mount namespace, and runs as the sandbox's unprivileged uid in its own cgroup and network namespace, under
  Firecracker's seccomp filters. With `deskboxd --allow-exec` (tests only) the guest runs commands the host sends to
  its vsock port 1026.
- With `deskboxd --snapshot` (Firecracker only, off by default) every microVM is a clone of one snapshot of a template
  that no session used. Each clone gets its own uid, cgroup, sockets, credential and CA, which its guest swaps into
  chromium's store after the restore. Its kernel reseeds its random number generator as it resumes, at the new VM
  generation ID Firecracker gives each restore (VMGenID), and the guest refuses the restore unless the kernel's log
  shows that reseed: what any process draws from the kernel after the restore is the clone's own, and so are the
  memory layouts and stack canaries of the processes it starts. The guest also adds 32 bytes from deskboxd to the
  kernel's pool, and sets its wall clock to deskboxd's: for that one call a guest that may be snapshotted keeps
  CAP_SYS_TIME, in PID 1's permitted and effective sets only, so no child can have it, and gives it up as it sets the
  clock, before the clone says hello. The rest of the template's state is every clone's: what its processes made
  before the snapshot, chromium's among them, such as their memory layouts, stack canaries, the random state they keep
  of their own and the identifiers in chromium's profile (#34 is to make them each clone's own); and the kernel's
  monotonic clock and uptime, which go on from the snapshot's. deskboxd retakes the snapshot every 15 minutes and
  restores no clone from one 30 minutes old, so only clones restored within 30 minutes of one another share a
  template's state. The snapshot's files hold the template's whole memory: they are on the VM's disk, root's and
  readable by the kvm group the VMMs run with, and deleted when deskboxd stops (or, after a deskboxd that was killed,
  when the next one starts). Each clone's VMM keeps an API socket, in its sandbox's 0700 sock dir.
- runc and crun share the VM's kernel with the sandbox; gVisor is the stronger boundary. Chromium runs with
  `--no-sandbox` because the sandbox's seccomp filter denies the user namespaces chromium's own sandbox needs. At
  Yama ptrace scope 0, a process in a runc or crun sandbox seized its PID 1
  ([results/ptrace-scope.txt](results/ptrace-scope.txt)). `vm/provision.sh` sets scope 1, but deskboxd doesn't check
  it yet (#53).
- `vm/provision.sh` downloads gVisor's latest release and checks it only against a hash from the same server (#39).
- The dev VM mounts your clone of the repo writable at `/deskbox`. Code that escapes a sandbox to the VM's root could
  change files there that your Mac runs later, such as `hack/e2e.sh`. In milestone 8 the installed Mac VM has no host
  mount, and the dev VM mounts the clone read-only.
- The guest is untrusted, and deskboxd parses its messages; size caps and strict framing limit that surface. Go fuzz
  targets cover that framing, the allow rules and the proxy's request and response handling, but each runs only
  30 seconds per pull request and once a week (`.github/workflows/fuzz.yml`).

A report that finds a way past one of these limits is still welcome.
