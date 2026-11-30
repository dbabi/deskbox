#!/usr/bin/env bash
# Starts K sessions on one runtime, each with the stand-in page open, and records each sandbox's memory
# (cgroup memory.current) and the VM's free memory. Capped at 6 sessions. Runs on the Mac.
#   hack/density.sh <runtime> [K]
set -euo pipefail
cd "$(dirname "$0")/.."
rt=${1:?runtime}
k=${2:-6}
[ "$k" -le 6 ] || { echo "K capped at 6" >&2; exit 2; }
out="results/$rt/density.txt"
api=http://127.0.0.1:18170
vm() { limactl shell deskbox -- "$@"; }
vm sudo /deskbox/vm/deskboxd.sh start --runtime "$rt" --pool 0 --max "$k"
{
  echo "# $rt: $k sessions with the stand-in page open; $(date -u +%FT%TZ)"
  echo "## VM memory before"
  vm free -m
  ids=()
  for _ in $(seq "$k"); do
    ids+=("$(curl -fsS -XPOST "$api/v1/sessions" -d '{"allow":["app.deskbox.test"],"url":"http://app.deskbox.test/"}' | sed -E 's/.*"id":"([^"]+)".*/\1/')")
  done
  sleep 5
  for id in "${ids[@]}"; do curl -fsS -o /dev/null "$api/v1/sessions/$id/screenshot"; done
  echo "## per-sandbox memory.current (bytes)"
  # shellcheck disable=SC2016 # expands in the VM
  vm sudo sh -c 'for f in /sys/fs/cgroup/deskbox/*/memory.current; do echo "$(cat "$f") $f"; done' || true
  echo "## VM memory with $k sessions"
  vm free -m
  for id in "${ids[@]}"; do curl -fsS -XDELETE "$api/v1/sessions/$id"; done
} | tee "$out"
vm sudo /deskbox/vm/deskboxd.sh stop
