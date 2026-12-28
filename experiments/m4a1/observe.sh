#!/bin/bash
# Run inside lab-host. Print the verified PF labels for comparison between stages.
# Never advance the controller automatically.
set -euo pipefail
[[ $(hostname -s) == lab-host && $# == 3 ]]
case $1 in
    fixed) target=10.50.0.10 ;;
    lb) target=10.92.0.40 ;;
    *) exit 2 ;;
esac
case $2 in
    pair) protocols=(tcp udp) ;;
    tcp|udp) protocols=("$2") ;;
    empty) protocols=() ;;
    *) exit 2 ;;
esac
console=/srv/lab/m4a1-gw/pf-console
before=$("$console" rules)
if [[ $2 == empty ]]; then
    [[ -z $before ]]
    report=$("$console" empty)
    [[ $report == '{"emptyVerified":true,"anchorRisk":false}' ]]
else
    [[ $(wc -l <<<"$before") -eq $((2 * ${#protocols[@]})) ]]
    previous=
    for proto in "${protocols[@]}"; do
        tag=$(awk -v p="$proto" '$1 == "rdr" && $6 == p {print $15}' <<<"$before")
        [[ $tag =~ ^enat_[0-9a-f]{16}$ && $tag != "$previous" ]]
        previous=$tag
        flags=
        if [[ $proto == tcp ]]; then flags=" flags S/SA"; fi
        grep -Fx "rdr on vtnet1 inet proto $proto from any to 10.40.0.2 port = 56301 tag $tag -> $target port 56301" <<<"$before"
        grep -Fx "pass in quick on vtnet1 inet proto $proto from any to $target port = 56301$flags keep state label \"$tag\" tagged $tag" <<<"$before"
    done
fi
probes=$(ip netns exec en4wan /srv/lab/m4a1-wan/wan "$@")
sleep 1
if [[ $1 == fixed ]]; then
    receipts=$("$console" receipts)
else
    receipts=$(incus exec m4k3s --project m4a1 -- kubectl -n lb-test logs dual-a --tail=50 </dev/null)
fi
[[ $(wc -l <<<"$probes") -eq 4 ]]
while read -r protocol port marker _ result; do
    if [[ $1 == lb ]]; then protocol="${protocol}4"; fi
    expected=0
    if [[ $result == echo-ok ]]; then expected=1; fi
    # A full marker on another protocol or family also fails a negative probe.
    count=$(awk -v p="$protocol" -v m="$marker" '$2 == m {n++; if ($1 != p || NF != 2) bad=1} END {print bad ? -1 : n+0}' <<<"$receipts")
    printf '%s %s %s %s backend=%s\n' "$protocol" "$port" "$marker" "$result" "$count"
    [[ $count == "$expected" ]] || exit 1
done <<<"$probes"
after=$("$console" rules)
[[ $after == "$before" ]]
