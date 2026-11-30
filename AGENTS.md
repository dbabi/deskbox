# Agent instructions

These rules apply to Codex, Claude and every other agent working in this repository.

## Changes

1. Every change starts with a GitHub issue.
2. Branch from `main` as `issue-<n>-<slug>`. Never push to `main`.
3. Run `go vet ./... && go test -race ./...`, `gofmt -l .` (must print nothing) and
   `shellcheck hack/*.sh vm/*.sh image/*.sh`.
4. A change to the sandbox spec, the guest, the proxy or the session manager also runs `hack/e2e.sh` for every
   runtime it touches, and updates `results/` with the new evidence.
5. Record each design decision and why in `DECISIONS.md`. Keep `STATUS.md` current.
6. Open a pull request with `Closes #<n>` in the body. Merge only when `test` and `lint` are green. Squash merge.

## Rules

- Every listener binds 127.0.0.1 or a Unix socket.
- No real credentials anywhere: fake keys and the stand-in upstream only.
- Tests and probes touch only the local machine and its own sandboxes. Refusal checks use names the proxy refuses
  before any lookup.
- Results are measured, not claimed: keep the command and its output under `results/`.
