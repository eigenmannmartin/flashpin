#!/usr/bin/env bash
# Each Quobyte device gets its own sparse ext4 image: data devices refuse new
# files unless their filesystem has ~20G free, which a shared disk rarely has.
set -euo pipefail
dir=/var/lib/docker/quobyte

for dev in meta0 ssd0 hdd0; do
  mountpoint -q "$dir/$dev" && continue
  sudo mkdir -p "$dir/$dev"
  if [ ! -f "$dir/$dev.img" ]; then
    sudo truncate -s 50G "$dir/$dev.img"
    sudo mkfs.ext4 -q "$dir/$dev.img"
  fi
  sudo mount -o loop "$dir/$dev.img" "$dir/$dev"
done
