#!/usr/bin/env bash
# Times N sandboxes from start to their guest's hello against the running deskboxd, which must run with --pool 0, so
# that each create starts a sandbox of its own: a boot, or under --snapshot a restore. Each session has no URL, so
# nothing navigates, and it is deleted before the next create. Prints every run's boot spans from its trace, then
# p50 and p95. Runs on the Mac.
# DESKBOX_API points it at another deskboxd API, for its test.
#   hack/hello-time.sh [N]
set -euo pipefail
n=${1:-20}
api=${DESKBOX_API:-http://127.0.0.1:18170}
runs=$(mktemp /tmp/deskbox-hello.XXXXXX)
trap 'rm -f "$runs"' EXIT
for i in $(seq "$n"); do
  id=$(curl -fsS -X POST "$api/v1/sessions" -d '{"allow":["app.deskbox.test"]}' |
    python3 -I -c 'import json,sys; print(json.load(sys.stdin)["session"]["id"])')
  curl -fsS "$api/v1/sessions/$id/trace" >>"$runs"
  echo >>"$runs"
  curl -fsS -X DELETE "$api/v1/sessions/$id" >/dev/null
  echo "run $i: $id" >&2
done
python3 -I - "$runs" <<'EOF'
import json, sys
rows = []
for line in open(sys.argv[1]):
    if not line.strip():
        continue
    g = json.loads(line)["generations"][0]
    s = {x["name"]: x["duration_ms"] for x in g["spans"]}
    rows.append((s["runtime_start"] + s["guest_hello"], s["runtime_start"], s["guest_hello"], s["prepare"], g["sandbox"]))
print("run  start_to_hello_ms  runtime_start_ms  guest_hello_ms  prepare_ms  sandbox")
for i, r in enumerate(rows, 1):
    print("%3d  %17.1f  %16.1f  %14.1f  %10.1f  %s" % ((i,) + r))
for k, name in [(0, "start to hello"), (1, "runtime_start"), (2, "guest_hello")]:
    v = sorted(r[k] for r in rows)
    q = lambda p: v[min(len(v) - 1, int(p * len(v)))]
    print("%-15s n=%d p50 %.1f ms p95 %.1f ms min %.1f max %.1f" % (name, len(v), q(0.5), q(0.95), v[0], v[-1]))
EOF
