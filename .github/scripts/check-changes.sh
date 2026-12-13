#!/usr/bin/env bash
set -euo pipefail

paths=$(mktemp)
trap 'rm -f -- "$paths"' EXIT
conventional='^[a-z][a-z0-9-]*(\([^)]+\))?!?: [^[:space:]].*$'

if [[ $GITHUB_EVENT_NAME == pull_request && ! $PR_TITLE =~ $conventional ]]; then
    printf 'Use a Conventional Commit PR title, such as feat: add a feature.\n' >&2
    exit 1
fi

build=true
lint=true
# With rename detection off, a rename contributes both the deleted and added paths.
if git cat-file -e "$BASE_SHA^{commit}" 2>/dev/null &&
    git diff --no-renames --name-only -z "$BASE_SHA" "$GITHUB_SHA" -- > "$paths"; then
    build=false
    lint=false
    while IFS= read -r -d '' path; do
        case "$path" in
            README.md|AGENTS.md|CHANGELOG.md|acceptance/README.md|docs/*.md|skills/*/SKILL.md|.agents/skills/*/SKILL.md) ;;
            .github/*) build=true; lint=true ;;
            *) build=true ;;
        esac
    done < "$paths"
    commits=$(git log --no-merges --format='%H %s' "$BASE_SHA..$HEAD_SHA")
else
    printf 'Cannot classify the full diff. Run Linux checks.\n'
    commits=$(git log -1 --no-merges --format='%H %s' "$HEAD_SHA")
fi

while IFS=' ' read -r commit subject; do
    if [[ -n $commit && ! $subject =~ $conventional ]]; then
        printf 'Use a Conventional Commit subject on %s: %s\n' "$commit" "$subject" >&2
        exit 1
    fi
done <<< "$commits"

printf 'build=%s\nlint=%s\n' "$build" "$lint" >> "$GITHUB_OUTPUT"
