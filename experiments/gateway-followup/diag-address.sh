#!/bin/bash
# Source lab has no uplink. Require the console of our newly bootstrapped guest.
set -euo pipefail
source ./lab.sh
test -s /run/extnat/lab.crt
test -S serial
test ! -e /run/extnat/diag-ra.conf
tail -c200 boot.log | grep -F 'root@OPNsense' >/dev/null
ip -n wan -6 addr add 2001:db8:22::2/64 dev eth0 nodad
ip -n wan -6 addr add 2001:db8:2::13/64 dev eth0 nodad
serial_send 'sysctl net.inet6.ip6.use_tempaddr=1; ifconfig vtnet0 inet6 accept_rtadv'
serial_send 'ifconfig vtnet0 inet6 fd77::1 prefixlen 64 alias; ifconfig vtnet0 inet6 2001:db8:2::12 prefixlen 64 pltime 0 vltime 900 alias'
cat >/run/extnat/diag-ra.conf <<'EOF'
interface eth0 {
  AdvSendAdvert on;
  MinRtrAdvInterval 3;
  MaxRtrAdvInterval 6;
  prefix 2001:db8:22::/64 {
    AdvOnLink on;
    AdvAutonomous on;
    AdvPreferredLifetime 600;
    AdvValidLifetime 1200;
  };
};
EOF
ip netns exec wan radvd -n -C /run/extnat/diag-ra.conf -p /run/extnat/diag-ra.pid \
  >/run/extnat/diag-ra.log 2>&1 </dev/null &
sleep 7
serial_send 'ifconfig -L vtnet0 | grep inet6'
sleep 1
tail -c1200 boot.log | tr -d '\r' |grep 'inet6 ' |tail -8
