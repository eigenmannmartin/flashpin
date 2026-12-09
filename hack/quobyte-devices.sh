#!/usr/bin/env bash
# Mount one loop-backed filesystem each for Quobyte metadata and data; keeps existing ones.
set -euo pipefail
DEV_ROOT=/var/lib/quobyte/devices
DEV_SIZE="${QUOBYTE_DEVICE_SIZE:-64G}"   # sparse; qmkdev warns below ~10G

# Containers only see the loop devices that existed when they started.
for i in $(seq 0 15); do [[ -e /dev/loop$i ]] || sudo mknod "/dev/loop$i" b 7 "$i"; done
sudo mkdir -p "$DEV_ROOT"
for dev in meta0 data0; do
  img="/var/lib/quobyte/$dev.img"
  if ! sudo test -f "$img"; then
    sudo truncate -s "$DEV_SIZE" "$img"
    sudo mkfs.ext4 -q -F "$img"
  fi
  if ! mountpoint -q "$DEV_ROOT/$dev"; then
    sudo mkdir -p "$DEV_ROOT/$dev"
    sudo mount -o loop "$img" "$DEV_ROOT/$dev"
  fi
done
df -h "$DEV_ROOT"/*
