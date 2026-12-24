#!/bin/bash
# OpenWrt lab only.
source ./lab.sh
source ./openwrt.sh
ow_map() {
  local name=$1 proto=$2 port=$3 dst=$4 addr=$5 family=ipv4
  [[ $dst != *:* ]] || family=ipv6
  add redirect "$name" "$(jq -nc --arg a "$addr" --arg d "$dst" --arg p "$proto" \
    --arg f "$family" --arg e "$port" \
    '{family:$f,src:"wan",dest:"lan",target:"DNAT",dest_ip:$d,
      src_dport:$e,dest_port:"443",proto:$p,reflection:"0"} + (if $a=="" then {} else {src_dip:$a} end)')"
}
ow_addr() {
  rpc "network.interface.${1:-wan}" status | jq -c '{up,proto,device,l3_device,
     v4:."ipv4-address",v6:."ipv6-address",pd:[."ipv6-prefix"[]?|{address,mask}]}'
}
