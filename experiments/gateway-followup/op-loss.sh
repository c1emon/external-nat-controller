#!/bin/bash
# Only this test harness retains IDs for final teardown. Simulated recovery has none.
set -euo pipefail
source ./op.sh
name=loss
rule=$(dnat "$name" tcp 12443 "$v4" | jq -c '.rule.destination.network="203.0.113.1"|.rule.tag="b4"')
remember "$name" both d_nat "$rule"
# HTTP 200 can indicate partial failure.
lab_api both d_nat/add_rule POST "$(dnat rejected tcp 70000 "$v4")" |
  jq -ec 'select(.result=="failed")|{result}'
probe 203.0.113.1 12443
lab_api both d_nat/apply POST >/dev/null
probe 203.0.113.1 12443
# The same facts and label can be reproduced by another account.
candidates() {
   lab_api both d_nat/search_rule POST '{"current":1,"rowCount":-1}' |
     jq -ec '[.rows[]|select(.descr=="loss")]|{count:length,ids:(map(.uuid)|unique|length),origins:map(.["created.username"])|unique|length}'
}
candidates
remember copy nat d_nat "$rule"
candidates
# No adoption, no deletion by label. Teardown uses the test harness receipts.
recorded copy nat d_nat del_rule | jq -ec 'select(.result=="deleted")|{result}'
op_remove loss
probe 203.0.113.1 12443
op_apply
candidates
probe 203.0.113.1 12443
