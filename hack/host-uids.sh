#!/usr/bin/env bash
# Inside the VM, as root: prints host uid, pid and command of every process in a deskbox sandbox cgroup, and fails if
# any runs as host root.
set -euo pipefail
bad=0
n=0
for p in /proc/[0-9]*; do
  cg=$(cat "$p/cgroup" 2>/dev/null) || continue
  case "$cg" in *"/deskbox/dbx-"*) ;; *) continue ;; esac
  uid=$(awk '/^Uid:/ {print $3}' "$p/status" 2>/dev/null) || continue
  n=$((n + 1))
  printf '%s\t%s\t%s\t%s\n' "$uid" "${p#/proc/}" "${cg##*/deskbox/}" "$(tr '\0' ' ' <"$p/cmdline" | cut -c1-80)"
  [ "$uid" != 0 ] || bad=$((bad + 1))
done
echo "processes in sandbox cgroups: $n, running as host root: $bad"
[ "$n" -gt 0 ] && [ "$bad" -eq 0 ]
