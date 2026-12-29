#!/usr/bin/env bash
# No network, tokens or daemon. Only shell fakes are available for registry calls.
set -euo pipefail
script="$PWD/hack/registry.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export TAG=v1.0.0
mkdir dist
printf chart > dist/external-nat-controller-1.0.0.tgz
skopeo() {
    case "$1:$3" in
        copy:*) echo copy >> actions; printf image > image ;;
        inspect:oci-archive:*) printf image ;;
        inspect:docker://*/charts/*) read_manifest chart ;;
        inspect:docker://*) read_manifest image ;;
        *) return 2 ;;
    esac
}
read_manifest() {
    if [[ -f offline ]]; then echo 'timeout' >&2; return 1; fi
    if [[ -f $1 ]]; then cat "$1"; return; fi
    echo 'registry: manifest unknown' >&2
    return 1
}
helm() {
    case "$1" in
        push) echo push >> actions; cp "$2" chart ;;
        pull) cp chart "$6/external-nat-controller-1.0.0.tgz" ;;
        *) return 2 ;;
    esac
}
# shellcheck disable=SC1090
run_registry() ( trap - EXIT; source "$script" )
# Invoke each failure case outside an if so errexit stays enabled in the script.
expect_failure() {
    set +e
    run_registry > /dev/null 2>&1
    result=$?
    set -e
    [[ $result != 0 && ! -s actions ]]
}
touch offline
expect_failure
rm offline
printf conflict > chart
expect_failure
rm chart
run_registry
printf 'copy\npush\n' | cmp - actions
: > actions
run_registry
[[ ! -s actions ]]
printf conflict > image
expect_failure
