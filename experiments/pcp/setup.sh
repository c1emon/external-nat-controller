#!/bin/sh
# Inside the dedicated nested OPNsense lab only. Replaces its transient rules.
set -eu
test -f /mnt/lab.pf
ifconfig vtnet0 | grep -q "ether 52:54:00:00:77:00" || exit 1
ifconfig vtnet0 inet 11.0.0.1/24 up
ifconfig vtnet1 inet 192.0.2.1/24 up
ifconfig vtnet2 inet 10.77.3.1/24 up
ifconfig vtnet0 inet6 2001:db8:2::1/64
ifconfig vtnet1 inet6 2001:db8:1::1/64
ifconfig vtnet2 inet6 2001:db8:3::1/64
route add -net 198.51.100.0/24 10.77.3.2
route add -inet6 2001:db8:4::/64 2001:db8:3::2
sysctl net.inet.ip.forwarding=1 net.inet6.ip6.forwarding=1
pfctl -nf /mnt/lab.pf
pfctl -f /mnt/lab.pf
