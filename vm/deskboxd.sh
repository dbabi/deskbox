#!/usr/bin/env bash
# Inside the VM, as root: install the freshly built binaries and (re)start deskboxd with the given flags.
#   deskboxd.sh start [deskboxd flags...]   deskboxd.sh stop
set -euo pipefail
pidfile=/run/deskbox-deskboxd.pid
# stop returns once the old deskboxd has exited, so a new one never runs beside it: each one's startup cleanup removes
# the sandboxes it finds. deskboxd's own shutdown cancels the boots in flight; one still running 30 s after SIGTERM
# gets SIGKILL. Its microVMs die with it, and the next start removes the containers and the dirs it leaves.
stop() {
  [ -f "$pidfile" ] || return 0
  pid=$(cat "$pidfile")
  if kill -0 "$pid" 2>/dev/null; then
    stopped=1
    kill "$pid"
    for _ in $(seq 300); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
    if kill -0 "$pid" 2>/dev/null; then
      echo "deskboxd $pid still running 30 s after SIGTERM: SIGKILL" >&2
      kill -9 "$pid"
      for _ in $(seq 100); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
      if kill -0 "$pid" 2>/dev/null; then
        echo "deskboxd $pid did not exit" >&2
        return 1
      fi
    fi
  fi
  rm -f "$pidfile"
}
case "${1:-}" in
stop) stop ;;
start)
  shift
  stop
  # Lima's port forwarder can drop the API's forward when the port closes and opens again within milliseconds: it
  # processed the old listener's removal after the new one's addition once in #5's runs, and the Mac lost the API.
  [ -z "${stopped:-}" ] || sleep 1
  install -m 0755 /deskbox/bin/linux/deskboxd /deskbox/bin/linux/deskbox-guest /var/lib/deskbox/bin/
  nohup /var/lib/deskbox/bin/deskboxd "$@" >>/var/log/deskboxd.log 2>&1 &
  echo $! >"$pidfile"
  for _ in $(seq 100); do curl -fs 127.0.0.1:18170/healthz >/dev/null && exit 0; sleep 0.1; done
  echo "deskboxd did not come up" >&2; tail -20 /var/log/deskboxd.log >&2; exit 1 ;;
*) echo "usage: $0 start [flags]|stop" >&2; exit 2 ;;
esac
