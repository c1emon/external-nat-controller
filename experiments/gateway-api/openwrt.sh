#!/bin/bash
# Disposable offline Debian VM only, after the isolated topology is up.
set -eo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -d /run/extnat
test -e /run/netns/client
umask 077
r=/run/extnat
post() { ip netns exec client curl -q --noproxy '*' -sSf --max-time 12 --cacert "$r/ow.crt" --resolve ow.lab:443:192.0.2.1 -H 'Content-Type: application/json' --data-binary @- https://ow.lab/ubus; }
login() {
 jq -nc --rawfile p "$r/ow.pass" '{jsonrpc:"2.0",id:1,method:"call",params:["00000000000000000000000000000000","session","login",{username:"natlab",password:($p|rtrimstr("\n")),timeout:1800}]}' | post | jq -er '.result[1].ubus_rpc_session | strings | select(length==32)' > "$r/ow.sid"
}
rpc() {
 local obj=$1 meth=$2 data=${3:-}
 [[ -n $data ]] || data='{}'
 jq -nc --rawfile s "$r/ow.sid" --arg o "$obj" --arg m "$meth" --argjson d "$data" '{jsonrpc:"2.0",id:2,method:"call",params:[($s|rtrimstr("\n")),$o,$m,$d]}' | post | jq -ce 'if .result[0]==0 then (.result[1]//{}) else error("RPC code "+((.result[0]//.error.code)|tostring)) end'
}
cfg() { rpc uci get '{"config":"firewall"}' | jq -c '.values|{total:length,lab:[keys[]|select(startswith("mv_"))]}'; }
active() { rpc file exec '{"command":"/usr/sbin/nft","params":["--terse","--json","list","ruleset"]}' | jq -ec 'select(.code==0)|.stdout|fromjson|[.nftables[].rule|select(.comment? | tostring | contains("mv_"))]|map(.comment)'; }
add() { local t=$1 n=$2 vals=$3; rpc uci add "$(jq -nc --arg t "$t" --arg n "$n" --argjson v "$vals" '{config:"firewall",type:$t,name:$n,values:($v+{name:$n})}')"; }
change() { rpc uci set "$(jq -nc --arg n "$1" --argjson v "$2" '{config:"firewall",section:$n,values:$v}')"; }
drop() {
  [[ $1 = mv_* ]] || return 1
  rpc uci delete "$(jq -nc --arg n "$1" '{config:"firewall",section:$n}')"
}
apply() { rpc uci apply '{"rollback":false}'; sleep 2; }
maprule() {
  local addr dest
  case "$2" in
    ipv4) addr=203.0.113.1; dest=198.51.100.10 ;;
    ipv6) addr=2001:db8:2::1; dest=2001:db8:4::10 ;;
    *) return 1 ;;
  esac
  add redirect "$1" "$(jq -nc --arg a "$addr" --arg d "$dest" --arg p "$3" \
    --arg f "$2" --arg e "${4:-8443}" \
    '{family:$f,src:"wan",dest:"lan",target:"DNAT",src_dip:$a,dest_ip:$d,
      src_dport:$e,dest_port:"443",proto:$p,reflection:"0"}')"
}
