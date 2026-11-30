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

# Firecracker: the release binary, checked against its published sha256, and a guest kernel built here.
fc_version=v1.18.0
if [ "$(/usr/local/bin/firecracker --version 2>/dev/null | head -1)" != "Firecracker $fc_version" ]; then
  fc_url=https://github.com/firecracker-microvm/firecracker/releases/download/$fc_version
  fc_tgz=firecracker-$fc_version-aarch64.tgz
  tmp=$(mktemp -d /tmp/deskbox-firecracker.XXXXXX)
  curl -fsSL -o "$tmp/$fc_tgz" "$fc_url/$fc_tgz"
  curl -fsSL -o "$tmp/$fc_tgz.sha256.txt" "$fc_url/$fc_tgz.sha256.txt"
  (cd "$tmp" && sha256sum -c "$fc_tgz.sha256.txt")
  tar -C "$tmp" -xzf "$tmp/$fc_tgz"
  install -m 0755 "$tmp/release-$fc_version-aarch64/firecracker-$fc_version-aarch64" /usr/local/bin/firecracker
  rm -rf "$tmp"
fi
# The guest kernel: pinned sources and the config in image/kernel/, built by image/build-kernel.sh (under 8 minutes on
# the VM's 4 vCPUs, the download included), and again whenever the script or a config changes.
kernel=/var/lib/deskbox/images/vmlinux
inputs=$(cat /deskbox/image/build-kernel.sh /deskbox/image/kernel/*.config | sha256sum | cut -d' ' -f1)
if [ "$(cat "$kernel.inputs" 2>/dev/null)" != "$inputs" ]; then
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends build-essential flex bison bc \
    libelf-dev libssl-dev xz-utils
  /deskbox/image/build-kernel.sh "$kernel"
  echo "$inputs" >"$kernel.inputs"
fi
# The microVMs' root image, made again whenever the rootfs is newer.
rootfs=/var/lib/deskbox/images/base
if ! [ -f "$rootfs.ext4" ] || [ "$rootfs" -nt "$rootfs.ext4" ]; then
  /deskbox/image/build-ext4.sh "$rootfs" "$rootfs.ext4"
fi
