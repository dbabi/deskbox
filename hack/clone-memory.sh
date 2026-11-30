#!/usr/bin/env bash
# Memory per microVM: clones of one snapshot (deskboxd --snapshot) against microVMs booted in full. Starts deskboxd
# with a warm pool, opens the stand-in page in K sessions, waits for the pool to refill, then reads each VMM's guest
# memory from its smaps: the pages it shares with other processes, its clones, and the ones it alone has. Runs on the
# Mac; "probe" is the part that runs in the VM, as root.
# With "idle", the sessions open no page, so nothing navigates.
# Evidence: results/firecracker/snapshot/clone-memory-<mode>[-idle].txt
#   hack/clone-memory.sh snapshot|boot [K] [idle]       hack/clone-memory.sh probe <guest memory, kB>
set -euo pipefail
cd "$(dirname "$0")/.."

if [ "${1:-}" = probe ]; then
  kb=${2:?guest memory in kB}
  # DESKBOX_PROBE_ROOT points it at a fake tree instead of /, for its test.
  root=${DESKBOX_PROBE_ROOT:-}
  [ -n "$root" ] || { free -m; echo; }
  # Every VMM's guest memory: the mapping of the snapshot's memory file in a clone, anonymous memory in a VM booted in
  # full. Firecracker maps it whole, so it is the one mapping of the guest's size. Pss counts a page shared by n
  # processes as 1/n in each; a shared page is Shared_*, a page only this VMM maps, or wrote, Private_*.
  printf '%-18s %-9s %9s %9s %9s %9s %9s %9s %12s\n' sandbox cpu.weight rss_kB pss_kB shared_clean private_clean \
    private_dirty anon_kB memory.current
  for d in "$root"/proc/[0-9]*; do
    args=$(tr '\0' ' ' <"$d/cmdline" 2>/dev/null) || continue
    [[ $args == "/usr/local/bin/firecracker --id dbx-"* ]] || continue
    id=$(awk '{print $3}' <<<"$args")
    p=${d##*/}
    cg=$root/sys/fs/cgroup/deskbox/$id
    awk -v kb="$kb" -v id="$id" -v w="$(cat "$cg/cpu.weight")" -v cur="$(cat "$cg/memory.current")" '
      /^[0-9a-f]+-[0-9a-f]+ / {m = 0}
      /^Size:/ {m = ($2 == kb)}
      m && /^(Rss|Pss|Shared_Clean|Private_Clean|Private_Dirty|Anonymous):/ {v[$1] = $2}
      END {printf "%-18s %-9s %9d %9d %9d %9d %9d %9d %12d\n", id, w, v["Rss:"], v["Pss:"], v["Shared_Clean:"],
        v["Private_Clean:"], v["Private_Dirty:"], v["Anonymous:"], cur}' "$root/proc/$p/smaps"
  done
  exit 0
fi

mode=${1:?snapshot or boot}
k=${2:-3}
idle=${3:-}
spec='{"allow":["app.deskbox.test"],"credentials":[{"host":"app.deskbox.test"}],"url":"http://app.deskbox.test/"}'
what="on the stand-in page" polls=3000
case $idle in
idle)
  spec='{"allow":["app.deskbox.test"],"credentials":[{"host":"app.deskbox.test"}]}'
  what="opening no page" polls=0
  ;;
"") ;;
*) echo "the third argument is idle or nothing" >&2; exit 2 ;;
esac
flags=(--runtime firecracker --pool 1 --max "$k")
case $mode in
snapshot) flags+=(--snapshot) ;;
boot) ;;
*) echo "mode: snapshot or boot" >&2; exit 2 ;;
esac
export PATH="$HOME/sdk/go1.26.11/bin:$PATH" GOPROXY=direct
for c in deskboxd deskbox-guest; do
  GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "bin/linux/$c" "./cmd/$c"
done
vm() { limactl shell deskbox -- "$@"; }
api=http://127.0.0.1:18170
warm() {
  for _ in $(seq 3000); do
    [[ $(curl -fs "$api/healthz") == *'"warm":1'* ]] && return
    sleep 0.1
  done
  echo "pool never warm" >&2
  return 1
}
out=results/firecracker/snapshot/clone-memory-$mode${idle:+-$idle}.txt
mkdir -p "$(dirname "$out")"
vm sudo /deskbox/vm/deskboxd.sh start "${flags[@]}"
trap 'vm sudo /deskbox/vm/deskboxd.sh stop' EXIT
{
  echo "hack/clone-memory.sh $mode $k $idle: deskboxd ${flags[*]}; $k sessions $what, then the pool refilled"
  echo "$(date -u +%FT%TZ) load: $(sysctl -n vm.loadavg)"
  warm
  for _ in $(seq "$k"); do
    t0=$(python3 -I -c 'import time; print(time.time())')
    id=$(curl -fsS -X POST "$api/v1/sessions" -d "$spec" |
      python3 -I -c 'import json,sys; print(json.load(sys.stdin)["session"]["id"])')
    page="no page request after 300 s"
    [ "$polls" != 0 ] || page="no page asked for"
    for ((i = 0; i < polls; i++)); do
      if [[ $(curl -fs "$api/v1/sessions/$id/standin") == *'"first_visits":1'* ]]; then
        page="page request $(python3 -I -c "import time; print('%.1f' % (time.time() - $t0))") s after the create"
        break
      fi
      sleep 0.1
    done
    echo "session $id: $page"
    warm
  done
  sleep 60 # let every sandbox settle: a clone touches its pages for about a minute after its restore
  echo
  vm sudo /deskbox/hack/clone-memory.sh probe $((1024 * 1024))
  echo "$(date -u +%FT%TZ) load: $(sysctl -n vm.loadavg)"
} | tee "$out" # stopping deskboxd ends the sessions
