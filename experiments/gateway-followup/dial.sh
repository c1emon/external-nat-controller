#!/bin/bash
# Access concentrator for the detached WAN. Run in the Debian VM only.
set -euo pipefail
source ./lab.sh
dir=/run/extnat/ppp
mkdir -p "$dir"
cd "$dir"
case "${1:-}" in
  70|71)
    test ! -e ac.pid
    test ! -e "phase$1"
    if [[ $1 == 70 ]]; then
      # The Ethernet segment has no IP service. Only PPP carries upstream traffic.
      ip -n wan route del 198.51.100.0/24 via 203.0.113.1
      ip -n wan -6 route del fd12:3456::/64 via 2001:db8:2::1
      ip -n wan addr del 203.0.113.2/24 dev eth0
      ip -n wan addr del 203.0.113.3/24 dev eth0
      ip -n wan -6 addr del 2001:db8:2::2/64 dev eth0
      ip -n wan -6 addr del 2001:db8:2::3/64 dev eth0
    else
      test -f phase70
    fi
    cat >ppp.conf <<'EOF'
noauth
nobsdcomp
nodeflate
noccp
mtu 1492
mru 1492
+ipv6
ipv6 ::2,::1
EOF
    ip netns exec wan pppoe-server -F -I eth0 -L 203.0.113.2 -R "203.0.113.$1" \
      -N 1 -O "$PWD/ppp.conf" </dev/null >"ac$1.log" 2>&1 &
    echo $! >ac.pid
    sleep .5
    test "$(cat "/proc/$(cat ac.pid)/comm")" = pppoe-server
    touch "phase$1"
    ;;
  down)
    for item in ra:radvd kea:kea-dhcp6 ac:pppoe-server; do
        file="${item%:*}.pid"
        if [[ ! -f $file ]]; then
            # A terminated daemon may already have removed its pidfile.
            for proc in $(ip netns pids wan); do
                test "$(cat "/proc/$proc/comm")" != "${item#*:}"
            done
            continue
        fi
        pid=$(cat "$file")
        [[ $pid =~ ^[0-9]+$ ]]
        test "$(cat "/proc/$pid/comm")" = "${item#*:}"
        test "$(ip netns identify "$pid")" = wan
        kill -TERM "$pid"
        rm -f -- "$file"
    done
    for _ in {1..30}; do
        if ! ip -n wan link show ppp0 >/dev/null 2>&1; then exit 0; fi
        sleep 1
    done
    echo "PPP still present" >&2
    exit 1
    ;;
  *) exit 1 ;;
esac
