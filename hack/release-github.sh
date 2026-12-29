#!/usr/bin/env bash
# Sourced by the release job with a step-scoped token.
export GH_REPO=${GITHUB_REPOSITORY:?}
# shellcheck disable=SC2016
github() { zsh -lic 'gh "$@"' release "$@"; }

check_release_head() {
    # Read both fields in one live query. The workflow only accepts dispatches
    # from the default branch, but that branch can change during approval.
    [[ ${GITHUB_REF:?} == refs/heads/?* && ${GITHUB_SHA:?} =~ ^[0-9a-f]{40}$ ]] || return 1
    # shellcheck disable=SC2016 # $owner and $name are GraphQL variables.
    if ! github api graphql -f owner="${GH_REPO%/*}" -f name="${GH_REPO#*/}" \
        -f 'query=query($owner:String!, $name:String!) {
            repository(owner:$owner, name:$name) { defaultBranchRef { name target { oid } } }
        }' | jq -es --arg ref "$GITHUB_REF" --arg sha "$GITHUB_SHA" '
            length == 1 and (.[0] | .errors == null and
                (.data.repository.defaultBranchRef |
                    ("refs/heads/" + .name) == $ref and .target.oid == $sha))
        ' >/dev/null; then
        echo "Cannot confirm the current default branch and HEAD match this release run" >&2
        return 1
    fi
}
