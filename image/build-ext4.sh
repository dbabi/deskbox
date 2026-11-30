#!/usr/bin/env bash
# Makes the read-only ext4 root image Firecracker microVMs boot from, out of the shared sandbox rootfs, so a microVM
# runs the same files a container does. Runs inside the deskbox Lima VM as root.
#   build-ext4.sh [rootfs dir] [image]   default: /var/lib/deskbox/images/base -> /var/lib/deskbox/images/base.ext4
set -euo pipefail

src=${1:-/var/lib/deskbox/images/base}
out=${2:-$src.ext4}
tmp=$out.new
[ -x "$src/usr/bin/chromium" ] || { echo "$src is not the sandbox rootfs" >&2; exit 1; }

# The files plus a tenth for ext4's own metadata. Nothing writes the image after this: microVMs get it read-only.
mib=$(du -s --block-size=1M "$src" | cut -f1)
rm -f "$tmp"
truncate -s "$((mib + mib / 10 + 64))M" "$tmp"
# No journal and no reserved blocks: the image is only ever read. -d copies owners, modes and links from the rootfs.
mkfs.ext4 -q -F -d "$src" -L deskbox-root -O ^has_journal -m 0 "$tmp"
e2fsck -fn "$tmp" >/dev/null
# Readable by the unprivileged uid each Firecracker process runs as; writable by no one but root.
chmod 0644 "$tmp"
mv "$tmp" "$out"
ls -ls "$out"
