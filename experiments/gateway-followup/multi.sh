#!/bin/bash
# The two fixtures already have an alias .11 / ::11. Exact DNAT only.
set -euo pipefail
source ./lab.sh
vendor=$1
stage=$2
case "$vendor" in
 op) source ./op.sh ;;
 ow) source ./ow.sh ;;
 *) exit 1 ;;
esac
case "$stage" in
 add|corner|diagonal|remove|check) ;;
 *) exit 1 ;;
esac
for f in 4 6; do
    if [[ $f == 4 ]]; then ip=203.0.113.; dst=$v4; else ip=2001:db8:2::; dst=$v6; fi
    for addr in 1 11; do
        for port in 8443 9443; do
            for proto in tcp udp; do
                name="m${f}a${addr}p$port${proto:0:1}"
                case "$stage:$addr:$port" in
                    add:*)
                        if [[ $vendor == op ]]; then
                            op_map "$name" "$proto" "$port" "$dst" "$ip$addr" "f$f${proto:0:1}"
                        else
                            ow_map "mv_$name" "$proto" "$port" "$dst" "$ip$addr"
                        fi
                        ;;
                    corner:11:9443|diagonal:1:8443|remove:1:9443|remove:11:8443)
                        if [[ $vendor == op ]]; then op_remove "$name"; else drop "mv_$name"; fi ;;
                esac
            done
        done
    done
done
if [[ $stage != check ]]; then
    if [[ $vendor == op ]]; then op_apply; else apply; fi
fi
matrix 203.0.113.1 203.0.113.11 2001:db8:2::1 2001:db8:2::11 | sort
