#!/bin/bash
# Fresh TCP per destination. Verify the return path separately on OPNsense.
set -euo pipefail
source ./lab.sh
case "$1" in 70|71) ;; *) exit 1 ;; esac
for family in 4 6; do
    [[ ${2:-both} == both || ${2:-both} == "$family" ]] || continue
    prefix=203.0.113.
    if [[ $family == 6 ]]; then prefix=2001:db8:90::; fi
    path=$(ip -n wan "-$family" route get "$prefix$1")
    grep -qw ppp0 <<<"$path"
    for p in 18443 19443 20443 21443; do
        probe "$prefix$1" "$p" tcp "${prefix}2" &
    done
done
wait
