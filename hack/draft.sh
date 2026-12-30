#!/usr/bin/env bash
# Run only in the GitHub workflow with a job-scoped token.
set -euo pipefail
trap 'echo "Draft check or operation failed at line $LINENO" >&2' ERR
source hack/release-github.sh
api="repos/$GH_REPO"
tag=${TAG:?}
[[ $tag =~ ^v[1-9][0-9]*\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.(0|[1-9][0-9]*))?$ ]]
preview=false
if [[ $tag == *-rc.* ]]; then preview=true; fi
github api "$api/git/matching-refs/tags/$tag" |
    jq -e --arg ref "refs/tags/$tag" 'all(.[]; .ref != $ref)' >/dev/null
if [[ $1 == create ]]; then
    github api --paginate --slurp "$api/releases?per_page=100" |
        jq -e --arg tag "$tag" 'all(.[][]; .tag_name != $tag)' >/dev/null
    notes=$(cat docs/release-notes.md)
    [[ $notes == *"Pending M5A"* ]]
    github release create "$tag" --draft --target "$GITHUB_SHA" --prerelease="$preview" \
        --title "$tag" --notes "$notes

[Installation guide](https://github.com/$GH_REPO/blob/$GITHUB_SHA/docs/install.md) · [Operations](https://github.com/$GH_REPO/blob/$GITHUB_SHA/docs/operations.md) · Source $GITHUB_SHA" dist/*
    exit
fi
[[ ${DRAFT_ID:?} =~ ^[1-9][0-9]*$ ]]
release="$api/releases/$DRAFT_ID"
github api "$release" > draft.json
source_sha=$GITHUB_SHA
# The signed-off 1.0.0 artifacts predate the registry-only fix. Keep their
# original tag target. The live default branch must still match GITHUB_SHA.
if [[ $tag == v1.0.0 && $DRAFT_ID == 503184479 && $GH_REPO == c1emon/external-nat-controller ]]; then
    source_sha=5fb8a39412626fa5ed3ec922ef346df73abb683c
    [[ $APPROVED_SHA256 == ebaba58459ddb1f3f209920c7047e7d1d1b19c9767799323ac30348a24575dce ]]
    [[ $(git rev-parse "$GITHUB_SHA^") == "$source_sha" ]]
    git diff --quiet --no-renames "$source_sha" "$GITHUB_SHA" -- . \
        ':(exclude).github/workflows/release.yml' ':(exclude)hack/draft.sh' \
        ':(exclude)hack/registry.sh' ':(exclude)hack/registry-test.sh'
fi
jq -e --arg tag "$tag" --arg sha "$source_sha" --argjson preview "$preview" '
    .draft and .tag_name == $tag and .target_commitish == $sha and .prerelease == $preview
    and (.body | length > 0) and (.body | contains("Pending M5A") | not)
    and (.assets | length == 13 and (map(.name) | unique | length == 13))
    and all(.assets[]; .state == "uploaded" and (.id | type == "number")
        and (.name | test("^[a-zA-Z0-9][a-zA-Z0-9._-]+$")))
' draft.json >/dev/null
if [[ $1 == download ]]; then
    mkdir dist
    jq -r '.assets[] | [.id,.name] | @tsv' draft.json > assets.tsv
    while read -r id name; do
        github api -H 'Accept: application/octet-stream' "$api/releases/assets/$id" > "dist/$name"
    done < assets.tsv
elif [[ $1 != publish ]]; then
    exit 2
fi
bash hack/verify-release.sh dist "$tag" "$APPROVED_SHA256"
# Recheck the uploaded bytes before making the draft public.
jq -r '.assets[] | [.digest,.name] | @tsv' draft.json > digests.tsv
while read -r digest name; do
    [[ $digest == "sha256:$(sha256sum "dist/$name" | cut -d' ' -f1)" ]]
done < digests.tsv
if [[ $1 == publish ]]; then
    check_release_head
    github api --method PATCH "$release" -f tag_name="$tag" -f target_commitish="$source_sha" -F draft=false |
        jq -er --arg tag "$tag" --arg sha "$source_sha" \
            'select(.draft == false and .tag_name == $tag and .target_commitish == $sha) | .html_url'
fi
