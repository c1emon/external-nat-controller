#!/usr/bin/env bash
# Only read known files. Never interpret paths from a downloaded checksum file.
set -euo pipefail
export LC_ALL=C
cd "$1"
tag=$2
digest=$3
[[ $tag =~ ^v[1-9][0-9]*\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.(0|[1-9][0-9]*))?$ ]]
[[ $digest =~ ^[[:xdigit:]]{64}$ ]]
printf '%s  SHA256SUMS\n' "$digest" | sha256sum -c -
sha256sum controller-linux-{amd64,arm64}.tar.gz kubectl-ext_nat-{darwin,linux}-{amd64,arm64}.tar.gz \
    "external-nat-controller-${tag#v}.tgz" crds.yaml ext-nat.yaml install.yaml resources.yaml \
    controller-image.oci.tar | cmp - SHA256SUMS
