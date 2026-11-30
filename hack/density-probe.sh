#!/usr/bin/env bash
# Inside the VM, as root: prints what the density sweep (cmd/deskbox density) measures at each step, one
# "<kind> <sandbox or -> <key> <value>" per line: deskboxd's command line, the VM's /proc/meminfo (kB), and for every
# sandbox cgroup its memory and CPU files (bytes), its processes, and the smaps_rollup Rss and Pss (kB) of each
# address space in it, once however many of its processes share it.
# DESKBOX_PROBE_ROOT points it at a fake tree instead of /, for its test.
set -euo pipefail
root=${DESKBOX_PROBE_ROOT:-}
kcmp=
if [ -z "$root" ]; then
  case $(uname -m) in
  aarch64) kcmp=272 ;;
  x86_64) kcmp=312 ;;
  *) echo "density-probe: kcmp's syscall number on $(uname -m) is not known" >&2; exit 1 ;;
  esac
fi
# shares <pid> "<pids>" prints yes if the process shares its address space with one of the others, else no. gVisor's
# systrap stubs do: they are separate processes on one address space (clone with CLONE_VM but not CLONE_THREAD), and
# each one's smaps_rollup is that whole address space, so a sum over processes counts it once per stub (3.4 times
# over for a gVisor sandbox in the VM: 48 processes, 15 address spaces). kcmp(2) KCMP_VM tells; in a fake tree,
# proc/<pid>/mm names the address space. perl is in Debian's perl-base, which every install has.
shares() {
  perl -e '
    my ($nr, $root, $p, $others) = @ARGV;
    sub mm { open(my $f, "<", "$root/proc/$_[0]/mm") or return "pid $_[0]"; local $/; return <$f> }
    for my $q (split " ", $others) {
      if ($root ne "") { if (mm($p) eq mm($q)) { print "yes\n"; exit } next }
      # +0: syscall passes a string as a pointer. 1 is KCMP_VM; 0 means the same address space.
      my $r = syscall($nr + 0, $p + 0, $q + 0, 1, 0, 0);
      if ($r == 0) { print "yes\n"; exit }
      # ESRCH (3): one of them exited after its smaps_rollup was read; it stays counted on its own.
      die "density-probe: kcmp $p $q: $!\n" if $r < 0 && $! != 3;
    }
    print "no\n";
  ' "$kcmp" "$root" "$@"
}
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
  # Every process in the sandbox's cgroup or one below it; a process that exits in between is skipped. The first
  # process of each address space speaks for it.
  seen=
  { find "$d" -name cgroup.procs -exec cat {} + 2>/dev/null || true; } | while read -r p; do
    if r=$(awk -v id="$id" '$1 ~ /^(Rss|Pss|Pss_Anon|Pss_File|Pss_Shmem):$/ {sub(":", "", $1); print "smaps", id, $1, $2}' \
      "$root/proc/$p/smaps_rollup" 2>/dev/null); then
      echo "proc $id pid $p"
      shared=$(shares "$p" "$seen")
      if [ "$shared" = no ]; then
        seen="$seen $p"
        echo "mm $id pid $p"
        if [ -n "$r" ]; then echo "$r"; fi
      fi
    fi
  done
done
