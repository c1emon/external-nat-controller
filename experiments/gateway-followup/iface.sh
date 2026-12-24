#!/bin/bash
# Read only the named overview actions, reusing the pinned lab transport.
source ./op.sh
# shellcheck source=/dev/null
source <(sed -e '/^dnat()/,$d' -e 's/^lab_api()/overview_transport()/' \
  -e 's/type=="object"/type=="object" or type=="array"/' \
  -e 's@(d_nat|filter|filter_base)/\[a-z0-9_/-\]+@(interfaces_info|interfaces_info/1|get_interface/wan|export)@' \
  -e 's@api/firewall/@api/interfaces/overview/@' ./api.sh)
overview() {
    overview_transport "${2:-both}" "$1" GET
}
