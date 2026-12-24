#!/bin/bash
# No raw replies or credentials are printed. Uses the fresh guest's pinned TLS cert.
set -euo pipefail
source ./lab.sh
r=/run/extnat
test -s "$r/lab.crt"
out=$(mktemp "$r/diag.XXXXXX")
trap 'unlink "$out"' EXIT
read_api() {
    local role=$1 path=$2 method=GET
    if [[ $path == firewall/d_nat/search_rule ]]; then method=POST; fi
    code=$(ip netns exec client curl -q -sS --max-time 15 --noproxy '*' \
      --resolve OPNsense.internal:443:192.0.2.1 --cacert "$r/lab.crt" \
      --netrc-file "$r/$role.netrc" -X "$method" \
      -o "$out" -w '%{http_code}' "https://OPNsense.internal/api/$path")
    case "$code" in
      200) jq -e 'type=="object" or type=="array"' "$out" >/dev/null ;;
      403) ;;
      *) echo "$role $path unexpected HTTP $code" >&2; exit 1 ;;
    esac
}
diag=diagnostics/interface/get_interface_config
case "$1" in
  matrix)
    echo 'account diag overview stats dnat'
    for user in nat filter both overview netstat combined single control; do
      printf '%s' "$user"
      for endpoint in "$diag" interfaces/overview/interfaces_info \
                      diagnostics/interface/get_interface_statistics firewall/d_nat/search_rule; do
        read_api "$user" "$endpoint"
        if [[ $endpoint == "$diag" && $code == 200 ]]; then
          jq -e '.vtnet0.ipv6|type=="array"' "$out" >/dev/null
        fi
        printf ' %s' "$code"
      done
      echo
    done ;;
  single|control)
    read_api "$1" "$diag"
    test "$code" = 200
    jq -ce '{interfaces:keys,wan:.vtnet0.ipv6}' "$out"
    read_api overview interfaces/overview/interfaces_info
    test "$code" = 200
    jq -ce '.rows[]|select(.identifier=="wan")|{device,status,addr6,ipv6}' "$out" ;;
  *) exit 1 ;;
esac
