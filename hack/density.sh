#!/usr/bin/env bash
# Density sweep on one runtime: starts sessions one at a time, each with the stand-in page open, until one more would
# take the VM's available memory under 20%, or K sessions (at most 32, the default, which is above where the floor
# stops a sweep). At each step it records how long the new session took to load, the VM's memory, and every sandbox's
# cgroup memory, CPU cap and process Rss and Pss (Pss shows the pages sandboxes share). CPUS caps each sandbox's CPU
# time (deskboxd --cpus); 0 is no cap. Runs on the Mac.
# Evidence: results/<runtime>/density-sweep.json, or density-sweep-cpus<CPUS>.json with a cap.
#   hack/density.sh <runtime> [K] [CPUS]
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/sdk/go1.26.11/bin:$PATH" GOPROXY=direct
rt=${1:?runtime}
k=${2:-32}
cpus=${3:-0}
{ [ "$k" -ge 1 ] && [ "$k" -le 32 ]; } 2>/dev/null || { echo "K must be 1 to 32" >&2; exit 2; }
label=
[ "$cpus" = 0 ] || label="cpus$cpus"
out="results/$rt"
mkdir -p "$out"
for c in deskboxd deskbox-guest; do
  GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "bin/linux/$c" "./cmd/$c"
done
go build -o bin/deskbox ./cmd/deskbox
vm() { limactl shell deskbox -- "$@"; }
# No pool: every step is one more sandbox and nothing else, booted while the earlier sessions stay open.
vm sudo /deskbox/vm/deskboxd.sh start --runtime "$rt" --pool 0 --max "$k" --cpus "$cpus"
trap 'vm sudo /deskbox/vm/deskboxd.sh stop' EXIT
./bin/deskbox density --out "$out" --sessions "$k" --floor 20 --label "$label" -- \
  limactl shell deskbox -- sudo /deskbox/hack/density-probe.sh
