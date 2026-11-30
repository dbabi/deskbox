#!/usr/bin/env bash
# Builds the read-only sandbox rootfs every deskbox session shares.
# Runs inside the deskbox Lima VM as root. Output: /var/lib/deskbox/images/base
set -euo pipefail

out=${1:-/var/lib/deskbox/images/base}
work="$out.new"
mirror=http://deb.debian.org/debian
pkgs=(chromium xvfb fonts-dejavu-core curl ca-certificates procps)

rm -rf "$work"
debootstrap --variant=minbase trixie "$work" "$mirror"
mount -t proc proc "$work/proc"
trap 'umount "$work/proc" 2>/dev/null || true' EXIT
chroot "$work" env DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${pkgs[@]}"
chroot "$work" apt-get clean
umount "$work/proc"
trap - EXIT

# Session user, uid 1000 inside the container.
chroot "$work" useradd -u 1000 -m -s /bin/sh desk
rm -rf "$work/var/lib/apt/lists/"* "$work/var/cache/apt/"*
# Mount points the OCI config uses.
mkdir -p "$work/run/deskbox" "$work/opt/deskbox"
touch "$work/opt/deskbox/deskbox-guest"

rm -rf "$out"
mv "$work" "$out"
du -sh "$out"
