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

# Skopeo reports Docker MANIFEST_UNKNOWN as exit 2. Older logrus output
# quotes the entire message. Only accept the exact target and error suffix.
inspect() {
    local ref=${1#docker://} rc message suffix
    if skopeo inspect --raw "$1" > "$work/$2" 2>"$work/error"; then
        test -s "$work/$2"
    else
        rc=$?
        message=$(<"$work/error")
        suffix="reading manifest ${ref##*:} in ${ref%:*}: manifest unknown"
        if [[ $rc == 2 && ! -s $work/$2 && $message != *$'\n'* && ${message%\"} == *"$suffix" ]]; then
            rm "$work/$2"
            echo "Confirmed missing manifest: $ref"
            return
        fi
        echo "Cannot establish registry state for $ref (skopeo exit $rc, expected target-specific MANIFEST_UNKNOWN for absence)" >&2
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
    inspect "$image" image
    if [[ ! -f $work/image ]]; then
        check_release_head
        skopeo copy --all --preserve-digests "$local_image" "$image"
    fi
fi
skopeo inspect --raw "$image" | cmp - "$work/candidate"
if [[ ! -f $work/chart ]]; then
    inspect "docker://ghcr.io/c1emon/charts/external-nat-controller:${TAG#v}" chart
    if [[ ! -f $work/chart ]]; then
        check_release_head
        helm push "dist/$chart" "$charts"
    fi
    check_chart
fi
