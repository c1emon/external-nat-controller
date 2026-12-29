#!/usr/bin/env bash
# Build release files locally. Never publish or overwrite an existing directory.
set -euo pipefail
export LC_ALL=C COPYFILE_DISABLE=1
number='(0|[1-9][0-9]*)'
pattern="^v[1-9][0-9]*[.]${number}[.]$number(-rc[.]$number)?$"
if [[ $# != 2 || ! $1 =~ $pattern || -z $2 ]]; then
    echo "Usage: bash hack/release.sh vX.Y.Z[-rc.N] NEW_OUTPUT_DIRECTORY" >&2
    exit 2
fi
tag=$1
version=${tag#v}
out=$2
[[ $out == /* ]] || out=$PWD/$out
if [[ -e $out || -L $out ]]; then
    echo "Output already exists: $out" >&2
    exit 1
fi

cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Keep fixed make output paths and Helm edits confined to the build directory.
cp -R Makefile go.mod go.sum api cmd internal charts "$work/"
cp hack/check-krew.go "$work/"
mkdir -p "$work"/{dist,deploy/vm,config/examples}
cp deploy/vm/{controller.env.example,external-nat-controller.service} "$work/deploy/vm/"
cp config/examples/{cluster,vm}-values.yaml "$work/config/examples/"
cd "$work"
chart=charts/external-nat-controller
chart_version=$(helm show chart "$chart" | sed -n 's/^version: //p')
if [[ ${version%-rc.*} != "$chart_version" ]]; then
    echo "Release tag $tag does not match Chart.yaml version $chart_version" >&2
    exit 1
fi
export GOWORK=off
export GOFLAGS="-ldflags=-X=main.version=$tag"
host_os=$(go env GOHOSTOS)
host_arch=$(go env GOHOSTARCH)
if command -v sha256sum >/dev/null; then
    sha=(sha256sum)
else
    sha=(shasum -a 256)
fi

archive() {
    local binary=$1 os=$2 arch=$3
    shift 3
    local file="dist/$binary-$os-$arch.tar.gz"
    tar -czf "$file" "$binary" "$@"
    tar -xOzf "$file" "$binary" > extracted
    go version -m extracted > metadata
    grep -Fxq "$(printf '\tbuild\tGOOS=%s' "$os")" metadata
    grep -Fxq "$(printf '\tbuild\tGOARCH=%s' "$arch")" metadata
    # The linker silently ignores an unknown -X symbol. On the Linux release
    # runner both native binaries must report the tag without a kubeconfig.
    if [[ $os == "$host_os" && $arch == "$host_arch" ]]; then
        chmod +x extracted
        if [[ $(./extracted --version) != "$tag" ]]; then
            echo "Unexpected version in $file" >&2
            exit 1
        fi
    fi
}

for arch in amd64 arm64; do
    make linux ARCH="$arch"
    cp "bin/linux-$arch/controller" controller
    archive controller linux "$arch" deploy/vm/controller.env.example \
        deploy/vm/external-nat-controller.service config/examples/vm-values.yaml
done

repo=https://github.com/c1emon/external-nat-controller
cat > dist/ext-nat.yaml <<YAML
apiVersion: krew.googlecontainertools.github.com/v1alpha2
kind: Plugin
metadata:
  name: ext-nat
spec:
  version: "$tag"
  homepage: $repo
  shortDescription: Inspect and manage external NAT gateways and mappings
  platforms:
YAML
for os in linux darwin; do
    for arch in amd64 arm64; do
        make cli CGO_ENABLED=0 GOOS="$os" GOARCH="$arch"
        cp bin/kubectl-ext_nat kubectl-ext_nat
        archive kubectl-ext_nat "$os" "$arch"
        file=kubectl-ext_nat-$os-$arch.tar.gz
        checksum=$("${sha[@]}" "dist/$file")
        cat >> dist/ext-nat.yaml <<YAML
    - selector:
        matchLabels:
          os: $os
          arch: $arch
      uri: $repo/releases/download/$tag/$file
      sha256: "${checksum%% *}"
      bin: kubectl-ext_nat
YAML
    done
done
go run check-krew.go "$tag" dist

sed "s/^  tag: dev$/  tag: $tag/" "$chart/values.yaml" > values.tmp
mv values.tmp "$chart/values.yaml"
helm package "$chart" --version "$version" --app-version "$tag" -d dist
package=dist/external-nat-controller-$version.tgz
helm show chart "$package" > chart.tmp
grep -Fxq "version: $version" chart.tmp
grep -Fxq "appVersion: $tag" chart.tmp
if helm template external-nat "$package" > /dev/null 2> helm.err; then
    echo 'Chart unexpectedly accepted an empty gateway' >&2
    exit 1
fi
grep -Fq 'gateway must explicitly name' helm.err
make manifests CHART="$package" VALUES=config/examples/cluster-values.yaml \
    MANIFEST_DIR=render NAT_NAMESPACE=external-nat-system
grep -Fq "image: \"ghcr.io/c1emon/external-nat-controller:$tag\"" render/resources.yaml
grep -Fq '"--gateway=edge"' render/resources.yaml
cp render/crds.yaml dist/
{
    echo '# Example from config/examples/cluster-values.yaml. Replace --gateway=edge with the intended NATGateway before applying.'
    cat render/resources.yaml
} > dist/resources.yaml
cat dist/crds.yaml dist/resources.yaml > dist/install.yaml

cd dist
"${sha[@]}" -- *.tar.gz *.tgz *.yaml > SHA256SUMS
"${sha[@]}" -c SHA256SUMS
mkdir -p "$(dirname "$out")"
mkdir "$out"
mv ./* "$out/"
