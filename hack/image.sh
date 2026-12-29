#!/usr/bin/env bash
set -euo pipefail

# Local builds consume make linux. Release builds consume the reviewed archives
# without compiling the controller again or loading anything into a daemon.
case "$#:${1:-}" in
    1:--local) platforms="${ARCH:?}" ;;
    2:*) platforms='amd64 arm64' ;;
    *) echo "usage: $0 DIST_DIR OUTFILE | --local" >&2; exit 2 ;;
esac

if [[ -z ${CA_BUNDLE+x} ]]; then
    CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt
    if [[ $(uname -s) == Darwin ]]; then CA_BUNDLE=/etc/ssl/cert.pem; fi
fi
[[ -f $CA_BUNDLE ]] || { echo "CA_BUNDLE must point to a certificate file" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
context="$tmp/context"
mkdir "$context"
ca="$context/ca-certificates.crt"
awk '{ sub(/\r$/, "") }
     /^-----BEGIN CERTIFICATE-----$/ { if (cert) exit 1; cert=1; print; next }
     /^-----END CERTIFICATE-----$/ { if (!cert) exit 1; cert=0; print; next }
     /^-----/ || (cert && !/^[A-Za-z0-9+\/=]+$/) { exit 1 }
     cert { print } END { if (cert) exit 1 }' < "$CA_BUNDLE" > "$ca"
openssl x509 -in "$ca" -noout
openssl crl2pkcs7 -nocrl -certfile "$ca" -out /dev/null
chmod 0644 "$ca"

for arch in $platforms; do
    case "$arch" in amd64|arm64) ;; *) exit 2 ;; esac
    mkdir "$context/$arch"
    binary="$context/$arch/controller"
    if [[ $# == 1 ]]; then
        cp "bin/linux-$arch/controller" "$binary"
    else
        package="$1/controller-linux-$arch.tar.gz"
        tar -xOzf "$package" controller > "$binary"
        metadata=$(go version -m "$binary")
        for setting in "GOARCH=$arch" GOOS=linux CGO_ENABLED=0; do
            if ! grep -Fxq $'\tbuild\t'"$setting" <<< "$metadata"; then
                echo "Expected $setting in $package" >&2
                exit 1
            fi
        done
    fi
    chmod 0755 "$binary"
done

if [[ $# == 1 ]]; then
    docker build --network=none --platform "linux/$ARCH" -t "${IMAGE:?}" -f Dockerfile "$context"
    exit
fi

# No attestations in this archive. The index must contain only the two
# runnable images and resolve without a tag, just as it will at publication.
archive="$tmp/controller.oci.tar"
docker buildx build --network=none --platform linux/amd64,linux/arm64 \
    --provenance=false --sbom=false --output type=oci,dest=- -f Dockerfile "$context" > "$archive"
skopeo inspect --raw "oci-archive:$archive" | jq -e '
    .mediaType == "application/vnd.oci.image.index.v1+json" and
    all(.manifests[]; .mediaType == "application/vnd.oci.image.manifest.v1+json") and
    ([.manifests[].platform | .os + "/" + .architecture] | sort) == ["linux/amd64","linux/arm64"]
' > /dev/null
for arch in $platforms; do
    skopeo --override-os linux --override-arch "$arch" inspect --config "oci-archive:$archive" |
        jq -e --arg arch "$arch" '
            .os == "linux" and .architecture == $arch and
            .config.User == "65532:65532" and .config.Entrypoint == ["/controller"]
        ' > /dev/null
done
mv "$archive" "$2"
