#!/usr/bin/env bash
# Offline registry and GitHub publication tests. Never invoke gh or a registry.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/hack" "$tmp/docs"
cp docs/release-notes.md "$tmp/docs/"
cp hack/{registry,draft,release-github,verify-release}.sh "$tmp/hack/"
cd "$tmp"
export TAG=v1.0.0
export GITHUB_REPOSITORY=org/example GITHUB_REF=refs/heads/main
export GITHUB_SHA=1111111111111111111111111111111111111111
export DRAFT_ID=1
mkdir dist
printf chart > dist/external-nat-controller-1.0.0.tgz
zsh() {
    local branch=main sha=$GITHUB_SHA
    shift 3 # -lic, command, argv[0]
    case "$*" in
        'api graphql -f owner=org -f name=example '*)
            case "$head_state" in
                offline) return 1 ;;
                missing) echo '{"data":{"repository":{"defaultBranchRef":null}}}'; return ;;
                renamed) branch=trunk ;;
                moved) sha=2222222222222222222222222222222222222222 ;;
                current) ;;
                *) return 2 ;;
            esac
            jq -n --arg name "$branch" --arg oid "$sha" \
                '{data:{repository:{defaultBranchRef:{name:$name,target:{oid:$oid}}}}}' ;;
        'api repos/org/example/git/matching-refs/tags/v1.0.0') echo "${refs:-[]}" ;;
        'api --paginate --slurp repos/org/example/releases?per_page=100') echo '[[]]' ;;
        'release create v1.0.0 --draft '*)
            [[ ${10} == --notes && ${11} == *"Pending M5A"* && ${11} == *"/$GITHUB_SHA/docs/install.md"* ]]
            printf '%s' "${11}" > draft-body ;;
        'api repos/org/example/releases/1') cat release.json ;;
        'api -H Accept: application/octet-stream repos/org/example/releases/assets/'*)
            cat "uploaded/$(jq -er --argjson id "${4##*/}" '.assets[] | select(.id == $id) | .name' release.json)" ;;
        "api --method PATCH repos/org/example/releases/1 -f tag_name=v1.0.0 -f target_commitish=$GITHUB_SHA -F draft=false")
            echo publish >> actions
            jq -n --arg sha "$GITHUB_SHA" '{draft:false,tag_name:"v1.0.0",target_commitish:$sha,html_url:"offline"}' ;;
        *) return 2 ;;
    esac
}
skopeo() {
    case "$1:$3" in
        copy:*) echo copy >> actions; printf image > image; head_state=$after_copy ;;
        inspect:oci-archive:*) printf image ;;
        inspect:docker://*/charts/*) read_manifest chart "${3#docker://}" ;;
        inspect:docker://*) read_manifest image "${3#docker://}" ;;
        *) return 2 ;;
    esac
}
read_manifest() {
    if [[ -f offline ]]; then echo 'timeout' >&2; return 1; fi
    if [[ -f $1 ]]; then cat "$1"; return; fi
    local msg="reading manifest ${2##*:} in ${2%:*}: manifest unknown"
    if [[ $1 == image ]]; then
        if [[ -f appear ]]; then printf conflict > image; fi
        printf 'time="now" level=fatal msg="initializing source: %s"\n' "${failure:-$msg}" >&2
    else
        if [[ -f appear-chart ]]; then printf conflict > chart; fi
        echo "Error: $msg" >&2
    fi
    return "${inspect_rc:-2}"
}
helm() {
    case "$1" in
        push) echo push >> actions; cp "$2" chart ;;
        pull) cp chart "$6/external-nat-controller-1.0.0.tgz" ;;
        *) return 2 ;;
    esac
}
run_registry() ( trap - EXIT; source hack/registry.sh )
run_publish() ( trap - EXIT; source hack/draft.sh publish )
run_download() ( trap - EXIT; source hack/draft.sh download )
run_create() ( trap - EXIT; source hack/draft.sh create )
# Invoke each failure case outside an if so errexit stays enabled in the script.
expect_failure() {
    set +e
    "${1:-run_registry}" > /dev/null 2>&1
    result=$?
    set -e
    [[ $result != 0 && $(cat actions) == "${2:-}" ]]
}
: > actions
after_copy=current
for head_state in offline missing renamed moved; do expect_failure; done
head_state=current
touch offline
expect_failure
rm offline
for failure in 'denied: 403 Forbidden' '404 Not Found' 'name unknown' \
    'reading manifest v1.0.1 in ghcr.io/c1emon/external-nat-controller: manifest unknown' \
    'reading manifest v1.0.0 in ghcr.io/other/repo: manifest unknown' \
    $'timeout\nreading manifest v1.0.0 in ghcr.io/c1emon/external-nat-controller: manifest unknown'; do
    expect_failure
done
unset failure
inspect_rc=1
expect_failure
unset inspect_rc
touch appear
expect_failure
rm appear image
printf image > image
touch appear-chart
expect_failure
rm appear-chart image chart
printf conflict > chart
expect_failure
rm chart
after_copy=moved
expect_failure run_registry copy
rm image
: > actions
after_copy=current
run_registry
printf 'copy\npush\n' | cmp - actions
: > actions
run_registry
[[ ! -s actions ]]
printf conflict > image
expect_failure

# A valid draft still matches the dispatch SHA after the live branch moves.
(
    cd dist
    touch controller-linux-{amd64,arm64}.tar.gz kubectl-ext_nat-{darwin,linux}-{amd64,arm64}.tar.gz \
        crds.yaml ext-nat.yaml install.yaml resources.yaml controller-image.oci.tar
    LC_ALL=C
    sha256sum -- *.tar.gz *.tgz *.yaml controller-image.oci.tar > SHA256SUMS
    sha256sum -- * | jq -Rn --arg sha "$GITHUB_SHA" '
        {draft:true,tag_name:"v1.0.0",target_commitish:$sha,prerelease:false,body:"Approved",
         assets:[inputs | split("  ") |
            {state:"uploaded",id:input_line_number,name:.[1],digest:("sha256:" + .[0])}]}
    ' > ../release.json
)
APPROVED_SHA256=$(sha256sum dist/SHA256SUMS | cut -d' ' -f1)
export APPROVED_SHA256
head_state=moved
expect_failure run_create
[[ ! -e draft-body ]]
head_state=current
run_create
jq --rawfile notes draft-body '.body = $notes' release.json > pending.json
mv release.json approved.json
mv pending.json release.json
expect_failure run_publish
mv approved.json release.json
jq '.target_commitish="3333333333333333333333333333333333333333"' release.json > wrong.json
mv release.json approved.json
mv wrong.json release.json
expect_failure run_publish
mv dist uploaded
expect_failure run_download
[[ ! -e dist ]]
mv approved.json release.json
head_state=moved
expect_failure run_download
[[ ! -e dist ]]
head_state=current
refs='[{"ref":"refs/tags/v1.0.0"}]'
expect_failure run_download
[[ ! -e dist ]]
unset refs
run_download > /dev/null
diff -r uploaded dist
refs='[{"ref":"refs/tags/v1.0.0"}]'
expect_failure run_publish
unset refs
for head_state in offline missing renamed moved; do expect_failure run_publish; done
head_state=current
run_publish > /dev/null
printf 'publish\n' | cmp - actions
