#!/usr/bin/env bash
# Inside the VM, as root: install the freshly built binaries and (re)start deskboxd with the given flags.
#   deskboxd.sh start [deskboxd flags...]   deskboxd.sh stop
set -euo pipefail
pidfile=/run/deskbox-deskboxd.pid
stop() {
  if [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then
    kill "$(cat "$pidfile")"
    for _ in $(seq 50); do kill -0 "$(cat "$pidfile")" 2>/dev/null || break; sleep 0.1; done
  fi
  rm -f "$pidfile"
}
case "${1:-}" in
stop) stop ;;
start)
  shift
  stop
  install -m 0755 /deskbox/bin/linux/deskboxd /deskbox/bin/linux/deskbox-guest /var/lib/deskbox/bin/
  nohup /var/lib/deskbox/bin/deskboxd "$@" >>/var/log/deskboxd.log 2>&1 &
  echo $! >"$pidfile"
  for _ in $(seq 100); do curl -fs 127.0.0.1:18170/healthz >/dev/null && exit 0; sleep 0.1; done
  echo "deskboxd did not come up" >&2; tail -20 /var/log/deskboxd.log >&2; exit 1 ;;
*) echo "usage: $0 start [flags]|stop" >&2; exit 2 ;;
esac
