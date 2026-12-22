#!/bin/sh
# Boots cloud image $IMAGE as VM $NAME and forwards $PORTS to it. cloud-init runs guest/setup.sh on the first boot.
set -eu
base=/images/$(basename "$IMAGE")
(
  flock 9
  [ ! -f "$base" ] || exit 0
  echo "downloading $IMAGE"
  # Mirrors drop connections partway: continue where it stopped.
  tries=0
  until curl -fsSL -C - -o "$base.part" "$IMAGE"; do
    tries=$((tries + 1)); [ $tries -lt 10 ] || exit 1
    sleep 2
  done
  mv "$base.part" "$base"
) 9>"$base.lock"

mkdir -p /vm
if [ ! -f /vm/seed.iso ]; then
  qemu-img create -q -f qcow2 -b "$base" -F qcow2 /vm/disk.qcow2 "$DISK"
  mkdir -p /tmp/seed
  cp -r /guest/. /tmp/seed
  printf 'instance-id: %s\nlocal-hostname: %s\n' "$NAME" "$NAME" > /tmp/seed/meta-data
  cat > /tmp/seed/user-data <<EOF
#cloud-config
ssh_pwauth: true
users:
  - name: dev
    plain_text_passwd: dev
    lock_passwd: false
    shell: /bin/sh
    sudo: ALL=(ALL) NOPASSWD:ALL
runcmd:
  - mkdir -p /mnt/seed && mount -o ro /dev/sr0 /mnt/seed
  # Not straight to the console: the login prompt hangs it up partway. A failed setup powers off, which ends the container.
  - sh /mnt/seed/setup.sh $NAME >/var/log/demo-setup.log 2>&1 && umount /mnt/seed && echo demo-ready >/dev/ttyS0 || { tail -n 40 /var/log/demo-setup.log >/dev/ttyS0; poweroff; }
EOF
  xorriso -as mkisofs -quiet -V cidata -J -r -o /vm/seed.iso /tmp/seed
fi

fwd=
for p in ${PORTS:-22}; do fwd="$fwd,hostfwd=tcp::$p-:$p"; done
# cache=unsafe skips flushes, which only matters if this machine loses power.
exec qemu-system-x86_64 -accel kvm -cpu "host,model-id=$CPU" -smp "$SMP" -m "$MEM" -display none \
  -drive file=/vm/disk.qcow2,if=virtio,cache=unsafe,discard=unmap \
  -drive file=/vm/seed.iso,media=cdrom,readonly=on \
  -nic "user,model=virtio-net-pci$fwd" -device virtio-rng-pci \
  -chardev stdio,id=con,signal=off,logfile=/vm/console.log,logappend=on -serial chardev:con
