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
- keep any state across a reset
- run anything as host root, or reach another sandbox's sockets

How each piece works is in [DECISIONS.md](DECISIONS.md); the checks that test these claims are `deskbox verify` and
`hack/host-uids.sh`, with results in [results/](results/README.md).

## Known limits

- The TCP API on 127.0.0.1:18170 has no authentication: anyone who can reach it can drive every sandbox.
  `deskboxd --socket` serves the API on a Unix socket that admits only the uids and the group given with
  `--allow-uid` and `--allow-gid`, as the kernel reports them (SO_PEERCRED, SO_PEERGROUPS); `--listen=` turns the TCP
  API off. Every allowed caller can drive every session.
- Credential injection covers plain HTTP only; HTTPS goes through an opaque CONNECT tunnel.
- runc and crun share the VM's kernel with the sandbox; gVisor is the stronger boundary. Chromium runs with
  `--no-sandbox` because the sandbox's seccomp filter denies the user namespaces chromium's own sandbox needs.
- The guest is untrusted, and deskboxd parses its messages; size caps and strict framing limit that surface. Go fuzz
  targets cover that framing, the allow rules and the proxy's request and response handling, but each runs only
  30 seconds per pull request and once a week (`.github/workflows/fuzz.yml`).

A report that finds a way past one of these limits is still welcome.
