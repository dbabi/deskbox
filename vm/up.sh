#!/usr/bin/env bash
# Creates (first time) and starts the deskbox Lima VM. Runs on the Mac.
# Waits while free memory is under 25%, since the Mac runs other VMs too.
set -euo pipefail
cd "$(dirname "$0")/.."

until free=$(memory_pressure -Q | awk -F': ' '/free percentage/ {gsub("%","",$2); print $2}') && [ "$free" -ge 25 ]; do
  echo "free memory ${free}% < 25%, waiting"
  sleep 30
done
if ! limactl list -q 2>/dev/null | grep -qx deskbox; then
  limactl create --name=deskbox --tty=false vm/deskbox.yaml
fi
if [ "$(limactl list --format '{{.Status}}' deskbox)" != Running ]; then
  limactl start deskbox --tty=false
fi
limactl shell deskbox -- sudo /deskbox/vm/provision.sh
