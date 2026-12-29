#!/usr/bin/env bash
# Called after draft verification, inside the protected release job only.
set -euo pipefail
source hack/release-github.sh
image="docker://ghcr.io/c1emon/external-nat-controller:${TAG:?}"
local_image=oci-archive:dist/controller-image.oci.tar
export HELM_REGISTRY_CONFIG="$HOME/.docker/config.json"
chart="external-nat-controller-${TAG#v}.tgz"
charts=oci://ghcr.io/c1emon/charts
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Treat only explicit registry absence as a new version. A failed login,
# transient error or unknown response must never authorize an overwrite.
inspect() {
    if skopeo inspect --raw "$1" > "$work/$2" 2>"$work/error"; then
        test -s "$work/$2"
    elif grep -Eiq ': (manifest unknown|name unknown)(:|$)' "$work/error"; then
        rm "$work/$2"
    else
        echo "Cannot establish registry state for $1" >&2
        exit 1
    fi
}
check_chart() {
    helm pull "$charts/external-nat-controller" --version "${TAG#v}" -d "$work"
    cmp "dist/$chart" "$work/$chart"
}
skopeo inspect --raw "$local_image" > "$work/candidate"
inspect "$image" image
inspect "docker://ghcr.io/c1emon/charts/external-nat-controller:${TAG#v}" chart
if [[ -f $work/image ]]; then cmp "$work/candidate" "$work/image"; fi
if [[ -f $work/chart ]]; then check_chart; fi

if [[ ! -f $work/image ]]; then
    check_release_head
    skopeo copy --all --preserve-digests "$local_image" "$image"
fi
skopeo inspect --raw "$image" | cmp - "$work/candidate"
if [[ ! -f $work/chart ]]; then
    check_release_head
    helm push "dist/$chart" "$charts"
    check_chart
fi
