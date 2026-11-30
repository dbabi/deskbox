# Status

Updated 2026-11-29.

## v0: done

| Done-when item | Evidence |
|---|---|
| A session starts; a scripted driver opens a page, takes screenshots and types | `results/<runtime>/demo/demo.json`, `01-page.png` ... `05-after-reset.png` |
| Egress outside the allowlist fails | `results/<runtime>/verify.json` (proxy 403s, CONNECT refused, no route, no DNS), `demo/04-blocked.png` |
| Reset returns the session to a clean state | `verify.json` (marker files gone, credential rotated), `demo.json` (cookie jar empty after reset) |
| `results/` has the start and reset times | `results/<runtime>/bench-pool1.json`, `bench-pool0.json`, summary in `results/README.md` |

Runtimes: runc, crun and gVisor (runsc, systrap platform) all pass the same demo (10/10) and isolation checks
(18/18), with no sandbox process running as host root and no cgroup left behind. The latest run is after the fuzzing
fixes (#26). Numbers in `results/README.md`: warm-pool reset to first page request p50 371 ms (runc), 271 ms (crun),
552 ms (gVisor); without a pool 488, 455 and 2055 ms. v0's run gave 241, 236 and 477 ms warm; the latest run shared
the Mac with other VMs (`results/README.md` reads the difference). About 200 MiB per runc session, 260 MiB per gVisor
session.

## What works

- `deskboxd` in the Lima VM: loopback API, warm pool, per-sandbox egress proxy, stand-in upstream.
- Computer-use actions (Anthropic tool vocabulary) over X11/XTEST, screenshots via GetImage.
- Egress allowlist with pinned dialing and non-public refusal; per-session fake credentials injected on plain HTTP.
  Allow rules match host names only, so a malformed name costs no lookup.
- Reset swaps in a warm sandbox and revokes the old credential.
- Unit tests for every package (`go test -race ./...`), `go vet`, gofmt, shellcheck on all scripts.
- Go fuzz targets for the guest framing, the allow rules and the proxy, with seed corpora under `testdata/fuzz`. CI
  runs each for 30 s on every pull request and weekly (`.github/workflows/fuzz.yml`).

## Next

0. Navigate without the keyboard: most of the warm reset time is keystroke navigation (DECISIONS.md 11).
   Also pace pool refills behind active sessions (gVisor's warm p95 reached 4-7 s in v0's run, 0.7 s in the latest
   N=10 run; it looks like refill contention).
1. Firecracker backend. Nested KVM works in the VM (`KVM_CREATE_VM` and `KVM_CREATE_VCPU` succeed). Plan: the same
   guest over vsock (Firecracker maps guest vsock ports to host Unix sockets, which is what deskboxd already listens
   on), boot once, snapshot after the browser is up, restore per session. Expected win: reset as a memory-snapshot
   restore, and clones sharing the snapshot's pages copy-on-write.
2. HTTPS credential injection: per-session CA in the sandbox's NSS store, TLS interception only for credential hosts.
3. A real Claude computer-use loop against the API (owner's step: needs a real key).
4. Video capture (ffmpeg x11grab in the guest, or frames from GetImage).
5. Density beyond 6 sessions; per-session CPU caps.
6. Keep the fuzz corpus between the weekly runs, so the search goes deeper over time; today each run starts from the
   checked-in seeds.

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

## Blocked

Nothing.

## Runs for the x86 PC later

- Firecracker and gVisor's KVM platform on bare-metal KVM, to compare with the nested-virt numbers here.
- The same `hack/e2e.sh` on amd64 (seccomp profile and builds already cover amd64).
