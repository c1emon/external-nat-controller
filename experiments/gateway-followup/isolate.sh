#!/bin/bash
# Build the test networks in the fresh, detached Debian VM.
set -euo pipefail
umask 077
cd /root/lab
test "$(ls /sys/class/net)" = lo
test -z "$(ip -4 route show default)"
test -z "$(ip -6 route show default)"
test ! -e /run/extnat
test -c /dev/kvm
test "$(grep -c '2001:db8:4:' topology.sh)" = 5
# Reuse the common topology and substitute a ULA for backend D.
sed -i 's/2001:db8:4:/fd12:3456:/g' topology.sh
case "${1:-both}" in
  both)
    sed -i 's/2001:db8:4:/fd12:3456:/g' openwrt-prepare.sh
    sed -i 's/"network.interface.wan":\["status"\]/&,"network.interface.wan6":["status"]/' openwrt-prepare.sh
    ;;
  pppoe)
    test -s pppoe.php
    test "$(grep -c '^[$]cfg->save(' bootstrap.php)" = 1
    test "$(grep -c '^cp bootstrap.php /run/extnat/media/' prepare.sh)" = 1
    sed -i '/^[$]cfg->save(/i require "/mnt/pppoe.php";' bootstrap.php
    sed -i 's@^cp bootstrap.php /run/extnat/media/@cp bootstrap.php pppoe.php /run/extnat/media/@' prepare.sh
    ;;
  *) exit 1 ;;
esac
sed -i 's/page-firewall-nat-portforward-edit,page-filter-api/page-firewall-nat-portforward-edit,page-filter-api,page-status-interfaces/' bootstrap.php
bash prepare.sh
ip -n wan -6 addr add 2001:db8:2::3/64 dev eth0 nodad
ip netns exec box sysctl -qw net.ipv6.conf.all.accept_ra=0
for dev in br-client br-wan br-router; do
    ip netns exec box sysctl -qw "net.ipv6.conf.$dev.accept_ra=0"
done
test -z "$(ip -n box route show default)"
test -z "$(ip -n box -6 route show default)"
ip -n wan route add 198.51.100.0/24 via 203.0.113.1
ip -n wan -6 route show fd12:3456::/64
test "$(ip -n wan -6 route show fd12:3456::/64 |wc -l)" = 1
test "$(ls /sys/class/net)" = lo
