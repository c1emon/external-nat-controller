#!/bin/bash
# Only run in the disposable Debian guest after detaching its uplink.
set -eu
cd /root/lab
test "$(ls /sys/class/net)" = lo
test -z "$(ip -n box route show default)"
test -z "$(ip -n box -6 route show default)"
test -c /dev/kvm
test -s nano.img
test -s lab.iso
args=()
i=0
for ns in wan client router; do
    args+=(-netdev "tap,id=$ns,ifname=tap-$ns,script=no,downscript=no")
    args+=(-device "virtio-net-pci,netdev=$ns,mac=52:54:00:00:77:0$i")
    i=$((i+1))
done
ip netns exec box qemu-system-x86_64 -enable-kvm -cpu host -m 2560 -smp 2 \
    -display none -daemonize -pidfile qemu.pid -boot c \
    -drive file=nano.img,format=raw,if=virtio -cdrom lab.iso \
    -chardev socket,id=console,path=/root/lab/serial,logfile=/root/lab/boot.log,server=on,wait=off \
    -serial chardev:console "${args[@]}"
