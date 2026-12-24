#!/bin/bash
# Reversible change. Test session visibility when a delete is rolled back.
set -euo pipefail
source ./ow.sh
observe() {
    cfg | jq -c '[.lab[]|select(.=="mv_rb")]'
    active | jq -c '[.[]|select(contains("mv_rb"))]'
    probe 2001:db8:2::1 13443
}
ow_map mv_rb tcp 13443 "$v6" 2001:db8:2::1
apply
login
observe
drop mv_rb
rpc uci apply '{"rollback":true,"timeout":8}'
sleep 2
observe
sleep 9
observe
login
observe
cfg | jq -e '.lab|index("mv_rb")!=null' >/dev/null
drop mv_rb
rpc uci apply '{"rollback":false}' >/dev/null
sleep 2
login
observe
