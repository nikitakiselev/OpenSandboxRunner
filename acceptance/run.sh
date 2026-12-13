#!/bin/bash
set -euo pipefail

url=${1%/}
base=$2
app=$3
api=$url/api/v1
tmp=$(mktemp -d)
run=snx-test-${tmp##*.}
ids=$tmp/ids
touch "$ids"
trap 'exit 1' INT TERM
cleanup() {
    local rc=$? id
    trap - EXIT
    while read -r id; do
        request DELETE "/sandboxes/$id" >/dev/null || rc=1
    done < "$ids"
    rm -rf "$tmp"
    exit "$rc"
}
trap cleanup EXIT

request() {
    curl -fsS --max-time 180 -X "$1" "$api$2" -H 'Content-Type: application/json' --data "${3-}"
}
create() {
    local body box id
    body=$(jq -nc --arg name "$run-$1" --arg template "$app" --argjson gpu "$2" \
      '{name:$name,template:$template,gpu:$gpu,publish:[
        {name:"web",protocol:"tcp",port:8000},{name:"metrics",protocol:"udp",port:8125}]}')
    if test "$1" = retry; then body=$(jq '.ram="2GiB"|.disk="6GiB"' <<< "$body"); fi
    box=$(request POST /sandboxes "$body") || return 1
    id=$(jq -er .id <<< "$box") || return 1
    echo "$id" >> "$ids"
    echo "$1 $id" >&2
    jq -e '.state=="running" and .workspace.state=="empty"' <<< "$box" >/dev/null ||
        { echo "$box" >&2; return 1; }
    echo "$id"
}
inspect() { request GET "/sandboxes/$1"; }
guest() {
    request POST "/sandboxes/$1/exec" "$(jq -nc --arg command "$2" '{command:$command}')" |
        jq -ser 'if last.exit_code==0 then map(select(.type=="stdout").data) | join("") else error(tostring) end'
}
web() {
    inspect "$1" | jq -er '.ports[]|select(.name=="web" and .state=="active")|"http://\(.host):\(.host_port)"'
}
commit() {
    git add -A
    git commit -qm "$1"
    sha=$(git rev-parse HEAD)
}
push() {
    local id=$1 expected=${2-ready} deadline=$((SECONDS+180)) ws state
    git -c http.lowSpeedTime=180 -c http.lowSpeedLimit=1 push -q "$url/git/$id.git" HEAD:refs/heads/main
    while :; do
        ws=$(inspect "$id" | jq .workspace)
        state=$(jq -r .state <<< "$ws")
        if test "$(jq -r .requested_sha <<< "$ws")" = "$sha"; then
            if test "$state" = "$expected"; then break; fi
            if test "$state" = failed; then echo "$ws" >&2; exit 1; fi
        fi
        if (( SECONDS >= deadline )); then echo "$ws" >&2; exit 1; fi
        sleep 1
    done
    echo "$id $sha $expected"
}
marker() {
    if ! curl --retry 5 --retry-all-errors --retry-connrefused --retry-delay 1 -fsS --max-time 5 "$1" >/dev/null; then
        echo "No HTTP marker at $1 (post-init missing or failed)" >&2
        exit 1
    fi
}
two_sandboxes() {
    local gpu
    gpu=$(request GET /info | jq '.gpus | length>0')
    a=$(create a "$gpu")
    b=$(create b "$gpu")
    A=$(web "$a")
    B=$(web "$b")
    test "$A" != "$B"
    echo alpha > marker
    touch obsolete script
    commit alpha
    push "$a"
    echo beta > marker
    commit beta
    push "$b"
    marker "$A"
    marker "$B"
    test "$(curl -fsS "$A")" = alpha
    test "$(curl -fsS "$B")" = beta
    echo "$A alpha, $B beta"
}
second_push() {
    local active init_count
    local dep actual_tree missing failed
    dep=$(guest "$a" 'git --git-dir=/opt/test/dep.git rev-parse HEAD')
    echo gamma > marker
    echo new > added
    rm obsolete
    chmod +x script
    ln -s marker link
    git config -f .gitmodules submodule.dep.path dep
    git config -f .gitmodules submodule.dep.url file:///opt/test/dep.git
    mkdir dep
    git update-index --add --cacheinfo 160000,"$dep",dep
    commit gamma
    git ls-tree HEAD dep | grep -q "$dep"
    push "$a"
    active=$(inspect "$a" | jq -r .workspace.active_sha)
    init_count=$(guest "$a" 'cat /opt/test/count')
    test "$active" = "$sha"
    test "$init_count" = 1
    actual_tree=$(guest "$a" 'git rev-parse HEAD^{tree}')
    test "$actual_tree" = "$(git rev-parse HEAD^{tree})"
    guest "$a" 'test -x script && test ! -e obsolete && test -f added &&
        test "$(readlink link)" = marker && git diff --exit-code &&
        git submodule status --recursive && test -e dep/nested/.git'
    test "$(guest "$a" 'git -C dep rev-parse HEAD')" = "$dep"
    test "$(curl -fsS "$A")" = alpha
    echo "export SNX_A=$a SNX_B=$b BASE=$base"
    await_file checked
    guest "$a" '/etc/snx/hooks/post-init refresh'
    marker "$A"
    test "$(curl -fsS "$A")" = gamma
    test "$(curl -fsS "$A/first")" = alpha
    missing=$(git rev-parse HEAD)
    git update-index --cacheinfo 160000,"$missing",dep
    commit missing
    git ls-tree HEAD dep | grep -q "$missing"
    push "$a" failed
    failed=$(inspect "$a")
    jq -e --arg sha "$active" --arg missing "$missing" '.workspace |
        .active_sha==$sha and .phase=="post-checkout" and
        (.error | contains("missing gitlink dep " + $missing))' <<< "$failed" ||
        { echo "$failed" >&2; exit 1; }
    test "$(guest "$a" 'git rev-parse HEAD')" = "$active"
    test "$(curl -fsS "$A")" = gamma
}

await_file() {
    local deadline=$((SECONDS+180))
    echo "Waiting for $1 on $b"
    until test "$(curl --max-time 5 -fs "$api/sandboxes/$b/files?path=/opt/test/$1")" = "$a"; do
        if (( SECONDS >= deadline )); then echo "Timeout waiting for $1" >&2; exit 1; fi
        sleep 2
    done
}
retry_init() {
    local c log
    c=$(create retry false)
    git rm -q --cached dep
    rm .gitmodules
    touch fail-once
    commit retry
    push "$c" failed
    log=$(inspect "$c" | jq -er '.workspace | select(.phase=="post-init") | .hooks["post-init"]')
    request GET "/sandboxes/$c/executions/$log" |
        jq -e '.execution.exit_code==17 and any(.chunks[]; .data|contains("injected post-init failure"))'
    request POST "/sandboxes/$c/retry" >/dev/null
    inspect "$c" | jq -e '.workspace.state=="ready"'
    test "$(guest "$c" 'cat /opt/test/count')" = 2
    marker "$(web "$c")"
    request DELETE "/sandboxes/$c" >/dev/null
}

mkdir "$tmp/repo"
cd "$tmp/repo"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git init -q -b main
git config user.name SNX
git config user.email test@example.invalid
two_sandboxes
second_push
retry_init
echo "Ready for faults and verify"
await_file verified
request DELETE "/sandboxes/$a" >/dev/null
test "$(curl -fsS "$B")" = beta
test "$(curl -fsS "$B/first")" = beta
echo "PASS beta and persistent volume after removing A"
