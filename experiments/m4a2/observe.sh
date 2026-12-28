#!/bin/bash
# On lab-host only. Compare the complete anchor before/after each stage,
# including phases where the direct VIP must be unreachable from the WAN.
set -euo pipefail
[[ $(hostname -s) == lab-host && ( $# == 3 || ( $# == 4 && $4 == direct ) ) ]]
case $1 in
    fixed) vip6=fd92::40 ;;
    lb) vip6=fd88:92::40 ;;
    *) exit 2 ;;
esac
if [[ $# == 4 ]]; then
    # Direct denial is meaningful only if both paths actually lead to the WAN.
    [[ $(ip -n en6wan route get 10.92.0.40) == *" via 10.40.0.2 dev wan0 src 10.40.0.1 "* ]]
    [[ $(ip -n en6wan -6 route get "$vip6") == *" via fd40::2 dev wan0 src fd40::1 "* ]]
fi
case $2 in
    all) entries=(tcp4 udp4 tcp6 udp6) ;;
    no6udp) entries=(tcp4 udp4 tcp6) ;;
    v4) entries=(tcp4 udp4) ;;
    v6) entries=(tcp6 udp6) ;;
    empty) entries=() ;;
    *) exit 2 ;;
esac
console=/srv/lab/m4a2-gw/pf-console
before=$("$console" rules)
if [[ $2 == empty ]]; then
    [[ -z $before ]]
    report=$("$console" empty)
    [[ $report == '{"emptyVerified":true,"anchorRisk":false}' ]]
else
    [[ $(wc -l <<<"$before") -eq $((2 * ${#entries[@]})) ]]
    tags=" "
    for entry in "${entries[@]}"; do
        family=inet wan=10.40.0.2 vip=10.92.0.40
        if [[ $entry == *6 ]]; then family=inet6 wan=fd40::2 vip=$vip6; fi
        proto=${entry%?}
        tag=$(awk -v f="$family" -v p="$proto" '$1 == "rdr" && $4 == f && $6 == p {print $15}' <<<"$before")
        [[ $tag =~ ^enat_[0-9a-f]{16}$ && $tags != *" $tag "* ]]
        tags+="$tag "
        flags=
        if [[ $proto == tcp ]]; then flags=" flags S/SA"; fi
        grep -Fxq "rdr on vtnet1 $family proto $proto from any to $wan port = 56301 tag $tag -> $vip port 56301" <<<"$before"
        grep -Fxq "pass in quick on vtnet1 $family proto $proto from any to $vip port = 56301$flags keep state label \"$tag\" tagged $tag" <<<"$before"
        echo "$entry $tag"
    done
fi
probes=$(ip netns exec en6wan /srv/lab/m4a2-wan/wan "$@")
sleep 1
if [[ $1 == fixed ]]; then
    receipts=$("$console" receipts)
else
    receipts=$(incus exec m6k3s --project m4a2 -- kubectl -n lb-test logs dual-a --tail=80 </dev/null)
fi
[[ $(wc -l <<<"$probes") -eq $((8 + 4 * ($# - 3))) ]]
while read -r protocol port marker kind open; do
    expected=0
    if [[ $open == true ]]; then expected=1; fi
    # Count a marker under any family/protocol. A misdelivered request fails
    # even when the original client never saw a reply.
    count=$(awk -v p="$protocol" -v m="$marker" '$2 == m {n++; if ($1 != p || NF != 2) bad=1} END {print bad ? -1 : n+0}' <<<"$receipts")
    printf '%s %s %s open=%s received=%s\n' "$kind" "$protocol" "$port" "$open" "$count"
    [[ $count == "$expected" ]] || exit 1
done <<<"$probes"
after=$("$console" rules)
[[ $after == "$before" ]]
