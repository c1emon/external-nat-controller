#!/bin/bash
# Independent M4A.3 observer. Run in lab-host between device/controller checkpoints.
set -euo pipefail
[[ $(hostname -s) == lab-host && $# == 3 && ( $1 == fixed || $1 == lb ) ]]
root=/srv/lab/m4a3-wan
console=/srv/lab/m4a3-gw/pf-console
vip6=3ffe:6e61:7403::40
[[ $(ip -n en6wan route get 10.92.0.40) == *" via 10.40.0.2 dev wan0 src 10.40.0.1 "* ]]
[[ $(ip -n en6wan -6 route get "$vip6") == *" via fd40::2 dev wan0 src fd40::1 "* ]]
case $2 in
    empty) entries=() ;;
    all) entries=(tcp4 udp4 tcp6 udp6) ;;
    v4) entries=(tcp4 udp4) ;;
    wall) entries=(tcp4 udp4 tcp6-fw udp6-fw) ;;
    tcp) entries=(tcp4 udp4 tcp6-fw) ;;
    udp) entries=(tcp4 udp4 udp6-fw) ;;
    direct6) entries=(tcp6-fw udp6-fw) ;;
    *) exit 2 ;;
esac
before=$("$console" rules)
if [[ $2 == empty ]]; then
    [[ -z $before && $("$console" empty) == '{"emptyVerified":true,"anchorRisk":false}' ]]
else
    tags=" "
    lines=0
    for entry in "${entries[@]}"; do
        family=inet wan=10.40.0.2 vip=10.92.0.40
        if [[ $entry == *6* ]]; then family=inet6 wan=fd40::2 vip=$vip6; fi
        proto=${entry:0:3}
        flags=
        if [[ $proto == tcp ]]; then flags=" flags S/SA"; fi
        pass="pass in quick on vtnet1 $family proto $proto from any to $vip port = 56301$flags keep state label"
        if [[ $entry == *-fw ]]; then
            tag=$(awk -F'"' -v p="$pass " '$1 == p {print $2}' <<<"$before")
            [[ $tag =~ ^enat_fw_[0-9a-f]{16}$ ]]
            grep -Fxq "$pass \"$tag\"" <<<"$before"
            ((lines+=1))
        else
            tag=$(awk -v f="$family" -v p="$proto" '$1 == "rdr" && $4 == f && $6 == p {print $15}' <<<"$before")
            [[ $tag =~ ^enat_[0-9a-f]{16}$ ]]
            grep -Fxq "rdr on vtnet1 $family proto $proto from any to $wan port = 56301 tag $tag -> $vip port 56301" <<<"$before"
            grep -Fxq "$pass \"$tag\" tagged $tag" <<<"$before"
            ((lines+=2))
        fi
        [[ $tags != *" $tag "* ]]
        tags+="$tag "
        echo "$entry $tag"
    done
    [[ $(wc -l <<<"$before") -eq $lines ]]
fi
probes=$(ip netns exec en6wan "$root/wan" "$@" m4a3)
[[ $(wc -l <<<"$probes") -eq 8 ]]
sleep 1
if [[ $1 == fixed ]]; then
    receipts=$("$console" receipts)
else
    receipts=$(incus exec m6k3s --project m4a2 -- kubectl -n lb-test logs dual-a --tail=80 </dev/null)
fi
while read -r protocol port marker kind open; do
    expected=0
    if [[ $open == true ]]; then expected=1; fi
    count=$(awk -v p="$protocol" -v m="$marker" '$2 == m {n++; if ($1 != p || NF != 2) bad=1} END {print bad ? -1 : n+0}' <<<"$receipts")
    printf '%s %s %s open=%s received=%s\n' "$kind" "$protocol" "$port" "$open" "$count"
    [[ $count == "$expected" ]]
done <<<"$probes"
after=$("$console" rules)
[[ $after == "$before" ]]
