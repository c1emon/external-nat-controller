#!/bin/bash
# Disposable Debian VM only. No veth connects to the initial namespace.
set -eu
cd /root/lab
test "$(ls /sys/class/net)" = lo
test -x ./echoctl
test -z "$(ip netns list)"
for ns in box wan client router vip; do
    ip netns add "$ns"
    ip -n "$ns" link set lo up
done
link_pair() {
    ip -n "$1" link add "$2" type veth peer name "$4" netns "$3"
    ip -n "$1" link set "$2" up
    ip -n "$3" link set "$4" up
}
for ns in wan client router; do
    link_pair box "v-$ns" "$ns" eth0
    ip -n box link add "br-$ns" type bridge
    ip -n box tuntap add dev "tap-$ns" mode tap
    for dev in "tap-$ns" "v-$ns"; do
        ip -n box link set "$dev" master "br-$ns" up
    done
    ip -n box link set "br-$ns" up
done
link_pair router eth1 vip eth0
address() {
    ip -n "$1" addr add "$3/24" dev "$2"
    ip -n "$1" -6 addr add "$4/64" dev "$2" nodad
}
# MiniUPnPd rejects RFC 5737 WAN addresses. This segment is inside box only.
address wan eth0 11.0.0.2 2001:db8:2::2
ip -n wan addr add 11.0.0.3/24 dev eth0
address client eth0 192.0.2.2 2001:db8:1::2
address router eth0 10.77.3.2 2001:db8:3::2
address router eth1 198.51.100.1 2001:db8:4::1
address vip eth0 198.51.100.10 2001:db8:4::10
ip -n vip addr add 198.51.100.11/24 dev eth0
ip -n vip addr add 198.51.100.12/24 dev eth0
ip -n wan -6 route add 2001:db8:4::/64 via 2001:db8:2::1
ip -n router route add default via 10.77.3.1
ip -n router -6 route add default via 2001:db8:3::1
ip netns exec router sysctl -qw net.ipv4.ip_forward=1 net.ipv6.conf.all.forwarding=1
ip -n vip route add default via 198.51.100.1
ip -n vip -6 route add default via 2001:db8:4::1
ip netns exec vip ./echoctl serve 198.51.100.10 198.51.100.11 198.51.100.12 2001:db8:4::10 >echo.log 2>&1 </dev/null &
