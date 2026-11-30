#!/usr/bin/env bash
# Inside the VM, as root: prints what the density sweep (cmd/deskbox density) measures at each step, one
# "<kind> <sandbox or -> <key> <value>" per line: deskboxd's command line, the VM's /proc/meminfo (kB), and for every
# sandbox cgroup its memory and CPU files (bytes) and the smaps_rollup Rss and Pss (kB) of each process in it.
# DESKBOX_PROBE_ROOT points it at a fake tree instead of /, for its test.
set -euo pipefail
root=${DESKBOX_PROBE_ROOT:-}
if pid=$(cat "$root/run/deskbox-deskboxd.pid" 2>/dev/null) && [ -r "$root/proc/$pid/cmdline" ]; then
  echo "daemon - cmdline $(tr '\0' ' ' <"$root/proc/$pid/cmdline")"
fi
awk '{sub(":", "", $1); print "mem -", $1, $2}' "$root/proc/meminfo"
for d in "$root"/sys/fs/cgroup/deskbox/dbx-*; do
  [ -d "$d" ] || continue
  id=${d##*/}
  for f in memory.current memory.peak cpu.max; do
    if [ -r "$d/$f" ]; then echo "cg $id $f $(cat "$d/$f")"; fi
  done
  awk -v id="$id" '$1 == "anon" || $1 == "file" || $1 == "shmem" {print "cg", id, "memory.stat." $1, $2}' \
    "$d/memory.stat" 2>/dev/null || true
  # Throttling shows a CPU cap at work, not just written down.
  awk -v id="$id" '$1 == "usage_usec" || $1 == "nr_throttled" || $1 == "throttled_usec" {print "cg", id, "cpu.stat." $1, $2}' \
    "$d/cpu.stat" 2>/dev/null || true
  # Every process in the sandbox's cgroup or one below it; a process that exits in between is skipped.
  { find "$d" -name cgroup.procs -exec cat {} + 2>/dev/null || true; } | while read -r p; do
    if r=$(awk -v id="$id" '$1 ~ /^(Rss|Pss|Pss_Anon|Pss_File|Pss_Shmem):$/ {sub(":", "", $1); print "smaps", id, $1, $2}' \
      "$root/proc/$p/smaps_rollup" 2>/dev/null); then
      echo "proc $id pid $p"
      if [ -n "$r" ]; then echo "$r"; fi
    fi
  done
done
