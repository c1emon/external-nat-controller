#!/bin/bash
# OpenWrt, serial ubus requests in one session. Independent reads after apply.
set -euo pipefail
source ./ow.sh
n=$1
case "$n" in 1|16|64|256) ;; *) exit 1 ;; esac
prefix="mv_b${n}x"
snapshot() { cfg | jq -ec --arg p "$prefix" '[.lab[]|select(startswith($p))]|sort'; }
[[ $(snapshot) == '[]' ]]
expected=$(jq -cn --arg p "$prefix" --argjson n "$n" '[range(1;$n+1)|$p+tostring]|sort')
start=$(millis)
for ((i=1; i<=n; ++i)); do
    ow_map "$prefix$i" tcp "$((18000+i))" "$v4" 203.0.113.1 >/dev/null
done
saved=$(millis)
rpc uci apply '{"rollback":false}'
applied=$(millis)
sleep 2
login
before=$(millis)
actual=$(snapshot)
listed=$(millis)
[[ $actual == "$expected" ]]
echo "n=$n save=$((saved-start)) apply=$((applied-saved)) list=$((listed-before)) ms"
active | jq --arg p "$prefix" '[.[]|select(contains($p))]|length' || echo "running read failed"
probe 203.0.113.1 18001
probe 203.0.113.1 "$((18000+n))"
begin=$(millis)
for ((i=1; i<=n; ++i)); do drop "$prefix$i" >/dev/null; done
deleted=$(millis)
rpc uci apply '{"rollback":false}'
removed=$(millis)
sleep 2
login
[[ $(snapshot) == '[]' ]]
echo "n=$n delete=$((deleted-begin)) apply=$((removed-deleted)) ms"
probe 203.0.113.1 18001 &
probe 203.0.113.1 "$((18000+n))" &
wait
