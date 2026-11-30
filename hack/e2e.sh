#!/usr/bin/env bash
# Builds deskbox, runs it in the deskbox VM, and runs the scripted driver, the isolation checks and the timings.
# Evidence goes to results/<runtime>/. Runs on the Mac.
#   hack/e2e.sh [runtime...]     runc, crun, runsc (containers) or firecracker (microVMs); default: runc
# firecracker-snapshot is Firecracker with every microVM restored from one snapshot (deskboxd --snapshot); its evidence
# goes to results/firecracker/snapshot/, and its bench gives each page 10 minutes, not 30 s: under a loaded Mac a
# clone's first page has taken minutes (results/README.md).
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/sdk/go1.26.11/bin:$PATH" GOPROXY=direct
runtimes=("${@:-runc}")
n=${N:-10}

for c in deskboxd deskbox-guest; do
  GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o "bin/linux/$c" "./cmd/$c"
done
go build -o bin/deskbox ./cmd/deskbox
vm() { limactl shell deskbox -- "$@"; }
# (Re)starts deskboxd in the VM with the given flags and waits until the Mac reaches its API: Lima forwards the port
# only after the VM listens on it, so a call right after the start could find nothing there (#5's runs).
start() {
  vm sudo /deskbox/vm/deskboxd.sh start "$@"
  for _ in $(seq 100); do
    curl -fs 127.0.0.1:18170/healthz >/dev/null && return
    sleep 0.1
  done
  echo "deskboxd's API is not forwarded to the Mac" >&2
  return 1
}
# Waits for deskboxd's pool to hold a warm sandbox, up to 90 s as bench does. A refill starts only --refill-delay
# after the last claim (2 s under runsc).
warm() {
  for _ in $(seq 900); do
    [[ $(curl -fs 127.0.0.1:18170/healthz) == *'"warm":1'* ]] && return
    sleep 0.1
  done
  echo "pool never warm" >&2
  return 1
}
# An address on the VM the sandbox must not reach directly: the VM's own sshd on its primary interface.
direct="$(vm sh -c "ip -4 -o addr show scope global | awk '{print \$4}' | cut -d/ -f1 | head -1"):22"

for rt in "${runtimes[@]}"; do
  out="results/$rt" bin=$rt flags=(--runtime "$rt") page_wait=30s
  if [ "$rt" = firecracker-snapshot ]; then
    out=results/firecracker/snapshot bin=firecracker flags=(--runtime firecracker --snapshot) page_wait=10m
  fi
  mkdir -p "$out"
  echo "== $rt: demo and isolation checks"
  start "${flags[@]}" --pool 1 --allow-exec
  ./bin/deskbox demo --record --out "$out/demo"
  ./bin/deskbox verify --out "$out" --direct "$direct" --probes
  # Host side, any runtime: the host uid of every process in a sandbox cgroup. None may be root. demo and verify
  # have deleted their sessions, so the sandbox read is the pool's.
  warm
  vm sudo /deskbox/hack/host-uids.sh >"$out/host-uids.txt"
  echo "== $rt: timings, warm pool"
  start "${flags[@]}" --pool 1
  ./bin/deskbox bench --out "$out" --n "$n" --label pool1 --trace --page-wait "$page_wait"
  echo "== $rt: timings, no pool (cold)"
  start "${flags[@]}" --pool 0
  ./bin/deskbox bench --out "$out" --n "$n" --label pool0 --trace --page-wait "$page_wait"
  vm sudo /deskbox/vm/deskboxd.sh stop
  # The median run of each configuration as a timeline.
  for f in "$out"/trace-pool0.json "$out"/trace-pool1.json; do
    python3 -I hack/trace-svg.py "$f" -o "${f%.json}.svg"
  done
  # Every sandbox is gone: no cgroup left behind.
  left=$(vm sh -c 'ls -d /sys/fs/cgroup/deskbox/dbx-* 2>/dev/null | wc -l')
  echo "sandbox cgroups left after stop: $left" | tee "$out/cgroups-left.txt"
  [ "$left" -eq 0 ]
  vm sh -c 'uname -r; nproc; free -m | sed -n 2p' >"$out/vm.txt"
  vm "$bin" --version >>"$out/vm.txt" 2>&1 || true
  # A microVM boots its own kernel, the one image/build-kernel.sh made, from the image made out of the rootfs.
  [ "$bin" != firecracker ] || vm sh -c 'cd /var/lib/deskbox/images; ls -l base.ext4; sha256sum vmlinux;
    grep -x CONFIG_SECURITY_YAMA=y vmlinux.config' >>"$out/vm.txt"
done
