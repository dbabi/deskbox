#!/usr/bin/env bash
# Inside the VM, as root: packages, the sandbox rootfs (once), and gVisor (once).
set -euo pipefail
if ! command -v runc >/dev/null || ! command -v debootstrap >/dev/null || ! command -v bzip2 >/dev/null; then
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq debootstrap runc crun curl ca-certificates bzip2
fi
# Rebuilt when a package the guest needs is missing, e.g. certutil in a rootfs from before HTTPS credentials.
base=/var/lib/deskbox/images/base
if ! [ -x "$base/usr/bin/chromium" ] || ! [ -x "$base/usr/bin/certutil" ]; then
  /deskbox/image/build-rootfs.sh
fi
install -d /var/lib/deskbox/bin

# Yama ptrace scope 1 (restricted). The Debian kernel defaults to scope 0, under which an unprivileged,
# capability-less process in a sandbox can still PTRACE_SEIZE PID 1 (same uid, PID 1 dumpable), which the escape
# probe suite must see refused. Scope 1 lets a process trace only its own descendants; neither the exec'd probe
# nor a renderer descends from the guest's PID 1, so the attach gets EPERM. gVisor refuses it already (its Yama
# default is relational). This is a VM-wide kernel setting, applied here so every bring-up has it.
install -d /etc/sysctl.d
printf 'kernel.yama.ptrace_scope = 1\n' >/etc/sysctl.d/10-deskbox-ptrace.conf
sysctl -q -w kernel.yama.ptrace_scope=1
# gVisor: the release tarball, checked against its published sha512.
if ! [ -x /usr/local/bin/runsc ] || ! [ -d /usr/local/bin/gvisor-bin ]; then
  base=https://storage.googleapis.com/gvisor/releases/release/latest/aarch64
  tmp=$(mktemp -d /tmp/deskbox-gvisor.XXXXXX)
  curl -fsSL -o "$tmp/gvisor.tar.bz2" "$base/gvisor.tar.bz2"
  curl -fsSL -o "$tmp/gvisor.tar.bz2.sha512" "$base/gvisor.tar.bz2.sha512"
  (cd "$tmp" && sha512sum -c gvisor.tar.bz2.sha512)
  tar -C "$tmp" -xjf "$tmp/gvisor.tar.bz2"
  # runsc looks for its sidecar binaries in gvisor-bin/ next to itself.
  install -m 0755 "$tmp/runsc" /usr/local/bin/runsc
  rm -rf /usr/local/bin/gvisor-bin
  cp -r "$tmp/gvisor-bin" /usr/local/bin/gvisor-bin
  chmod -R a+rX,go-w /usr/local/bin/gvisor-bin
  rm -rf "$tmp"
fi
