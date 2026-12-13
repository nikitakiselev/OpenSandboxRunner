#!/usr/bin/env bash
set -euo pipefail

assets=$1
tag=$2
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
mkdir -p "$assets"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -mod=readonly -trimpath \
    -ldflags "-X main.version=$tag" -o "$assets/snx-linux-amd64" ./cmd/snx
test -x "$assets/snx-linux-amd64"
go version -m "$assets/snx-linux-amd64" | grep -Fx $'\tbuild\tGOARCH=amd64'

if [[ $(go env GOHOSTOS)/$(go env GOHOSTARCH) == linux/amd64 ]]; then
    version=$("$assets/snx-linux-amd64" version)
    if [[ $version != "$tag" ]]; then
        printf 'Expected binary version %s, got %s.\n' "$tag" "$version" >&2
        exit 1
    fi
fi

cd "$assets"
sha256sum snx-linux-amd64 > SHA256SUMS
sha256sum -c SHA256SUMS
