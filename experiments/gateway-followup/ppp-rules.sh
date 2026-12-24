#!/bin/bash
# Only for a fresh, detached lab. Never adopt an existing rule by name.
set -euo pipefail
source ./iface.sh
phase=$1
case "$phase" in
  first|rebuilt)
    lease=70
    if [[ $phase == rebuilt ]]; then lease=71; fi
    overview interfaces_info/1 | jq -e --arg n "$lease" '
       [.rows[] | select(.identifier=="wan" and .device=="pppoe0" and .status=="up")] | select(length==1) | .[0] |
       any(.ipv4[]?;(.ipaddr|split("/")[0])==("203.0.113."+$n)) and
       any(.ipv6[]?;(.ipaddr|split("/")[0])==("2001:db8:90::"+$n))' >/dev/null
    ;;
  removed|final) ;;
  *) exit 1 ;;
esac
for family in 4 6; do
  if [[ $family == 4 ]]; then
     prefix=203.0.113.
     dst=$v4
  else
     prefix=2001:db8:90::
     dst=$v6
  fi
  for proto in tcp udp; do
    id="$family${proto:0:1}"
    case "$phase" in
      first)
        op_filter "pf$id" "$proto" "$dst"
        op_map "native$id" "$proto" 15443 "$dst" wanip "pf$id"
        op_map "old$id" "$proto" 16443 "$dst" "${prefix}70" "pf$id"
        ;;
      removed) op_remove "old$id" ;;
      rebuilt) op_map "new$id" "$proto" 16443 "$dst" "${prefix}71" "pf$id" ;;
      final)
        op_remove "new$id"
        op_remove "native$id"
        op_remove "pf$id" filter
        ;;
    esac
  done
done
op_apply
op_list
