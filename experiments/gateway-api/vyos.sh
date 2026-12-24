#!/bin/bash
# Disposable offline Debian VM only, after the isolated topology is up.
set -eo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -d /run/extnat
test -e /run/netns/client
umask 077
r=/run/extnat
vyapi() {
  local ep=$1 payload=$2 out rc=0
  case "$ep" in retrieve|configure|config-file) ;; *) return 1;; esac
  out=$(mktemp "$r/vyr.XXXXXX")
  tr -d '\n' <"$r/vyk" | ip netns exec client curl -q -sS --max-time 50 --noproxy '*' \
    --cacert "$r/vyt.crt" --resolve vy.lab:443:192.0.2.1 \
    -F 'key=<-' --form-string "data=$payload" "https://vy.lab/$ep" -o "$out" || rc=$?
  if [[ $rc == 0 ]] && jq -e '.success==true' "$out" >/dev/null; then
    jq -c 'if .data == null or .data == "" then "OK" else .data end' "$out"
  else
    echo "Request failed: $ep" >&2
    rc=1
  fi
  unlink "$out"
  return "$rc"
}
vyread() { vyapi retrieve "$(jq -nc --arg p "$1" '{op:"showConfig",path:($p|split(" "))}')"; }
vysave() { vyapi config-file '{"op":"save"}'; }
vyset() { local ops; ops=$(jq -Rsc 'split("\n")|map(select(length>0)|split(" ")|{op:.[0],path:.[1:]})'); vyapi configure "$ops"; }
vybase() {
  local fam src base
  for fam in ipv4 ipv6; do
    src=203.0.113.3; if [[ $fam = ipv6 ]]; then src=2001:db8:2::3; fi
    base="set firewall $fam forward filter"
    echo "$base default-action drop"
    echo "$base rule 10 action accept"
    echo "$base rule 10 inbound-interface name eth2"
    echo "$base rule 20 action drop"
    echo "$base rule 20 source address $src"
  done
}
vymap() {
  local fam=$1 nat=nat addr=203.0.113.1 dst=198.51.100.10 p n=100 prefix
  if [[ $fam = ipv6 ]]; then nat=nat66; addr=2001:db8:2::1; dst=2001:db8:4::10; fi
  for p in tcp udp; do
    prefix="set $nat destination rule $n"
    echo "$prefix description mv-$fam-$p"
    echo "$prefix inbound-interface name eth0"
    echo "$prefix protocol $p"
    echo "$prefix destination address $addr"
    echo "$prefix destination port 8443"
    echo "$prefix translation address $dst"
    echo "$prefix translation port 443"
    prefix="set firewall $fam forward filter rule $n"
    echo "$prefix action accept"
    echo "$prefix inbound-interface name eth0"
    echo "$prefix protocol $p"
    echo "$prefix destination address $dst"
    echo "$prefix destination port 443"
    echo "$prefix connection-status nat destination"
    n=110
  done
}
