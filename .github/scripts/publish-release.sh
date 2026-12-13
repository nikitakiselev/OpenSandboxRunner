#!/usr/bin/env bash
set -euo pipefail

cd "$1"
assets=(snx-linux-amd64 snx-linux-arm64 SHA256SUMS)
sha256sum -c SHA256SUMS

release=$(gh release view "$TAG" --repo "$GITHUB_REPOSITORY" \
    --json databaseId,isDraft,tagName,targetCommitish)
id=$(jq -er --arg tag "$TAG" 'select(.tagName == $tag) | .databaseId' <<< "$release")
draft=$(jq -r '.isDraft' <<< "$release")
target=$(jq -r '.targetCommitish' <<< "$release")
tag_sha=$(gh api "repos/$GITHUB_REPOSITORY/commits/$TAG" --jq .sha)
if [[ $tag_sha != "$RELEASE_SHA" || ( $target =~ ^[0-9a-f]{40}$ && $target != "$RELEASE_SHA" ) ]]; then
    echo "$TAG no longer matches the built release commit." >&2
    exit 1
fi

release_assets() {
    gh api --paginate --slurp "repos/$GITHUB_REPOSITORY/releases/$id/assets?per_page=100" |
        jq 'add // []'
}

verify_assets() {
    local remote=$1 asset digest expected
    missing=()
    for asset in "${assets[@]}"; do
        digest=$(jq -r --arg name "$asset" 'first(.[] | select(.name == $name) | .digest // "unavailable") // empty' <<< "$remote")
        if [[ -z $digest ]]; then
            missing+=("$asset")
            continue
        fi
        expected=$(sha256sum "$asset")
        if [[ $digest != "sha256:${expected%% *}" ]]; then
            echo "Release asset $asset differs from the verified build." >&2
            return 1
        fi
    done
}

remote=$(release_assets)
verify_assets "$remote"
if (( ${#missing[@]} )); then
    if [[ $draft != true ]]; then
        echo 'A published release is missing expected assets.' >&2
        exit 1
    fi
    gh release upload "$TAG" "${missing[@]}" --repo "$GITHUB_REPOSITORY"
    remote=$(release_assets)
    verify_assets "$remote"
    if (( ${#missing[@]} )); then
        echo 'The draft is missing expected assets after upload.' >&2
        exit 1
    fi
fi

if [[ $draft == true ]]; then
    gh release edit "$TAG" --draft=false --repo "$GITHUB_REPOSITORY"
fi
