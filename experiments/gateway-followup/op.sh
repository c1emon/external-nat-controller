#!/bin/bash
# OPNsense guest only, source after trust.sh.
source ./lab.sh
test -s /run/extnat/lab.crt
op_filter() {
    local name=$1 proto=$2 dst=$3
    remember "$name" both filter "$(filter_rule "$name" "${proto^^}" "$dst" | jq -c --arg t "$name" '.rule.tagged=$t')"
}
# Destination: wanip (Native) or a specific address (Exact).
op_map() {
    local name=$1 proto=$2 port=$3 dst=$4 addr=$5 tag=$6
    remember "$name" both d_nat "$(dnat "$name" "$proto" "$port" "$dst" | jq -c --arg a "$addr" --arg t "$tag" '.rule.destination.network=$a | .rule.tag=$t')"
}
op_list() {
    lab_api both d_nat/search_rule POST '{"current":1,"rowCount":-1}' |
      jq -c '{total,rows:(.rows|length),sample:[.rows[:3][]|{descr,port:.["destination.port"],dst:.["destination.network"],target}]}'
}
op_remove() {
    local name kind=${2:-d_nat} result
    name=$1
    recorded "$name" both "$kind" get_rule | jq -e --arg n "$name" '(.rule.descr // .rule.description)==$n' >/dev/null || return 1
    result=$(recorded "$name" both "$kind" del_rule) || return 1
    jq -ec 'select(.result=="deleted" or .result=="ok")|{result}' <<< "$result"
}
op_apply() {
    lab_api both d_nat/apply POST | jq -ec 'select((.status|rtrimstr("\n")|rtrimstr("\n"))=="OK")|{status}'
}
