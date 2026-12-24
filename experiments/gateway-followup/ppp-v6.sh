#!/bin/bash
# Start after IPCP and IPv6CP. Bind DHCPv6 and RA to ppp0, never to eth0.
set -euo pipefail
source ./lab.sh
cd /run/extnat/ppp
case "${1:-}" in 70|71) n=$1 ;; *) exit 1 ;; esac
test -e "phase$n"
test -f ac.pid
test ! -e kea.pid
test ! -e ra.pid
ip -n wan -4 -o addr show dev ppp0 | grep -F "peer 203.0.113.$n/"
ip -n wan -6 -o addr show dev ppp0 | grep -F 'fe80::2 peer fe80::1/128'
# Kea sees the Linux point-to-point peer as its own bind address. Retain the
# negotiated local address with a link route, without the peer attribute.
ip -n wan -6 addr del fe80::2 peer fe80::1/128 dev ppp0
ip -n wan -6 addr add fe80::2/64 dev ppp0 nodad
ip -n wan -6 addr add 2001:db8:90::2/64 dev ppp0 nodad
ip -n wan -6 route add fd12:3456::/64 dev ppp0
ip -n wan route add 198.51.100.0/24 dev ppp0
conf="/etc/kea/ppplab$n"
test ! -e "$conf"
install -d -m755 "$conf"
cat >v6.json <<EOF
{"Dhcp6":{
  "interfaces-config":{"interfaces":["ppp0"]},
  "lease-database":{"type":"memfile","persist":false},
  "preferred-lifetime":600,"valid-lifetime":1200,
  "subnet6":[{"id":$n,"interface":"ppp0","subnet":"2001:db8:90::/64",
    "pools":[{"pool":"2001:db8:90::$n/128"}],
    "pd-pools":[{"prefix":"2001:db8:${n}00::","prefix-len":48,"delegated-len":56}]}]
}}
EOF
install -m644 v6.json "$conf/kea-dhcp6.conf"
export KEA_LOCKFILE_DIR=/run/lock/kea
ip netns exec wan runuser -u _kea -- kea-dhcp6 -t "$conf/kea-dhcp6.conf" >"check$n.log" 2>&1
ip netns exec wan setpriv --reuid _kea --regid _kea --init-groups \
   --inh-caps=+net_bind_service --ambient-caps=+net_bind_service \
   kea-dhcp6 -c "$conf/kea-dhcp6.conf" >"kea$n.log" 2>&1 </dev/null &
echo $! >kea.pid
cat >ra.conf <<'EOF'
interface ppp0 {
  AdvSendAdvert on;
  AdvManagedFlag on;
  AdvOtherConfigFlag on;
  MinRtrAdvInterval 3;
  MaxRtrAdvInterval 6;
};
EOF
ip netns exec wan radvd -n -C "$PWD/ra.conf" -p "$PWD/ra.pid" >"ra$n.log" 2>&1 </dev/null &
sleep 1
test "$(cat "/proc/$(cat kea.pid)/comm")" = kea-dhcp6
test "$(cat "/proc/$(cat ra.pid)/comm")" = radvd
ip netns exec wan ss -uln | grep -F '[ff02::1:2]%ppp0:547'
