#!/usr/bin/env bash
set -euo pipefail

assets=$1
mkdir -p "$assets"
for arch in amd64 arm64; do
    GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -mod=readonly -trimpath \
        -o "$assets/snx-linux-$arch" ./cmd/snx
    test -x "$assets/snx-linux-$arch"
    go version -m "$assets/snx-linux-$arch" | grep -Fx $'\tbuild\tGOARCH='"$arch"
done

if [[ $(go env GOHOSTOS) == linux ]]; then
    status=0
    output=$("$assets/snx-linux-$(go env GOHOSTARCH)" 2>&1) || status=$?
    if [[ $status != 1 || $output != *'usage: snx daemon'* ]]; then
        printf 'Unexpected daemon usage (exit %s): %s\n' "$status" "$output" >&2
        exit 1
    fi
fi

cd "$assets"
sha256sum snx-linux-amd64 snx-linux-arm64 > SHA256SUMS
sha256sum -c SHA256SUMS
