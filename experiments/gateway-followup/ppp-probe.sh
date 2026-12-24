#!/bin/bash
# Compare new connections across the two PPPoE leases. Never send via eth0.
set -euo pipefail
source ./lab.sh
phase=$1
case "$phase" in
  before|first|second|removed|rebuilt|final) ;;
  *) exit 1 ;;
esac
test "$(ip -n wan -o link show ppp0 | wc -l)" -eq 1
for family in 4 6; do
  if [[ $family == 4 ]]; then
    prefix=203.0.113.
    expected=A
  else
    prefix=2001:db8:90::
    expected=D
  fi
  for n in 70 71; do
    [[ $n != 71 || ( $phase != first && $phase != before ) ]] || continue
    path=$(ip -n wan "-$family" route get "$prefix$n")
    grep -qw ppp0 <<<"$path"
    for port in 15443 16443; do
      want=none
      case "$phase:$n:$port" in
        first:70:*|second:70:16443|second:71:15443|removed:71:15443|rebuilt:71:*) want=$expected ;;
      esac
      for proto in tcp udp; do
        (
          line=$(probe "$prefix$n" "$port" "$proto" "${prefix}2")
          got=$(awk '{print $5}' <<<"$line")
          if [[ $got == none && $line != *"i/o timeout"* && $line != *"connection refused"* ]]; then
            echo "$line" >&2
            exit 1
          fi
          echo "$family $n $port $proto $got (expected $want)"
          test "$got" = "$want"
        ) &
        pids+=("$!")
      done
    done
  done
done
rc=0
for pid in "${pids[@]}"; do wait "$pid" || rc=1; done
exit "$rc"
