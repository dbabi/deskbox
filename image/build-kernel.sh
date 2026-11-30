#!/usr/bin/env bash
# Builds the guest kernel Firecracker microVMs boot: Linux from kernel.org, with Firecracker's CI config for that
# version and deskbox's options on top (image/kernel/), as the uncompressed arm64 Image Firecracker boots on aarch64.
# Runs inside the deskbox Lima VM as root, after vm/provision.sh has installed the build tools.
#   build-kernel.sh [out]   default: /var/lib/deskbox/images/vmlinux, with its full config beside it as <out>.config
set -euo pipefail

version=6.18.62
# The tarball's sha256 as kernel.org's signed sha256sums.asc for v6.x lists it.
sha256=490a7aedf1b355c565d3a6c05333ccccb5da82064eca46b590448a7099d7d651
cfg=$(cd "$(dirname "$0")" && pwd)/kernel
out=${1:-/var/lib/deskbox/images/vmlinux}
work=$(mktemp -d /var/tmp/deskbox-kernel.XXXXXX)
trap 'rm -rf "$work"' EXIT

curl -fsSL -o "$work/linux.tar.xz" "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-$version.tar.xz"
echo "$sha256  $work/linux.tar.xz" | sha256sum -c
tar -C "$work" -xJf "$work/linux.tar.xz"
src=$work/linux-$version
# Firecracker's options, then deskbox's: the later value wins. olddefconfig sets what this compiler decides.
cat "$cfg/firecracker-ci-aarch64-$version.config" "$cfg/deskbox.config" >"$src/.config"
make -C "$src" -s ARCH=arm64 olddefconfig
# olddefconfig quietly drops an option whose dependencies are not met; each of deskbox's must be there as written.
grep '^CONFIG_' "$cfg/deskbox.config" | while read -r opt; do
  grep -qxF "$opt" "$src/.config" || { echo "build-kernel: $opt did not survive olddefconfig" >&2; exit 1; }
done
# A fixed build identity, so the same sources, config and compiler make the same Image.
export KBUILD_BUILD_TIMESTAMP="2026-11-25 00:00:00 UTC" KBUILD_BUILD_USER=deskbox KBUILD_BUILD_HOST=deskbox \
  KBUILD_BUILD_VERSION=1
make -C "$src" -s ARCH=arm64 -j"$(nproc)" Image
# Readable by the unprivileged uid each Firecracker process runs as; writable by no one but root.
install -m 0644 "$src/.config" "$out.config"
install -m 0644 "$src/arch/arm64/boot/Image" "$out.new"
mv "$out.new" "$out"
ls -l "$out"
sha256sum "$out"
