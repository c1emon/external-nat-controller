#!/bin/bash
# Run once per size in the OPNsense fixture, with filter b4 and sentinel in place.
set -euo pipefail
source ./op.sh
n=$1
case "$n" in 1|16|64|256) ;; *) exit 1 ;; esac
prefix="b${n}x"
snapshot() {
    lab_api both d_nat/search_rule POST '{"current":1,"rowCount":-1}' |
        jq -ce --arg p "$prefix" '.rows |= map(select(.is_automatic != true)) |
          select((.total|tonumber)==(.rows|length))|[.rows[]|select(.descr|startswith($p))|[.descr,.uuid]]|sort'
}
[[ $(snapshot) == '[]' ]]
expected=$(mktemp /run/extnat/check.XXXXXX)
start=$(millis)
for ((i=1; i<=n; ++i)); do
    name=$prefix$i
    op_map "$name" tcp "$((18000+i))" "$v4" 203.0.113.1 b4 >/dev/null
    jq -nc --arg name "$name" --rawfile id "/run/extnat/d_nat-$name" '[$name,($id|rtrimstr("\n"))]' >>"$expected"
done
saved=$(millis)
op_apply
applied=$(millis)
actual=$(snapshot)
listed=$(millis)
[[ $actual == "$(jq -sc 'sort' "$expected")" ]]
echo "n=$n save=$((saved-start)) apply=$((applied-saved)) list=$((listed-applied)) ms"
probe 203.0.113.1 18001
probe 203.0.113.1 "$((18000+n))"
begin=$(millis)
for ((i=1; i<=n; ++i)); do
    recorded "$prefix$i" both d_nat del_rule | jq -e '.result=="deleted" or .result=="ok"' >/dev/null
done
deleted=$(millis)
op_apply
removed=$(millis)
[[ $(snapshot) == '[]' ]]
echo "n=$n delete=$((deleted-begin)) apply=$((removed-deleted)) ms"
probe 203.0.113.1 18001 &
probe 203.0.113.1 "$((18000+n))" &
wait
