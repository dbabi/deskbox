# deskbox: Build Plan (v1, matches ARCHITECTURE.md)

**What we're building:** deskbox gives an AI agent a throwaway Linux desktop with one web browser, driven through a
small HTTP API: screenshot, click, type, key. Each session runs in its own sandbox, a container or a small virtual
machine, with no network but loopback. Its only way out is a proxy outside the sandbox. The proxy lets through only the
hosts the caller allowed, and it adds the session's credentials on the way out. A reset throws the sandbox away and
gives the session a new one. deskbox is for people who build, train, test or attack computer-use agents on their own
machines. Today they use Anthropic's computer-use demo container, a hosted desktop such as E2B's, or a Docker setup of
their own. v1 is a signed release that a stranger installs on a Mac or a Linux host and drives from their own code.

**Where the details live:** every technical decision, its reason and its evidence are in
[`ARCHITECTURE.md`](ARCHITECTURE.md), the two rules milestone 7 applies (§3.4 and §7.5) and where each milestone's
evidence goes (§13) among them. [`DECISIONS.md`](../../DECISIONS.md) logs each decision as it was made, by section.
Every measured number has its command and output under [`results/`](../../results/README.md).
[`STATUS.md`](../../STATUS.md) says what works now, and [`SECURITY.md`](../../SECURITY.md) says what deskbox claims and
its known limits. The milestones and issues are on [GitHub](https://github.com/dbabi/deskbox/milestones?state=all).
This plan sets each milestone's description there to its gate below, word for word; until a description is set, this
file is the gate. This file covers only the order of work, the gates and what needs the owner.

## Defaults (already decided; change any time)

| Item | Default | Decided, and how to change it |
|---|---|---|
| Name | `deskbox`: the daemon `deskboxd`, the CLI `deskbox` and the guest `deskbox-guest`. | Decided with v0. |
| License | Apache-2.0 ([`LICENSE`](../../LICENSE)). Code and data taken from agentbox (same owner, Apache-2.0) say where they came from. | Decided with v0. |
| What a session is | One chromium on Xvfb at 1280x800, in a sandbox with no network but loopback. The API takes the actions of Anthropic's computer-use tool, plus `navigate` (`DECISIONS.md` §7). A full desktop is out of scope for v1. | Decided with v0. |
| Platforms | Linux hosts on amd64 and arm64, and Apple silicon Macs with an M3 or later, through a Lima VM. An M1 or M2 Mac is not claimed unless a tester passes the quickstart on one. No Windows, Intel Macs, SELinux distributions or arm64 bare metal in v1: there is no machine to test them on. | Decided 2026-12-01. To add a platform: give it a test machine and a quickstart run. |
| Host OS | Debian 13 and Ubuntu 26.04 on Linux; macOS 15 or later on a Mac, since Firecracker there needs nested virtualization. The sandbox image is Debian 13, where chromium is a real package (`DECISIONS.md` §1). | Decided 2026-12-01; the image with v0. |
| Runtimes | runc, crun, runsc (gVisor) and firecracker, each available by flag. Until milestone 7's verdict, `deskboxd` defaults to runc. The default per platform then comes from the default-runtime rule (ARCHITECTURE.md §3.4). `--snapshot` stays opt-in, and ships only if the snapshot rule passes (§7.5). | The rules: decided 2026-12-01. The owner may change a rule until #16's run starts, not after. |
| Language | Go 1.26.11 with two dependencies, `github.com/jezek/xgb` v1.3.1 and `golang.org/x/sys` v0.50.0 ([`go.mod`](../../go.mod)). The Python client uses the standard library only (milestone 9). | Decided with v0. |
| API | HTTP and JSON. From milestone 8, a default install serves it only on a Unix socket, to members of the `deskbox` group. TCP stays loopback only. Remote callers use `ssh -L` to the socket (`DECISIONS.md` §18). | The socket: decided with #12. The socket-only default: decided 2026-12-01; to change it, start `deskboxd` with `--listen`. |
| Team and time | One owner, working with coding agents. About 72-100 engineer-days of required work for milestones 6-11: about 14-20 weeks for one engineer. Add 3-5 days that depend on milestone 7's verdict, and 0.5-1 day of optional work. The owner's hands-on time is about 12-13 hours, plus finding a reviewer and 6 testers. | Decided 2026-12-01. The estimates are guesses. |
| Test machines | The owner's Apple silicon Mac (an M5 Pro) runs one Lima VM: vz with nested virtualization, 4 vCPUs, 6 GiB, Debian 13 ([`results/README.md`](../../results/README.md)). CI runs on GitHub-hosted `ubuntu-26.04` and `ubuntu-26.04-arm` runners. The owner's x86 PC with KVM runs the bare-metal gate. It is never a self-hosted runner for this public repo. | Decided 2026-12-01. Setting up the PC is the owner's (Needs you, item 1). |
| Release channel | GitHub Releases, `go install` and `pip install git+https://...`. No channel that needs an account. | Decided 2026-12-01. Opening an account-based channel is the owner's (Needs you, item 15). |
| Versioning | One SemVer from the git tag covers the binaries, the image and the kernel. The first tags are v1.0.0-rc.1, then an rc from the release commit if the review's fixes change the code, then v1.0.0. Within v1 the `/v1` API only grows: CI fails on a removed path, field, enum value or error code (milestone 9). | Decided 2026-12-01. Pushing tags is the owner's (Needs you, item 14). |
| Signing | minisign. CI builds, drafts and attests. The owner's machine rebuilds, compares the bytes and signs. Only the public key is in the repo. | Decided 2026-12-01. Making the key is the owner's (Needs you, item 10). To change it: sign in CI with a key held there, which a compromised workflow could then use. |
| Evidence | Every speed, density, safety or ease number in the docs names its file under `results/`, and matches it. From milestone 6 on, each new text file keeps the command and its output (`AGENTS.md`), with the commit, the date and the machine's load in its header; some older files lack the load or the commit (ARCHITECTURE.md §2.6). | Decided 2026-12-01. |
| Security reports | GitHub's private vulnerability reporting, which is on today ([`SECURITY.md`](../../SECURITY.md)). | Decided with v0. |
| Calendar | No due dates on milestones: the owner's steps, the PC, the nights of fuzzing, the review and the testers set the calendar, and dates set before those are known would only slip. | Decided 2026-12-01. To change it: set due dates once the PC is ready. |

## Where we are (2026-12-01)

**Milestones 1-5 are built and merged on `main` at `1478839`. Every item of their gates passed, on files under
`results/` or, where the gate says so, on unit tests in CI. Most of it is #31's run on `b93bb1e` and #6's on
`d8b05d8`; the Run column names each older one. Milestones 6-11 have not started, except this design (#35). Every
number so far comes from one Lima VM on one Mac, under nested virtualization. Nothing has run on bare metal, with a
real model, or on anyone else's machine.**

The work landed as 16 squash-merged pull requests (#17 to #30, #32 and #33): one for each of the 15 closed issues, and
#21 for `deskbox agent` (#10). Milestones 1-5 were built in parallel, before any gate was written. Their gates restate
each issue's done-when and its evidence.

Every run so far is in the Lima VM: vz with nested virtualization on an Apple M5 Pro, 4 vCPUs, 6 GiB, Debian 13, kernel
6.12.118, with Firecracker v1.18.0 and a 6.18.62 guest kernel ([`results/README.md`](../../results/README.md)). The last
full run is #31's: `N=20 hack/e2e.sh runc crun runsc firecracker` on `b93bb1e`, on 2026-12-01 UTC
([`results/e2e.txt`](../../results/e2e.txt)). The Mac also ran other VMs. Its load average was 25-29 during the
container runs and 14 during Firecracker's, and timings move with it. Clone hygiene (#6) ran on #6's code as merged with
main, `d8b05d8` ([`results/firecracker/snapshot/hygiene/e2e.txt`](../../results/firecracker/snapshot/hygiene/e2e.txt)),
with a regression run of booted microVMs at a load of 19-26. #6 then merged as `1478839`, with the same code. Against
`b93bb1e` it changed the guest, verify, the session manager and the wire format, and no container runtime has run on it
since. CI runs `go vet`,
`go test -race` and static builds on `ubuntu-26.04` and `ubuntu-26.04-arm`, a lint job (gofmt, staticcheck,
shellcheck, govulncheck), and 4 fuzz targets for 30 s each on every pull request and weekly (`.github/workflows/`). No
CI job boots a sandbox.

**Milestones 1-5, gate item by item.**

| # | Gate item | State | Evidence | Run |
|---|---|---|---|---|
| 1 | Warm reset to first page request p50 under 100 ms on runc and crun, n=20 | done: 47.31 ms and 42.08 ms | [`results/runc/bench-pool1.json`](../../results/runc/bench-pool1.json), [`results/crun/bench-pool1.json`](../../results/crun/bench-pool1.json) | #31 |
| 1 | gVisor warm reset p95 under 1 s | done: 441.94 ms | [`results/runsc/bench-pool1.json`](../../results/runsc/bench-pool1.json) | #31 |
| 1 | Every create and reset opens its page over DevTools | done: 20 of 20 creates and 20 of 20 resets in each of the 8 bench files | `results/<runtime>/bench-pool{1,0}.json` | #31 |
| 1 | Only PID 1 and chromium's browser process hold the DevTools pipe | done on runc, crun and runsc; not checked on Firecracker | [`results/devtools-path.txt`](../../results/devtools-path.txt) | #1, on `ab28d80` |
| 1 | A pool refill boots at cpu.weight 1, and its claim raises it to 100 | done on runsc, runc and crun | [`results/pool-weights.txt`](../../results/pool-weights.txt) | #2, on `d642a42` |
| 1 | 4 fuzz targets run 30 s each on every pull request and weekly | done in CI. No `results/` file: milestone 6 adds `results/fuzz/`. | [`.github/workflows/fuzz.yml`](../../.github/workflows/fuzz.yml) | CI |
| 2 | `--runtime firecracker` passes demo, verify and the escape probes | done: 17/17, 27/27 and 23/23 | [`demo.json`](../../results/firecracker/demo/demo.json), [`verify.json`](../../results/firecracker/verify.json), [`probes.json`](../../results/firecracker/probes.json) in `results/firecracker/` | #31 |
| 2 | The VMM runs as an unprivileged host uid, and 0 cgroups are left | done: 1 VMM process, none as host root; 0 cgroups left | [`results/firecracker/host-uids.txt`](../../results/firecracker/host-uids.txt), [`results/firecracker/cgroups-left.txt`](../../results/firecracker/cgroups-left.txt) | #31 |
| 2 | The guest kernel is kernel.org 6.18.62, sha256-pinned, with Yama | done. The pin is in `image/build-kernel.sh`. | [`results/firecracker/kernel.txt`](../../results/firecracker/kernel.txt) | #4 |
| 2 | 1 s after `kill -9` of deskboxd, no VMM is left | done: 0 firecracker processes. Not re-run since #5 added template and clone VMMs with API sockets. | [`results/firecracker/vmm.txt`](../../results/firecracker/vmm.txt) | #4 |
| 2 | `--snapshot` restore to the guest's hello has a lower p50 than a boot | done on #5's code: 1951.2 ms against 2065.2 ms p50, alternated, n=20 each; the p95 is worse, 5175.7 ms against 3177.8 ms. Not re-run on main's code, where #6 added the clock set, the seed and the reseed wait: there restore to hello took 3470.9 ms p50 (n=10, load 20-23), with no boot arm. | [`results/firecracker/snapshot/hello-ab.txt`](../../results/firecracker/snapshot/hello-ab.txt); [`hygiene/hello-snapshot.txt`](../../results/firecracker/snapshot/hygiene/hello-snapshot.txt) | #5, on `76f1552` |
| 2 | Two clones of one snapshot each log one VMGenID reseed, differ in UUIDs, boot IDs and urandom bytes, and read deskboxd's clock within 5 s | done: verify 29/29, and 29/29 after a retake | [`hygiene/verify.json`](../../results/firecracker/snapshot/hygiene/verify.json), [`hygiene/retake/verify.json`](../../results/firecracker/snapshot/hygiene/retake/verify.json) in `results/firecracker/snapshot/` | #6, on `d8b05d8` |
| 3 | verify on every runtime: off-list host, CONNECT to it and a wrong port get 403; loopback only; no DNS; no direct connection to the VM; HTTPS to a credential host chains to the sandbox's CA with a live credential; no private key or credential in the sandbox; other hosts stay opaque; a reset brings a new CA and a live credential | done: 26/26 on the three container runtimes, 27/27 on firecracker. That the old credential is refused after a reset is a unit test (`TestPolicyAndCredentials` in `internal/session`), not a `results/` file. | `verify.json` for [runc](../../results/runc/verify.json), [crun](../../results/crun/verify.json), [runsc](../../results/runsc/verify.json), [firecracker](../../results/firecracker/verify.json); `demo/06-https.png` for [runc](../../results/runc/demo/06-https.png), [crun](../../results/crun/demo/06-https.png), [runsc](../../results/runsc/demo/06-https.png), [firecracker](../../results/firecracker/demo/06-https.png) | #31 |
| 3 | DNS rebinding and off-list redirects fail; every egress log line carries its generation | done in CI: unit tests in `internal/egress`, `internal/api` and `internal/client`. No `results/` file. | – | CI |
| 3 | A 4096-byte budget gives `200 200 000 403 403 403 000 000` | done | [`results/runc/egress-caps.txt`](../../results/runc/egress-caps.txt) | #8 |
| 3 | A permutation test finds no reset-time cost from the caps at p<0.05 | done: reset to page mean 599.1 ms off, 618.1 ms on, p=0.44, n=20 per arm. Not re-run on main's code. | [`results/runsc/caps-ab/ab.txt`](../../results/runsc/caps-ab/ab.txt) | #8, on `a6525bb` |
| 4 | `demo --record` keeps a GIF and an action trace with no gap over 1000 ms | done in each runtime's kept pass: 4.35, 4.21, 4.00 and 4.14 fps; longest gap 299, 259, 369 and 347 ms; 0 dropped (runc, crun, runsc, firecracker). Flaky on Firecracker: its first of 3 passes failed this check (a 1364.299 ms gap and 2.88 fps, behind a 1.5 s reset) at a load the rule counts, and #5's regression run failed it once. | `demo/demo.json` for [runc](../../results/runc/demo/demo.json), [crun](../../results/crun/demo/demo.json), [runsc](../../results/runsc/demo/demo.json), [firecracker](../../results/firecracker/demo/demo.json); [`results/e2e.txt`](../../results/e2e.txt) | #31 |
| 4 | The Unix socket serves root and a uid in `--allow-gid`'s group; a uid outside fails at connect(2); at mode 0666 it gets 403 and a log line, `OPTIONS *` included | done: curl exit 7 at connect(2), then 403 with a log line | [`results/api-socket.txt`](../../results/api-socket.txt) | #12 |
| 4 | N=20 e2e of all four runtimes on one commit, and `results/README.md` regenerated from it | done, on `b93bb1e` | [`results/e2e.txt`](../../results/e2e.txt), [`results/README.md`](../../results/README.md) | #31 |
| 5 | runc and gVisor density sweeps stop before VM memory available falls under 20% | done: 20 runc sessions, stopped at 22.6% available, 209.7 MiB each; 15 gVisor sessions, 24.2%, 272.8 MiB each | [`results/runc/density-sweep.json`](../../results/runc/density-sweep.json), [`results/runsc/density-sweep.json`](../../results/runsc/density-sweep.json); per-session memory in [`results/README.md`](../../results/README.md), Density | #31, at a load of 11-18 |
| 5 | `--cpus 1.5` gives every sandbox `cpu.max` `150000 100000` | done: from the host, 21 runc, 21 crun and 16 runsc sandboxes read it; inside, a runc sandbox reads the same | [runc](../../results/runc/density-sweep-cpus1.5.json), [crun](../../results/crun/density-sweep-cpus1.5.json) and [runsc](../../results/runsc/density-sweep-cpus1.5.json) `density-sweep-cpus1.5.json`; [`results/cpu-cap-nproc.txt`](../../results/cpu-cap-nproc.txt) | #13 |
| 5 | Every traced create and reset has all 11 spans, and the API's timings match them | done: "all checks passed" over the 8 trace files | [`results/trace-check.txt`](../../results/trace-check.txt) | #31 |
| 5 | A permutation test finds no tracing cost at p<0.05 | done: p=0.72 (reset) and p=0.87 (create), n=20 per arm, comparing `1460e23` with `52ffb91`, before #1 added the `devtools_attach` span. Not re-run on main's code. | [`results/runsc/trace-ab/ab.txt`](../../results/runsc/trace-ab/ab.txt) | #14 |
| 5 | All 23 escape probes get their expected refusal on all four runtimes; at Yama scope 0 the ptrace probe escapes and verify fails on runc and crun | done: 23/23 on each (#31); at scope 0, runc and crun escaped and verify exited 1, and runsc got EPERM (#15) | `probes.json` for [runc](../../results/runc/probes.json), [crun](../../results/crun/probes.json), [runsc](../../results/runsc/probes.json), [firecracker](../../results/firecracker/probes.json); [`results/ptrace-scope.txt`](../../results/ptrace-scope.txt) | #31, #15 |

**Measured, not in a gate:**

- With no warm pool, reset to first page request takes 375.48 ms p50 on runc, 347.57 on crun, 1797.48 on runsc and
  2680.09 on firecracker (`bench-pool0.json` for [runc](../../results/runc/bench-pool0.json),
  [crun](../../results/crun/bench-pool0.json), [runsc](../../results/runsc/bench-pool0.json),
  [firecracker](../../results/firecracker/bench-pool0.json)).
- Booted microVMs in #6's regression run on `d8b05d8`, N=10 at a load of 19-26: warm reset to first page request
  436.68 ms p50 and 1779.53 ms p95, cold create 3810.65 ms p50
  ([pool 1](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool1.json),
  [pool 0](../../results/firecracker/snapshot/hygiene/regression/firecracker/bench-pool0.json)). They fail the
  default-runtime rule's targets, which #31's run passed, so the Mac's verdict is open (ARCHITECTURE.md §3.4).
- `--snapshot` clones are slow in the Lima VM, on #5's code (`76f1552`), before #6. A clone's cold create to first page
  request is 6.60 s p50, against 2.22 s for a booted microVM on the same code, n=10 each
  ([`results/firecracker/snapshot/bench-pool0.json`](../../results/firecracker/snapshot/bench-pool0.json),
  [`results/firecracker/snapshot/regression/firecracker/bench-pool0.json`](../../results/firecracker/snapshot/regression/firecracker/bench-pool0.json)).
  No clone page bench has run on main's code: #6's demo stops at a clone's first page, as #5's did, and `--snapshot`
  stays off by default.
- Clones still share the chromium state made before the snapshot (#34). A fresh chromium took 169.7-230.6 s to start
  in a clone, against 1.9-2.6 s in a booted microVM, 3 runs each
  ([`results/firecracker/snapshot/hygiene/fresh-chromium.txt`](../../results/firecracker/snapshot/hygiene/fresh-chromium.txt)).
  The arms were not alternated: the booted one ran at a load of 26, the clones while it rose from 27 to 59. The file
  calls each figure a lower bound on a restart.

**Open, with the reason:**

- No attack suite and no CI that boots a sandbox: no `results/<runtime>/attacks.json` exists (milestone 6).
- No threat model page. Some numbers in `DECISIONS.md` and `STATUS.md`, and the docs' quotes of other products, have no
  file under `results/`. Three results files hold the owner's checkout path (milestone 6); `vm/deskbox.yaml` holds it
  until milestone 8.
- No bare-metal run: `results/x86/` does not exist (#16). No real model has driven deskbox: `results/agent/` does not
  exist (#10). Both need the owner (Needs you, items 1 and 2).
- Nothing installs on anyone else's machine. There is no installer, systemd unit, prebuilt image, tag or release, and
  the quickstart has never been timed (milestones 8 and 10).
- The API has no spec and no error codes, the Go module can't be fetched with `go install`, and credentials are minted
  test tokens only (milestone 9).

## Milestones

- From milestone 6 on, each gate must pass before the next milestone starts.
- Milestones 1-5 were built in parallel, before any gate was written. Their gates restate their issues' done-when and
  evidence, and every item passed; Where we are names each item's run.
- A milestone closes when its gate passes and its issues are closed, or moved with a reason.
- Inside a milestone, issues run in parallel where the order allows.
- Each issue's done-when is the Expected checklist in the repo's task template.
- "First page request" in every gate is `deskbox bench`'s measure: from the call until the caller sees the stand-in's
  record of the browser's request, polled every 50 ms (ARCHITECTURE.md §9.1).
- A failed check is reported, not hidden: a pass that is run again keeps the failed one beside it in its log.
- How the evidence on the owner's Mac was taken: a wrapper outside the repo started each e2e pass once the Mac's load
  average was under 30 (1 minute) and 35 (5 minutes), and redid it if it failed or ended at 35 or more
  ([`results/e2e.txt`](../../results/e2e.txt)). `hack/e2e.sh` checks no load, and other machines need no such wait.
- Effort is focused engineer time. The owner's time is listed apart.

| # | Milestone | Status | Engineer-days | Owner's time | What sets the calendar |
|---|---|---|---|---|---|
| 1-5 | Faster, steadier reset; Firecracker backend; Egress and credentials; Recording, socket API and evidence; Density, tracing, hardening | done | done | – | – |
| 6 | Isolation under attack | in progress: only the design (#35) | 16-21 | about 35 minutes: the stand-in task with a real key, a required check | – |
| 7 | Bare metal and a real model | planned | 9-12, plus 2 for the VMM jail and 1-3 for #34 if the verdict needs them | about 4 hours: the PC, 2 hours plus a Debian install; the fixture tasks, 1 hour; the baselines, 1 hour | the owner's PC |
| 8 | Install and first success | planned | 16-21.5 | about 2 hours: a clean Mac account, a required check, the artifact and GPL source choices, the early testers | the quickstart's floor |
| 9 | API v1, clients and credentials | planned | 11.5-16.5 | – | – |
| 10 | Signed releases and updates | planned | 9-13.5, plus 0.5-1 of optional work | about 1 hour: the key, the update promise; book the reviewer | – |
| 11 | Benchmark and first release | planned | 10.5-16, of which 2-5 days of review fixes (a guess) | about 4-5 hours, plus finding a reviewer and 3 more testers | the reviewer's slot, the testers, the nights of fuzzing |
| | **Total, 6-11** | | **about 72-100** (14-20 weeks for one engineer) | **about 12-13 hours** | |

### 1. Faster, steadier reset

> Gate: warm reset to first page request p50 under 100 ms on runc (47.31 ms) and crun (42.08 ms), n=20; gVisor warm
> reset p95 under 1 s (441.94 ms); every create and reset opens its page over DevTools (20 of 20 per bench), and only
> PID 1 and chromium's browser process hold the pipe; a pool refill boots at cpu.weight 1 and its claim raises it to
> 100; 4 fuzz targets run 30 s each on every pull request and weekly. Evidence:
> results/{runc,crun,runsc}/bench-pool1.json, results/devtools-path.txt, results/pool-weights.txt;
> .github/workflows/fuzz.yml.

**Status: done.** Every item passed (Where we are).

Issues, all closed:

- #1 Navigate the browser without the keyboard
- #2 Pace warm-pool refills behind active sessions
- #3 Fuzz the host-guest framing, proxy parsing and allow rules

### 2. Firecracker backend

> Gate: --runtime firecracker passes demo 17/17, verify 27/27 and 23/23 escape probes, its VMM runs as an unprivileged
> host uid, and 0 cgroups are left; the guest kernel is kernel.org 6.18.62, sha256-pinned, with Yama; 1 s after kill -9
> of deskboxd no VMM is left; --snapshot restore to the guest's hello has a lower p50 than a boot (1951 against 2065 ms,
> alternated, n=20 each); two clones of one snapshot each log one VMGenID reseed, differ in UUIDs, boot IDs and urandom
> bytes, and read deskboxd's clock within 5 s: verify 29/29, and 29/29 after a retake. Evidence: results/firecracker/,
> results/firecracker/snapshot/hello-ab.txt, results/firecracker/snapshot/hygiene/verify.json,
> results/firecracker/snapshot/hygiene/retake/verify.json.

**Status: done.** Every item passed (Where we are); the restore item on #5's code. This plan moves #34 to milestone 7,
where the bare-metal run decides it.

Issues, all closed:

- #4 Firecracker backend: boot a microVM session
- #5 Firecracker snapshot and restore per session
- #6 Clone hygiene after snapshot restore

### 3. Egress and credentials

> Gate: verify on every runtime: an off-list host, CONNECT to it and an allowed host on another port get 403, the
> sandbox has loopback only and no DNS, and a direct connection to the VM fails; tests show DNS rebinding and off-list
> redirects fail; a 4096-byte budget gives 200 200 000 403 403 403 000 000; a permutation test finds no reset-time cost
> from the caps at p<0.05 (p=0.44, n=20 per arm); HTTPS to a credential host chains to the sandbox's own CA with a live
> minted credential, no private key or credential is in the sandbox, other hosts stay opaque tunnels, and a reset brings
> a new CA and a live credential, with the old one refused (a unit test); every egress log line carries its generation.
> Evidence: results/<runtime>/verify.json, results/<runtime>/demo/06-https.png, results/runc/egress-caps.txt,
> results/runsc/caps-ab/ab.txt; egress and session tests in CI.

**Status: done.** Every item passed (Where we are).

Issues, all closed:

- #7 HTTPS credential injection with a per-session CA
- #8 Egress abuse tests: rebinding, redirects, rate caps
- #9 Export the egress log as JSON Lines

### 4. Recording, socket API and evidence

This plan renames this milestone from "4. Agents and evidence", and moves #10 to milestone 7, where its fixture tasks
need a real key.

> Gate: demo --record keeps a GIF and an action trace with no gap over 1000 ms on all four runtimes (4.00-4.35 fps,
> longest gap 369 ms, 0 dropped); the API on a Unix socket serves root and a uid in --allow-gid's group, a uid outside
> it fails at connect(2), and with the socket chmod 0666 by hand it gets 403 and a log line per request, OPTIONS *
> included; N=20 e2e of runc, crun, runsc and firecracker ran on one commit, and results/README.md was regenerated from
> it. Evidence: results/<runtime>/demo/demo.json, results/api-socket.txt, results/e2e.txt, results/README.md.

**Status: done.** Every item passed (Where we are). The recording check is flaky on Firecracker.

Issues, all closed:

- #11 Session recording: video and action trace
- #12 API authentication for non-loopback use
- #31 Refresh results after the roadmap work

### 5. Density, tracing, hardening

> Gate: runc and gVisor density sweeps stop before VM memory available falls under 20% (20 runc sessions at 209.7 MiB
> each, 15 gVisor at 272.8 MiB), counting Pss once per address space; --cpus 1.5 gives every sandbox cpu.max 150000
> 100000; every traced create and reset has all 11 spans, and the API's timings match them; a permutation test finds no
> tracing cost at p<0.05 (p=0.72 and 0.87, n=20 per arm); all 23 escape probes get their expected refusal on all four
> runtimes, and at Yama scope 0 the ptrace probe escapes and verify fails on runc and crun. Evidence:
> results/{runc,runsc}/density-sweep.json, results/{runc,crun,runsc}/density-sweep-cpus1.5.json,
> results/cpu-cap-nproc.txt, results/trace-check.txt, results/runsc/trace-ab/ab.txt, results/<runtime>/probes.json,
> results/ptrace-scope.txt.

**Status: done.** Every item passed (Where we are). This plan moves #16 to milestone 7.

Issues, all closed:

- #13 Density sweep and CPU caps
- #14 Per-session tracing
- #15 Escape probe suite per runtime

### 6. Isolation under attack

> Gate: on all four runtimes every attack gets its listed refusal: UDP and QUIC; raw IPv4 and IPv6; DNS to any resolver;
> a host abstract socket; IP literals in CONNECT or absolute form; request smuggling; a page's WebRTC, DNS-over-HTTPS,
> fetch, XHR, WebSocket and iframes to off-list names; a forged control connection; another sandbox's sockets; storage
> or service workers kept across a reset; 32 MiB of guest error text returns at most 4 KiB; over 64 KiB of request
> headers gets 431; 10 resets with a failed navigate leak no sandbox, cgroup or slot; beside a fork bomb, memory hog and
> CPU spin, a neighbor's warm reset p50 is under 2x its p50 alone; a foreign Host, any Origin or a text/plain body gets
> 403; runc and crun refuse Yama scope 0; an unpinned or flipped-byte download fails; containers pass it in CI on both
> arches; docs lint passes; results/fuzz/ has a nightly run per target; each threat-model claim has a test. Evidence:
> results/<runtime>/attacks.json, results/{security,ci,fuzz}/.

**Status: in progress.** Only the design (#35) has started. The gate does not pass:

- The 23 escape probes pass on all four runtimes (`results/<runtime>/probes.json`), but no attack suite exists: there
  is no `results/<runtime>/attacks.json`.
- No CI job boots a sandbox. `.github/workflows/ci.yml` runs unit tests, lint and builds only.
- gVisor is downloaded as `latest` (`vm/provision.sh`), and checked against a hash from the same server.
- There is no threat model page, no docs lint, and no `results/fuzz/`.
- Three results files hold the owner's checkout path. Some numbers in `DECISIONS.md` and `STATUS.md`, and the docs'
  quotes of other products, have no file under `results/`.

**Effort:** 16-21 engineer-days. **Owner:** about 35 minutes (Needs you, items 2 and 3).

**Order:** pin the downloads first. Then containers on amd64 and the e2e suite on any Linux host, then CI on both
arches. The attack, docs, CI and fuzz issues run beside them. The final check run is last.

Issues:

- #35 Design docs and milestones for v1 (ARCHITECTURE.md, PLAN.md, README) (1-2 days; in progress)
- [#36] Threat model with a test for each claim (1-1.5 days)
- [#37] Back or remove the numbers that have no file under results/ (2-4 hours)
- [#38] Docs lint: results paths, links, numbers and author paths (1 day)
- [#39] Pin every upstream download in one manifest (4 hours)
- [#40] Containers on amd64 hosts (1.5 days)
- [#41] Run the e2e suite on any Linux host, without Lima (1 day)
- [#42] Container e2e and the attacks in CI on amd64 and arm64 (2-3 days)
- [#43] No silent skips in CI (2-4 hours)
- [#44] Keep the fuzz corpus and fuzz nightly; add the cdp targets (4 hours)
- [#45] Network escape attacks (1 day)
- [#46] Proxy attacks (0.5-1 day)
- [#47] Attacks from a page (1-1.5 days)
- [#48] Attacks on other sandboxes and the control channel (1 day)
- [#49] Bound what a hostile guest can make deskboxd hold (1-1.5 days)
- [#50] Fix the reset leak when navigate fails after the swap (2-4 hours)
- [#51] Noisy-neighbor test (1 day)
- [#52] Refuse browser requests on the TCP API (4 hours)
- [#53] Refuse container runtimes at Yama ptrace scope 0 (2-4 hours)
- [#54] Run `deskbox agent` with a real key on the stand-in task (needs the owner: about 30 minutes; split from #10)
- [#55] The milestone 6 final check run (0.5 day)

### 7. Bare metal and a real model

> Gate: on an x86 PC with KVM, demo, verify, the probes and the attacks pass for runc, crun, runsc (systrap and kvm),
> firecracker and firecracker --snapshot, with N=20 benches, density sweeps, and 4 and 8 parallel creates and resets
> with 0 failures; firecracker passes the same in CI on amd64, or results/ci/kvm-probe.txt shows no /dev/kvm there; the
> snapshot and default-runtime rules were in DECISIONS.md before that run, and results/x86/verdict.txt applies them; if
> firecracker is a default anywhere, each VMM is chrooted to its kernel, initrd, drive and sockets; a real model runs
> the 10 fixture tasks on the PC's default runtime, graded from the stand-in record, with no API 5xx or 409, dead
> sandbox or refused allowlisted host, and the key in no file; on the PC, E2B Embed's install to first screenshot, new
> desktop to first page request, credential path and deskbox's network attacks in it are recorded, and Anthropic's demo
> is timed the same way. Evidence: results/{x86,ci,agent,baselines}/.

**Status: planned.** The gate does not pass: `results/x86/`, `results/agent/` and `results/baselines/` do not exist.
Every number so far is nested: vz on an Apple M5 Pro, 4 vCPUs, 6 GiB ([`results/README.md`](../../results/README.md)).

**The two rules this gate applies** are the default-runtime rule
([ARCHITECTURE.md §3.4](ARCHITECTURE.md#34-default-runtime-per-platform-designed-rule-milestone-7)) and the snapshot
rule ([§7.5](ARCHITECTURE.md#75-snapshot-rule-designed-milestone-7)). One issue ([#63] Write the snapshot and
default-runtime rules down before the run) merges them into `DECISIONS.md` before #16's run. The owner may change a
rule before the run starts, not after. The verdict is `results/x86/verdict.txt`, which applies both rules line by line,
with the file behind each number.

**Effort:** 9-12 engineer-days, plus 2 for the VMM jail and 1-3 for #34 if the verdict needs them. **Owner:** about 4
hours (Needs you, items 1, 2, 4 and 5).

**Order:** first Firecracker on amd64, the one-command bare-metal run and the two rules. Then the KVM probe and gVisor's
KVM platform. Then #16, on the owner's PC. Then #34 and the verdict, and the VMM jail if the verdict needs it. The
parallel bench, the fixture pages and the fonts run beside them. #10's 10 fixture tasks follow the fixture pages and
the verdict, on the default runtime it picks. The market check follows the owner's yes.

Issues:

- #16 Bare-metal runs on x86 with KVM (moved from milestone 5; about 2 hours of the owner's time plus a Debian 13
  install, then about 1 day of unattended runs)
- #34 Clone hygiene in userspace: chromium's random state, layouts and profile identifiers (moved from milestone 2;
  0.5 day to measure, 1-3 days if built)
- #10 Claude computer-use loop against a session: the 10 fixture tasks with a real key (moved from milestone 4; about
  1 hour of the owner's time; 1 hour of agent work)
- [#56] Firecracker on amd64 (1.5 days)
- [#57] KVM probe, and Firecracker e2e in CI on amd64 (1 day)
- [#58] gVisor's KVM platform as an option (2-4 hours)
- [#59] One command for the bare-metal run (0.5-1 day)
- [#60] Parallel bench (1 day)
- [#61] Fixture pages and a 10-task agent suite (2-3 days)
- [#62] Fonts for CJK and emoji text (2-4 hours, plus a run)
- [#63] Write the snapshot and default-runtime rules down before the run (2 hours)
- [#64] Apply the verdict (2-4 hours)
- [#65] Jail the Firecracker VMM (2 days; required if the verdict makes firecracker a default anywhere)
- [#66] The market check: the closest alternatives on the same PC (1-2 days to script; about 1 hour of the owner's time)

### 8. Install and first success

> Gate: the quickstart's floor is measured first and fits 5 minutes at 100 Mbit/s; on fresh ubuntu-26.04 runners (amd64
> and arm64) and a Mac account that never ran deskbox, the quickstart installs a CI-built candidate and deskbox demo
> saves its first screenshot within 5 minutes, with the download speed recorded; deskboxd runs under systemd with its
> sandbox cgroups under the unit; a default install has no TCP listener, and a uid outside the deskbox group gets EACCES
> at connect(2); the installed Mac VM's Lima config has no mounts; the installer refuses a flipped byte or another key's
> signature before it writes anything; a second install changes nothing; uninstall leaves no unit, group,
> /var/lib/deskbox or cgroup; deskboxd check names each missing requirement and exits non-zero, and /healthz says not
> ready, with the error, while the image is missing. Evidence: results/install/, results/quickstart/.

**Status: planned.** The gate does not pass:

- There is no installer, systemd unit, prebuilt image or candidate build.
- The default API is unauthenticated TCP on 127.0.0.1:18170 (`cmd/deskboxd/main.go`). The stand-in always listens on
  TCP 18171 and 18172.
- The Lima VM mounts the checkout writable (`vm/deskbox.yaml`).
- The quickstart has never been timed. Two older figures: a provision that built the kernel took 462 s
  ([`results/firecracker/kernel.txt`](../../results/firecracker/kernel.txt)), and the ext4 image is 1125122048 bytes
  before compression ([`results/firecracker/vm.txt`](../../results/firecracker/vm.txt)).

**The quickstart's floor** is the time and bytes of each install step on a clean cache, summed at 50, 100 and 500
Mbit/s (ARCHITECTURE.md §10.3). It is measured before the installers are written.

**Effort:** 16-21.5 engineer-days. **Owner:** about 2 hours (Needs you, items 3, 5, 6, 7, 8 and 9).

**Order:** measure the quickstart's floor first. Then versions and the CI-built images, then the signed candidates. The
systemd unit, the socket default, the test listener and the host checks run beside them. Then the Linux installer, then
the macOS install and the install tests. The timed quickstart and the early testers are last.

Issues:

- [#67] Measure the quickstart's floor (0.5 day)
- [#68] Versions and build stamps (1 day)
- [#69] Images and guest kernels built in CI per arch (2-4 days)
- [#70] Candidate builds in CI, signed with a throwaway key (1 day)
- [#71] deskboxd under systemd, with cgroup delegation and a config file (1.5-2 days)
- [#72] The socket API by default, and clients over the socket (1.5 days)
- [#73] No test listener on a default install (0.5-1 day)
- [#74] Host checks: `deskboxd check`, `deskbox doctor` and readiness in /healthz (1.5 days)
- [#75] Linux installer and uninstaller (2.5-3 days)
- [#76] macOS install through Lima, with no host mounts (2-3 days)
- [#77] Install tests on fresh hosts in CI (1-1.5 days)
- [#78] Quickstart, timed on clean machines (1-1.5 days, plus about 30 minutes of the owner's time)
- [#79] Outside testers install the CI candidate: the early adoption check (about 1 hour of the owner's time; the
  testers' time)

### 9. API v1, clients and credentials

> Gate: api/openapi.yaml matches every /v1 route both ways, and each example gets its documented status from the real
> handler; every error answer carries a code from an append-only list; CI fails on a removed path, field, enum value or
> code; go install of the CLI and an import of the Go client work from outside the module; the Python client and its
> computer-use toolset driver pass in CI and drive a scripted fixture task over the socket against a fake Messages API;
> a caller's secret reaches a local HTTPS upstream checked against the system roots and appears in no log, egress log,
> trace, API answer, sandbox file or results/ file; a missing secret refuses the request; plain-HTTP injection is off
> unless asked; an idle session is gone, cgroup included, within 10 s of its limit. Evidence: results/clients/,
> results/credentials/, results/ops/ttl.txt.

**Status: planned.** The gate does not pass:

- There is no API spec: the routes are listed by hand in the README and ARCHITECTURE.md §2.3, with no check against
  the handler.
- Errors carry no code, and Go's router answers an unknown path or method in plain text.
- The module path is `deskbox`, so `go install` fails from outside the module.
- Credentials are minted fake tokens only, and a session lives until DELETE.

**Effort:** 11.5-16.5 engineer-days. **Owner:** none.

**Order:** error codes, then the spec, then the compatibility check. The public Go module. The Python client, then the
toolset driver. The CLI commands, caller secrets (then the leak proof) and the idle limits run beside them.

Issues:

- [#80] Stable error codes (0.5-1 day)
- [#81] OpenAPI spec, checked against the handler (1.5-2 days)
- [#82] Compatibility promise and a spec diff in CI (0.5-1 day)
- [#83] Public Go module and client (4 hours)
- [#84] Python client, standard library only (2-3 days)
- [#85] Driver for the computer-use toolset in Anthropic's Python SDK (1-2 days)
- [#86] CLI session commands (1 day)
- [#87] Secrets from the caller, on HTTPS only, failing closed (2.5-3.5 days)
- [#88] Prove the caller's secret leaks nowhere (1-1.5 days)
- [#89] Session idle and lifetime limits (1 day)

### 10. Signed releases and updates

> Gate: two builds of one commit, in CI and on the owner's Mac, give byte-identical tarballs per arch; every binary and
> image has an SBOM whose chromium version matches the image's, and a notices file gives every package a license and a
> source link; a dry-run release signed with a throwaway key passes minisign -V, with nothing tagged, attested or
> published; install N-1, start a session, install N: it drains, /healthz shows N, --rollback returns to N-1, and demo
> passes after each step; a watch job names a newer chromium than the manifest's, and an image update moves new sessions
> while a live one keeps working; SIGKILL of deskboxd during a create, a reset and a snapshot retake leaves no sandbox,
> VMM, cgroup or snapshot file 30 s after a restart on the same runtime, on another one, or without --snapshot; every
> log line of a create, reset and delete names its session. Evidence: results/release/dry-run/, results/ops/.

**Status: planned.** The gate does not pass:

- There are no tags, releases, SBOM or notices.
- chromium never updates after the first image build: `vm/provision.sh` rebuilds the rootfs only when chromium or
  certutil is missing.
- The chromium version is known only from a manual `dpkg-query`: 156.0.8078.79-1~deb13u1
  ([`results/rootfs.txt`](../../results/rootfs.txt)).
- After a crash, deskboxd's next start kills only its own runtime's leftovers, and clears snapshot files only with
  `--snapshot` (ARCHITECTURE.md §2.7).

**Effort:** 9-13.5 engineer-days, plus 0.5-1 day of optional work. **Owner:** about 1 hour (Needs you, items 10 and
11), and booking the reviewer (item 12).

**Order:** reproducible builds, then the signing pipeline. The SBOM and notices. Upgrade and drain, then security
updates. The crash gate, session logs, the security policy and the image scan run beside them. Book the outside
reviewer at the start of this milestone.

Issues:

- [#90] Reproducible binaries and tarball (1-1.5 days)
- [#91] SBOM and license notices (1-2 days)
- [#92] Signed release pipeline: CI drafts and attests, the owner signs (1-2 days, plus about 30 minutes of the owner's
  time)
- [#93] Upgrade, rollback and drain (2-2.5 days)
- [#94] Security updates for chromium, the image, the kernel, Firecracker and gVisor (2-3 days)
- [#95] Crash recovery gate, with a start that cleans up whatever the runtime and flags (1-1.5 days)
- [#96] Logs that name the session (1 day)
- [#97] Security policy for releases (2 hours)
- [#98] Image vulnerability scan (optional; not a gate item) (0.5-1 day)

### 11. Benchmark and first release

> Gate: from the signed v1.0.0 artifacts, or an rc whose commit and SHA256SUMS equal v1.0.0's, the quickstart saves a
> first screenshot within 5 minutes on a Mac account that never ran deskbox, a fresh ubuntu-26.04-arm runner, and fresh
> Ubuntu 26.04 and Debian 13 amd64 hosts, recording the download speed; on the release commit, N=20 benches, density
> sweeps and the parallel bench are measured in the Lima VM and on the x86 PC, each with its load; each fuzz target has
> 24 h on the release code with 0 crashes; docs lint finds a results/ file for every speed, density, safety or ease
> number; an outside review is in results/security/, every finding has an issue, and none rated high or critical is
> open; of 3 outside testers on rc.1, 2 reached a first screenshot within 10 minutes and 1 drove sessions from their own
> code; v1.0.0 is signed with the owner's key, and every artifact passes minisign -V and gh attestation verify.
> Evidence: results/{quickstart,x86,fuzz,security}/, results/release/1.0.0/.

**Status: planned.** This is the first public release. Its gate holds the four release conditions: the quickstart
works on a clean machine, the benchmarks are measured, an outside review is done, and the release is signed. It also
holds the kill test's last adoption check.

**Effort:** 10.5-16 engineer-days, of which 2-5 days of review fixes is a guess. **Owner:** about 4-5 hours, plus
finding a reviewer and 3 more testers (Needs you, items 1, 5, 6, 12, 13, 14 and 16).

**Order:**

1. The guides, the README, CONTRIBUTING and rc.1.
2. The review and the testers at once, on rc.1; the 24 hours of fuzzing run on their own nights.
3. The fixes. If they change the code, cut an rc from the release commit.
4. On that last rc: the timed quickstart, the release benchmark, and the fuzzing again if the fixes touched fuzzed
   code.
5. v1.0.0, from that rc's commit, with the same SHA256SUMS.

Issues:

- [#99] Guides (3-4 days)
- [#100] README, STATUS and the roadmap match the release (1 day)
- [#101] CONTRIBUTING.md, code of conduct, triage page and install-problem template (1-1.5 days)
- [#102] 24 hours of fuzzing per target on the release code (1 hour, plus about 1-4 days of runner time)
- [#103] Publish v1.0.0-rc.1, any later rc, then v1.0.0 (2-4 hours for the release notes; about 1 hour of the owner's
  time per release)
- [#104] Outside security review of the release candidate (1 day to prepare, the reviewer's time, then fixes)
- [#105] Outside testers run the quickstart (about 1 hour of the owner's time; the testers' time)
- [#106] Release benchmark on the release commit (1-2 days, plus the runs on the owner's PC)
- [#107] Quickstart from the last rc, timed on clean machines (1 day, plus about 30 minutes of the owner's time)

Where each milestone's evidence goes: [ARCHITECTURE.md](ARCHITECTURE.md), §13, "Where the evidence goes".

## Needs you

These steps are the owner's alone. Each spends money, publishes, touches an account or a repo setting, or needs the
owner's hardware or key. They are in the order they are needed.

1. **The x86 PC** (owner preparation during milestone 6; it runs milestone 7's gate and milestone 11's benchmark, and
   hosts milestone 11's fresh Debian 13 machine).
   - Issues: #16 Bare-metal runs on x86 with KVM; [#107] Quickstart from the last rc, timed on clean machines
   - Why only you: it is your hardware. A rented server would cost money.
   - Time: about 2 hours, plus a Debian 13 install, then about 1 day of unattended runs. For milestone 11, about 30
     minutes to make a fresh Debian 13 VM under KVM on it.
   - **Recommendation:** Debian 13 amd64, KVM on, a wired network, used only for deskbox. Have it ready when milestone
     6's gate passes, or milestone 7 waits. Don't register it as a self-hosted runner for this public repo: a fork's
     pull request could run code on it. Rent a bare-metal server for a day only if the PC fails. Read the two rules
     (ARCHITECTURE.md §3.4 and §7.5) before the run: you may change them until it starts, not after. For milestone
     11's fresh Debian 13 host, use a VM under KVM on the PC, not a reinstall, so the PC keeps its benchmark setup.
2. **Run `deskbox agent` with a real key** (milestone 6: the stand-in task; milestone 7: the 10 fixture tasks).
   - Issues: [#54] Run `deskbox agent` with a real key on the stand-in task (milestone 6); #10 Claude computer-use loop
     against a session (milestone 7)
   - Why only you: it spends money on your Anthropic account, and `AGENTS.md` bars real credentials for agents.
   - Time: about 30 minutes in milestone 6, then about 1 hour for the 10 fixture tasks. The cost is not measured;
     `--max-steps` stops each task after 30 model calls.
   - Steps, on the Mac at the repo root:
     1. If the Lima VM is not up, run `vm/up.sh`. Then build deskboxd and the guest for it:
        ```sh
        for c in deskboxd deskbox-guest; do
          GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/linux/$c ./cmd/$c
        done
        ```
     2. `limactl shell deskbox -- sudo /deskbox/vm/deskboxd.sh start --runtime runc --pool 1`
     3. `read -rs ANTHROPIC_API_KEY && export ANTHROPIC_API_KEY` (paste the key; it stays out of the shell history)
     4. `go run ./cmd/deskbox agent --task "Type hello into the text box" --out results/agent`
     5. Expect `results/agent/agent.json` and its screenshots, and the key in no file under `results/`.
   - **Recommendation:** run the stand-in task early in milestone 6, with a key that has a low spend limit. It needs no
     new code, and it is the first proof that a real model can drive deskbox. Run the 10 fixture tasks once the
     fixture pages land and the verdict has picked the default runtime.
3. **Required checks in main's ruleset** (the ends of milestones 6 and 8).
   - Issues: [#42] Container e2e and the attacks in CI on amd64 and arm64 (milestone 6); [#77] Install tests on fresh
     hosts in CI (milestone 8)
   - Why only you: it changes the repo's settings. Today the ruleset requires `test` and `lint`.
   - Time: about 5 minutes each.
   - **Recommendation:** yes, both. Require each issue's new CI jobs once its milestone's gate passes.
4. **Other vendors' software on the PC, and publishing their numbers** (milestone 7).
   - Issue: [#66] The market check: the closest alternatives on the same PC
   - Why only you: it installs third-party software on your hardware, and it publishes timed numbers about other
     companies' products in `results/baselines/`. E2B Embed's README recommends 12 GiB of RAM and 20 GiB of free disk
     ([embed/README.md](https://github.com/e2b-dev/runtime/blob/main/embed/README.md), the vendor's own figures), more
     than the Lima VM's 6 GiB.
   - Time: about 1 hour.
   - **Recommendation:** yes, on the PC only, with no accounts and every port on 127.0.0.1. Time E2B Embed and
     Anthropic's demo container, and publish the runs with their commands. Skip OSWorld: its blog puts its image at
     25 GB ([OSWorld-Verified](https://xlang.ai/blog/osworld-verified), the vendor's own figure), and it is not a
     kill-test input. If you decline, milestone 7's gate drops its E2B and demo item, kill test 1 is not run, and
     `DECISIONS.md` records why.
5. **The kill-test calls** (the end of milestone 7, the end of milestone 8, and before v1.0.0).
   - Why only you: each one can stop or redirect the project.
   - Time: about 15 minutes each.
   - **Recommendation:** decide by the rules in Kill test, below, and record each result in `DECISIONS.md`.
6. **A clean Mac account for the timed quickstart** (milestones 8 and 11).
   - Issues: [#78] Quickstart, timed on clean machines (milestone 8); [#107] Quickstart from the last rc, timed on clean
     machines (milestone 11)
   - Why only you: it adds a user account to your Mac.
   - Time: about 30 minutes each time.
   - **Recommendation:** a standard local account, made for this and kept for milestone 11's run. Stop the dev VM
     first, so its load doesn't skew the timing. In milestone 8, sign the account in with `gh auth login` before the
     timed run, to fetch the CI candidate. Delete its `~/.lima` after each run.
7. **Public CI candidates** (milestone 8, before the first candidate build).
   - Issue: [#70] Candidate builds in CI, signed with a throwaway key
   - Why only you: on a public repo, any signed-in GitHub user can download workflow artifacts until they expire.
     The candidates include a Linux kernel and a Debian image with chromium, so this is distribution.
   - Time: about 5 minutes.
   - **Recommendation:** yes, with a short retention set in the workflow (7 days), once item 8 is decided.
8. **The GPL source offer for the shipped image** (milestone 8, before the first candidate build).
   - Issue: [#91] SBOM and license notices
   - Why only you: it is a legal choice about what you distribute.
   - Time: about 15 minutes.
   - **Recommendation:** attach the kernel source tarball and config to each candidate and release. In the notices,
     list each package's snapshot.debian.org source link, with a written offer. Ask a lawyer if unsure; this is not
     legal advice.
9. **Three early testers** (ask during milestone 8; they install a CI candidate at its end).
   - Issue: [#79] Outside testers install the CI candidate: the early adoption check
   - Why only you: they are your contacts.
   - Time: about 1 hour.
   - **Recommendation:** people who build computer-use agents and use Anthropic's demo container or E2B today.
10. **The release signing key** (milestone 10).
    - Issue: [#92] Signed release pipeline: CI drafts and attests, the owner signs
    - Why only you: only you may hold the secret key.
    - Time: about 15-30 minutes, once.
    - **Recommendation:** make a minisign key pair on your machine and commit only `keys/release-minisign.pub`. CI
      builds and drafts; your machine rebuilds, compares the bytes and signs, as agentbox's release tool does.
11. **The security-update promise** (milestone 10).
    - Issues: [#94] Security updates for chromium, the image, the kernel, Firecracker and gVisor; [#97] Security policy
      for releases
    - Why only you: each patch release needs your signature and your time.
    - Time: about 10 minutes to decide.
    - **Recommendation:** a patch release within 7 days of a trixie-security chromium update, stated in `SECURITY.md`.
12. **The outside security review** (book it at the start of milestone 10; it runs on rc.1 in milestone 11).
    - Issue: [#104] Outside security review of the release candidate
    - Why only you: you choose who does it, and whether to pay.
    - Time: about 15 minutes to book. Its cost is not known yet.
    - **Recommendation:** one scoped review of rc.1: the container spec and seccomp, the proxy and credentials, the
      guest protocol, the Firecracker setup and the API. Ask for a report we may publish in `results/security/`. If you
      can afford it, add a half-day look at the threat model and the attack list after milestone 6.
13. **Three more outside testers** (ask during milestone 10; they run rc.1 in milestone 11).
    - Issue: [#105] Outside testers run the quickstart
    - Why only you: they are your contacts.
    - Time: about 1 hour.
    - **Recommendation:** people like item 9's, but not the same ones: the check needs readers new to deskbox.
14. **Publishing** (milestone 11).
    - Issue: [#103] Publish v1.0.0-rc.1, any later rc, then v1.0.0
    - Why only you: each tag, release and asset is public, and each tag's build attestation goes to a public log.
    - Time: about 1 hour per release.
    - Size: the arm64 ext4 image is 1125122048 bytes before compression
      ([`results/firecracker/vm.txt`](../../results/firecracker/vm.txt)). Its compressed size is not measured, and no
      amd64 image is built yet.
    - **Recommendation:** GitHub Releases only. Publish v1.0.0-rc.1 as a signed pre-release; an rc from the release
      commit if the review's fixes change the code; then v1.0.0 from the last rc's commit. Push no tag before milestone
      11.
15. **Channels that need accounts** (any time): PyPI, a Homebrew tap, an apt repository, and Apple notarization, which
    needs a paid developer account. v1 uses none of them (Defaults).
    - Why only you: each needs an account in your name.
    - Time: none, if you keep the default.
    - **Recommendation:** none for v1. Use GitHub Releases, `go install` and `pip install git+https://...`.
16. **Repo settings** (any time; by milestone 11 at the latest). The GitHub project board is private while the repo is
    public. Discussions are off. There is no contact address for a code of conduct.
    - Issue, for the conduct address: [#101] CONTRIBUTING.md, code of conduct, triage page and install-problem template
    - Time: about 10 minutes.
    - **Recommendation:**
      - make the board public, so contributors can see which issues are ready to pick up;
      - keep Discussions off, and send questions to issues;
      - keep GitHub's private vulnerability reporting, on today, as the security channel;
      - give a separate address for conduct reports.

## Kill test

There are three checks, each with a deadline and numbers.

**1. Market: at the end of milestone 7, before the install work starts** (milestone 8, about 16-21.5 engineer-days).

On the x86 PC, with no account, test E2B Embed's desktop against four conditions:

- it reaches a first screenshot within 5 minutes of a clean install;
- it enforces an egress allowlist that deskbox's network escape attacks ([#45] Network escape attacks) can't get
  around, aimed only at the PC and reserved address ranges;
- it adds credentials outside the sandbox;
- it gets a new desktop to its first page request within 2x of deskbox's Firecracker warm reset p50 on the same PC.
  Both are timed as `deskbox bench` times it: from the call until the caller sees a local server's record of the
  browser's request, polled every 50 ms (ARCHITECTURE.md §9.1).

If E2B Embed meets all four, stop v1 product work. Ship verify, the attacks and bench as a suite that tests any
sandbox, and say so in the README.

If the PC can't run E2B Embed (its [README](https://github.com/e2b-dev/runtime/blob/main/embed/README.md) recommends 12
GiB of RAM and 20 GiB of free disk), record that, and decide on the other checks. Vendor numbers measure other spans
and can't stand in for the run.

**2. Early adoption: at the end of milestone 8, before milestone 9 starts.**

3 people outside the project install the signed CI candidate from the README alone, on their own machines. At least 2
must reach a first screenshot within 10 minutes.

Otherwise fix what stopped them before milestone 9 starts, and run the check again with 3 new testers. If it fails
twice, change course: the install, not the API, is the next milestone's work.

**3. Adoption: before v1.0.0 is published.**

3 people outside the project, none of them milestone 8's testers, install v1.0.0-rc.1 from the README alone, on their
own machines. At least 2 must reach a first screenshot within 10 minutes, and at least 1 must drive sessions from their
own code within a week.

Otherwise don't publish v1.0.0. Fix what stopped them, then run the check again with 3 new testers. If it fails twice,
keep the repo as a testbed and say so in the README.

**Change course (keep going, change the plan):**

- An egress bypass on every runtime (milestone 6): stop all other work until the egress path is redesigned.
- An escape on one runtime that a spec or filter fix doesn't close: that runtime is a default nowhere, and the docs
  say why.
- The quickstart's floor is over 5 minutes at 100 Mbit/s ([#67] Measure the quickstart's floor): cut the download
  before the installers are written.
- Clones fail the snapshot rule on bare metal: `--snapshot` leaves v1's claims (an experimental flag only), and #34
  closes without a build.
- A real-model task fails with a deskbox error (an API 5xx or 409, a dead sandbox, or an allowlisted host refused)
  (#10): fix it before milestone 9 freezes the API.
- A caller-secret leak that a fix doesn't close, or a high or critical review finding in caller secrets that v1 can't
  fix: caller secrets leave v1, credentials stay minted test tokens, and the README says so.

[#36]: https://github.com/dbabi/deskbox/issues/36
[#37]: https://github.com/dbabi/deskbox/issues/37
[#38]: https://github.com/dbabi/deskbox/issues/38
[#39]: https://github.com/dbabi/deskbox/issues/39
[#40]: https://github.com/dbabi/deskbox/issues/40
[#41]: https://github.com/dbabi/deskbox/issues/41
[#42]: https://github.com/dbabi/deskbox/issues/42
[#43]: https://github.com/dbabi/deskbox/issues/43
[#44]: https://github.com/dbabi/deskbox/issues/44
[#45]: https://github.com/dbabi/deskbox/issues/45
[#46]: https://github.com/dbabi/deskbox/issues/46
[#47]: https://github.com/dbabi/deskbox/issues/47
[#48]: https://github.com/dbabi/deskbox/issues/48
[#49]: https://github.com/dbabi/deskbox/issues/49
[#50]: https://github.com/dbabi/deskbox/issues/50
[#51]: https://github.com/dbabi/deskbox/issues/51
[#52]: https://github.com/dbabi/deskbox/issues/52
[#53]: https://github.com/dbabi/deskbox/issues/53
[#54]: https://github.com/dbabi/deskbox/issues/54
[#55]: https://github.com/dbabi/deskbox/issues/55
[#56]: https://github.com/dbabi/deskbox/issues/56
[#57]: https://github.com/dbabi/deskbox/issues/57
[#58]: https://github.com/dbabi/deskbox/issues/58
[#59]: https://github.com/dbabi/deskbox/issues/59
[#60]: https://github.com/dbabi/deskbox/issues/60
[#61]: https://github.com/dbabi/deskbox/issues/61
[#62]: https://github.com/dbabi/deskbox/issues/62
[#63]: https://github.com/dbabi/deskbox/issues/63
[#64]: https://github.com/dbabi/deskbox/issues/64
[#65]: https://github.com/dbabi/deskbox/issues/65
[#66]: https://github.com/dbabi/deskbox/issues/66
[#67]: https://github.com/dbabi/deskbox/issues/67
[#68]: https://github.com/dbabi/deskbox/issues/68
[#69]: https://github.com/dbabi/deskbox/issues/69
[#70]: https://github.com/dbabi/deskbox/issues/70
[#71]: https://github.com/dbabi/deskbox/issues/71
[#72]: https://github.com/dbabi/deskbox/issues/72
[#73]: https://github.com/dbabi/deskbox/issues/73
[#74]: https://github.com/dbabi/deskbox/issues/74
[#75]: https://github.com/dbabi/deskbox/issues/75
[#76]: https://github.com/dbabi/deskbox/issues/76
[#77]: https://github.com/dbabi/deskbox/issues/77
[#78]: https://github.com/dbabi/deskbox/issues/78
[#79]: https://github.com/dbabi/deskbox/issues/79
[#80]: https://github.com/dbabi/deskbox/issues/80
[#81]: https://github.com/dbabi/deskbox/issues/81
[#82]: https://github.com/dbabi/deskbox/issues/82
[#83]: https://github.com/dbabi/deskbox/issues/83
[#84]: https://github.com/dbabi/deskbox/issues/84
[#85]: https://github.com/dbabi/deskbox/issues/85
[#86]: https://github.com/dbabi/deskbox/issues/86
[#87]: https://github.com/dbabi/deskbox/issues/87
[#88]: https://github.com/dbabi/deskbox/issues/88
[#89]: https://github.com/dbabi/deskbox/issues/89
[#90]: https://github.com/dbabi/deskbox/issues/90
[#91]: https://github.com/dbabi/deskbox/issues/91
[#92]: https://github.com/dbabi/deskbox/issues/92
[#93]: https://github.com/dbabi/deskbox/issues/93
[#94]: https://github.com/dbabi/deskbox/issues/94
[#95]: https://github.com/dbabi/deskbox/issues/95
[#96]: https://github.com/dbabi/deskbox/issues/96
[#97]: https://github.com/dbabi/deskbox/issues/97
[#98]: https://github.com/dbabi/deskbox/issues/98
[#99]: https://github.com/dbabi/deskbox/issues/99
[#100]: https://github.com/dbabi/deskbox/issues/100
[#101]: https://github.com/dbabi/deskbox/issues/101
[#102]: https://github.com/dbabi/deskbox/issues/102
[#103]: https://github.com/dbabi/deskbox/issues/103
[#104]: https://github.com/dbabi/deskbox/issues/104
[#105]: https://github.com/dbabi/deskbox/issues/105
[#106]: https://github.com/dbabi/deskbox/issues/106
[#107]: https://github.com/dbabi/deskbox/issues/107
