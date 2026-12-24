#!/bin/bash
# Optional offline DHCPv4, IPv6 RA, IA_NA + IA_PD and PPPoE for the test WAN.
set -euo pipefail
source ./lab.sh
test ! -e /run/extnat/isp
mkdir /run/extnat/isp
cd /run/extnat/isp
cat >ra.conf <<'EOF'
interface eth0 {
  AdvSendAdvert on;
  MinRtrAdvInterval 3;
  MaxRtrAdvInterval 6;
  AdvManagedFlag on;
  AdvOtherConfigFlag on;
  prefix 2001:db8:2::/64 {
    AdvOnLink on;
    AdvAutonomous on;
    AdvPreferredLifetime 600;
    AdvValidLifetime 1200;
  };
};
EOF
cat >v6.json <<'EOF'
{"Dhcp6":{
  "interfaces-config":{"interfaces":["eth0"]},
  "lease-database":{"type":"memfile","persist":false},
  "preferred-lifetime":600,"valid-lifetime":1200,
  "subnet6":[{"id":1,"interface":"eth0","subnet":"2001:db8:2::/64",
      "pools":[{"pool":"2001:db8:2::80 - 2001:db8:2::89"}],
      "pd-pools":[{"prefix":"2001:db8:500::","prefix-len":48,"delegated-len":56}]}]
}}
EOF
cat >ppp.conf <<'EOF'
noauth
nobsdcomp
nodeflate
noccp
mtu 1492
mru 1492
EOF
test ! -e /etc/kea/natlab
install -d -m 755 /etc/kea/natlab
install -m 644 v6.json /etc/kea/natlab/kea-dhcp6.conf
export KEA_LOCKFILE_DIR=/run/lock/kea
ip netns exec wan runuser -u _kea -- kea-dhcp6 -t /etc/kea/natlab/kea-dhcp6.conf >check.log 2>&1
ip netns exec wan setpriv --reuid _kea --regid _kea --init-groups \
   --inh-caps=+net_bind_service --ambient-caps=+net_bind_service \
   kea-dhcp6 -c /etc/kea/natlab/kea-dhcp6.conf >kea.log 2>&1 </dev/null &
echo $! >kea.pid
ip netns exec wan radvd -n -C "$PWD/ra.conf" -p "$PWD/ra.pid" >ra.log 2>&1 </dev/null &
ip netns exec wan dnsmasq --no-daemon --conf-file=/dev/null --port=0 --interface=eth0 \
   --dhcp-range=203.0.113.60,203.0.113.69,255.255.255.0,10m \
   --dhcp-option=option:router,203.0.113.2 --dhcp-leasefile="$PWD/leases" >v4.log 2>&1 </dev/null &
ip netns exec wan pppoe-server -F -I eth0 -L 203.0.113.2 -R 203.0.113.70 \
   -N 1 -O "$PWD/ppp.conf" >ppp.log 2>&1 </dev/null &
sleep 1
ip netns pids wan | xargs -r ps -o comm= -p
