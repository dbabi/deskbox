#!/usr/bin/env bash
# Inside the VM, as root: packages, the sandbox rootfs (once), and gVisor (once).
set -euo pipefail
if ! command -v runc >/dev/null || ! command -v debootstrap >/dev/null || ! command -v bzip2 >/dev/null; then
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq debootstrap runc crun curl ca-certificates bzip2
fi
[ -x /var/lib/deskbox/images/base/usr/bin/chromium ] || /deskbox/image/build-rootfs.sh
install -d /var/lib/deskbox/bin
# gVisor: the release tarball, checked against its published sha512.
if ! command -v runsc >/dev/null; then
  base=https://storage.googleapis.com/gvisor/releases/release/latest/aarch64
  tmp=$(mktemp -d /tmp/deskbox-gvisor.XXXXXX)
  curl -fsSL -o "$tmp/gvisor.tar.bz2" "$base/gvisor.tar.bz2"
  curl -fsSL -o "$tmp/gvisor.tar.bz2.sha512" "$base/gvisor.tar.bz2.sha512"
  (cd "$tmp" && sha512sum -c gvisor.tar.bz2.sha512)
  tar -C "$tmp" -xjf "$tmp/gvisor.tar.bz2"
  install -m 0755 "$(find "$tmp" -type f -name runsc | head -1)" /usr/local/bin/runsc
  rm -rf "$tmp"
fi
