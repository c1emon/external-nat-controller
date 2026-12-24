#!/bin/bash
# Single disposable OPNsense guest. Call from /root/lab with . ./api.sh
lab_api() {
    local role=$1 endpoint=$2 method=${3:-GET} data=${4:-} out code rc=0
    case "$role" in nat|filter|both) ;; *) return 1;; esac
    [[ "$endpoint" =~ ^(d_nat|filter|filter_base)/[a-z0-9_/-]+$ ]] || return 1
    [[ "$(ls /sys/class/net)" == lo && -s /run/extnat/lab.crt ]] || return 1
    out=$(mktemp /run/extnat/response.XXXXXX) || return 1
    local opts=()
    if [[ "$method" == POST ]]; then
        [[ -n "$data" ]] || data='{}'
        opts+=(--header 'Content-Type: application/json' --data "$data")
    fi
    code=$(ip netns exec client curl -q --silent --show-error --max-time 18 \
        --noproxy '*' --resolve OPNsense.internal:443:192.0.2.1 \
        --cacert /run/extnat/lab.crt --netrc-file "/run/extnat/$role.netrc" \
        -X "$method" "${opts[@]}" -o "$out" -w '%{http_code}' \
        "https://OPNsense.internal/api/firewall/$endpoint") || rc=$?
    if [[ "$rc" != 0 || "$code" != 200 ]]; then
        echo "HTTP=$code curl=$rc" >&2
        rc=1
    elif ! jq -e 'type=="object"' "$out" >/dev/null 2>&1; then
        echo 'Unexpected response' >&2
        rc=1
    else
        cat "$out"
    fi
    unlink "$out"
    return "$rc"
}
dnat() {
    local family=inet
    [[ "$4" == *:* ]] && family=inet6
    jq -cn --arg name "$1" --arg proto "$2" --arg port "$3" --arg target "$4" \
        --arg mode "${5:-}" --arg origin "${6:-any}" --arg family "$family" \
        '{rule:{interface:"wan",ipprotocol:$family,protocol:$proto,source:{network:$origin},
          destination:{network:"wanip",port:$port},target:$target,"local-port":"443",pass:$mode,descr:$name}}'
}
filter_rule() {
    local family=inet
    [[ "$3" == *:* ]] && family=inet6
    jq -cn --arg name "$1" --arg proto "$2" --arg target "$3" --arg src "${4:-any}" \
        --arg action "${5:-pass}" --arg family "$family" --arg seq "${6:-300}" \
        '{rule:{enabled:"1",quick:"1",interface:"wan",direction:"in",action:$action,
          ipprotocol:$family,protocol:$proto,source_net:$src,destination_net:$target,
          destination_port:"443",description:$name,sequence:$seq}}'
}
flow() {
    [[ "$(ls /sys/class/net)" == lo ]] || return 1
    ip netns exec wan /root/lab/echoctl "$@"
}

# Store only the UUID of a successful lab creation, never an arbitrary rule ID.
remember() {
    local name=$1 role=$2 kind=$3 data=$4 reply id file
    [[ "$name" =~ ^[a-z0-9]+$ && "$kind" =~ ^(filter|d_nat)$ ]] || return 1
    file=/run/extnat/$kind-$name
    [[ ! -e "$file" ]] || { echo "already recorded: $name" >&2; return 1; }
    reply=$(lab_api "$role" "$kind/add_rule" POST "$data") || return 1
    id=$(jq -er '.uuid | strings | select(test("^[0-9a-f-]{36}$"))' <<<"$reply") || {
        jq -c '{result,validations}' <<<"$reply" >&2; return 1;
    }
    printf '%s\n' "$id" > "$file"
    echo "created $name"
}
recorded() {
    local name=$1 role=$2 kind=$3 action=$4 id
    [[ "$name" =~ ^[a-z0-9]+$ && "$kind" =~ ^(filter|d_nat)$ ]] || return 1
    id=$(cat "/run/extnat/$kind-$name") || return 1
    [[ "$id" =~ ^[0-9a-f-]{36}$ ]] || return 1
    case "$action" in
        get_rule) lab_api "$role" "$kind/$action/$id" ;;
        del_rule|toggle_rule|set_rule) lab_api "$role" "$kind/$action/$id" POST "${5:-}" ;;
        *) return 1;;
    esac
}
