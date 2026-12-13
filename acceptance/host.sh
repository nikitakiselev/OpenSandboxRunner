#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
base=${BASE:-ubuntu-base}
source_image=${SOURCE_IMAGE:-ubuntu-docker}

prepare() (
    local build=snx-test-$(openssl rand -hex 6)
    incus image info "local:$base" >/dev/null
    incus image info "local:$source_image" >/dev/null
    incus init "local:$source_image" "$build" --storage snxpool --profile snx \
        -c security.nesting=true -c security.privileged=false -c security.guestapi=false \
        -c boot.autostart=false -c limits.cpu=4 -c limits.memory=4GiB </dev/null
    trap 'incus delete --force "$build"' EXIT
    incus config device set "$build" root size=8GiB
    incus start "$build"
    incus file push --mode=0755 post-create post-checkout post-init "$build/etc/snx/hooks/"
    incus file push -p compose.yaml "$build/opt/test/compose.yaml"
    incus exec "$build" -- bash -se <<'GUEST'
/etc/snx/hooks/post-create
cd /opt/test
export GIT_AUTHOR_DATE=2026-01-01T00:00:00Z GIT_COMMITTER_DATE=2026-01-01T00:00:00Z
export GIT_AUTHOR_NAME=SNX GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=SNX GIT_COMMITTER_EMAIL=test@example.invalid
git init -qb main /run/leaf
git -C /run/leaf commit -qm leaf --allow-empty
git clone -q --bare /run/leaf leaf.git
git init -qb main /run/dep
git -C /run/dep -c protocol.file.allow=always submodule add -q file:///opt/test/leaf.git nested
git -C /run/dep commit -qm dep
git clone -q --bare /run/dep dep.git
git -c protocol.file.allow=always ls-remote file:///opt/test/dep.git HEAD
systemctl stop docker.socket docker.service containerd.service
rm -f /var/lib/docker/engine-id
truncate -s0 /etc/machine-id
GUEST
    incus stop "$build"
    incus publish "$build" --alias "$build" --compression none
    echo "APP=$build"
)

api() {
    curl --max-time 180 --fail-with-body -sS -X "$1" "$SNX_URL/api/v1/sandboxes$2" \
        -H 'Content-Type: application/json' --data "${3-}"
}
inspect() { api GET "/$1"; }
guest() {
    api POST "/$1/exec" "$(jq -nc --arg command "$2" '{command:$command}')" |
        jq -ser 'if last.exit_code==0 then map(select(.type=="stdout").data) | join("") else error(tostring) end'
}
exclusive() {
    local expected
    expected=$(printf '%s\n' "$@" | jq -Rs 'split("\n")|map(select(length>0))|sort')
    api GET '' | jq -e --argjson ids "$expected" '([.items[].id]|sort)==$ids' >/dev/null
}
render() {
    incus exec "$1" -- docker run --rm -i --network host --device nvidia.com/gpu=all \
        snx-python:local python3 - "$2" <<'PY'
from ctypes import *
import subprocess, sys, json, time, hashlib
pci = subprocess.check_output(["nvidia-smi", "--query-gpu=pci.bus_id",
                               "--format=csv,noheader"], text=True).strip()
egl = CDLL("libEGL.so.1")
egl.eglGetProcAddress.restype = c_void_p
devices = CFUNCTYPE(c_uint, c_int, POINTER(c_void_p), POINTER(c_int))(egl.eglGetProcAddress(b"eglQueryDevicesEXT"))
display = CFUNCTYPE(c_void_p, c_uint, c_void_p, c_void_p)(egl.eglGetProcAddress(b"eglGetPlatformDisplayEXT"))
dev, num = c_void_p(), c_int()
assert devices(1, byref(dev), byref(num)) and num.value
dpy = c_void_p(display(0x313f, dev, None))
assert egl.eglInitialize(dpy, None, None) and egl.eglBindAPI(0x30a2)
cfg = c_void_p()
# EGL_PBUFFER_BIT, EGL_OPENGL_BIT and RGB8
attrs = (c_int*11)(0x3033, 1, 0x3040, 8, 0x3024, 8, 0x3023, 8, 0x3022, 8, 0x3038)
assert egl.eglChooseConfig(dpy, attrs, byref(cfg), 1, byref(num)) and num.value
egl.eglCreateContext.restype = egl.eglCreatePbufferSurface.restype = c_void_p
ctx = c_void_p(egl.eglCreateContext(dpy, cfg, None, None))
size = (c_int*5)(0x3057, 128, 0x3056, 128, 0x3038)
surface = c_void_p(egl.eglCreatePbufferSurface(dpy, cfg, size))
assert ctx.value and surface.value and egl.eglMakeCurrent(dpy, surface, surface, ctx)
gl = CDLL("libGL.so.1")
gl.glGetString.restype = c_char_p
renderer = gl.glGetString(0x1f01).decode()
assert "NVIDIA" in renderer and "llvmpipe" not in renderer.lower()
red = int(sys.argv[1])
frame = (c_ubyte*(128*128*4))()
start = time.monotonic()
while time.monotonic() - start < 3:
    gl.glClearColor(c_float(red), c_float(1-red), c_float(0), c_float(1))
    gl.glClear(0x4000)
    gl.glReadPixels(0, 0, 128, 128, 0x1908, 0x1401, frame)
    assert gl.glGetError() == 0
end = time.monotonic()
assert bytes(frame) == bytes([255*red, 255*(1-red), 0, 255]) * (128*128)
print(json.dumps(dict(pci=pci, GL_RENDERER=renderer, start=start, end=end,
                      size=len(frame), sha=hashlib.sha256(frame).hexdigest())))
PY
}
gpu_check() (
    local dir first second
    if ! inspect "$a" | jq -e .gpu >/dev/null; then echo "SKIP no GPU"; exit 0; fi
    dir=$(mktemp -d)
    trap 'rm -rf "$dir"' EXIT
    render "$a" 0 >"$dir/a" & first=$!
    render "$b" 1 >"$dir/b" & second=$!
    wait "$first"
    wait "$second"
    jq -se '.[0] as $a | .[1] as $b | select($a.pci==$b.pci and ($a.pci|length)>0 and
        $a.start<$b.end and $b.start<$a.end and $a.sha!=$b.sha and $a.size>0 and $b.size>0)' "$dir/a" "$dir/b"
)
versions() {
    uname -r
    incus version
    incus exec "$a" -- docker version --format '{{.Server.Version}}'
    incus exec "$a" -- docker compose version
    if inspect "$a" | jq -e .gpu >/dev/null; then
        incus exec "$a" -- nvidia-ctk --version
        nvidia-smi --query-gpu=name,pci.bus_id,driver_version --format=csv
    fi
}
expired() {
    local deadline=$((SECONDS+180)) code instances
    while :; do
        code=$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "$SNX_URL/api/v1/sandboxes/$1")
        if test "$code" = 404; then break; fi
        test "$code" = 200
        (( SECONDS < deadline ))
        sleep 1
    done
    instances=$(incus list "$1" -c n --format csv)
    test -z "$instances"
    echo "PASS $1 expired ($2)"
}
present_offline() {
    local state instances
    state=$(systemctl show snx --property=ActiveState --value)
    test "$state" = inactive
    instances=$(incus list "$1" -c n --format csv)
    test "$instances" = "$1"
    echo "SNX inactive, $1 present in Incus at $(date -u -Ins)"
}
start_daemon() {
    systemctl start snx
    curl -fsS --retry 30 --retry-connrefused --retry-delay 1 "$SNX_URL/api/v1/info" >/dev/null
}
temporary() {
    local body
    body=$(jq -nc --arg template "$1" --arg name "snx-test-$a-$2" \
        '{name:$name,template:$template,ram:"2GiB",disk:"3GiB"}')
    api POST '' "$body" | jq -er '.id'
}
expire() { api PATCH "/$1/ttl" "{\"ttl\":\"$2\"}" >/dev/null; }
faults() (
    local id='' old before after active app engine url expiry deadline
    trap 'if [[ -n $id ]]; then api DELETE "/$id" >/dev/null; fi' EXIT
    versions
    gpu_check
    active=$(guest "$a" 'git rev-parse HEAD')
    before=$(guest "$a" 'ls -d /var/lib/snx/trees/snx-* | wc -l')
    (( before >= 2 ))
    engine=$(guest "$a" "docker info --format '{{.ID}}'")
    test -n "$engine"
    test "$engine" != "$(guest "$b" "docker info --format '{{.ID}}'")"
    url=$(inspect "$a" | jq -er '.ports[]|select(.name=="web")|"http://\(.host):\(.host_port)"')
    api POST "/$a/stop" >/dev/null
    api POST "/$a/start" >/dev/null
    after=$(guest "$a" 'ls -d /var/lib/snx/trees/snx-* | wc -l')
    test "$after" = 1
    test "$(guest "$a" 'git rev-parse HEAD')" = "$active"
    test "$(guest "$a" 'cat /opt/test/count')" = 1
    test "$(curl -fsS --max-time 5 --retry 20 --retry-all-errors --retry-delay 1 "$url")" = gamma
    test "$(curl -fsS "$url/first")" = alpha
    echo "PASS stop/start $before -> $after trees, gamma + volume alpha"
    app=$(inspect "$a" | jq -er .template)
    id=$(temporary "$app" quota)
    test "$(inspect "$id" | jq -r .workspace.state)" = empty
    guest "$id" 'result=$(docker run --network host --rm snx-python:local fallocate -l 4G /probe 2>&1)
        test "$?" = 1 && echo "$result" | grep "Disk quota exceeded"'
    guest "$id" 'echo old >/root/old-data && head -c 32 /dev/urandom >/root/old-key && test -s /root/old-key'
    expire "$id" 2s
    expired "$id" idle
    old=$id
    id=$(temporary "$app" quota)
    test "$id" != "$old"
    guest "$id" 'test ! -e /root/old-key && test ! -e /root/old-data'
    api POST "/$id/exec" '{"sync":false,"command":"sleep 300"}' | jq -e '.state=="running"'
    expire "$id" 2s
    expired "$id" command
    id=$(temporary "$base" restart)
    exclusive "$a" "$b" "$id"
    expiry=$(api PATCH "/$id/ttl" '{"ttl":"5s"}' | jq -er .expires_at)
    deadline=$(date -d "$expiry" +%s%N)
    echo "TTL expires at $expiry"
    trap 'start_daemon; api DELETE "/$id" >/dev/null' EXIT
    systemctl stop snx
    present_offline "$id"
    test "$(date +%s%N)" -lt "$deadline"
    sleep 6
    test "$(date +%s%N)" -gt "$deadline"
    present_offline "$id"
    start_daemon
    trap 'api DELETE "/$id" >/dev/null' EXIT
    expired "$id" restart
    trap - EXIT
    exclusive "$a" "$b"
    guest "$b" "echo '$a' >/opt/test/faults"
)
verify() {
    exclusive "$a" "$b"
    test "$(guest "$b" 'cat /opt/test/faults')" = "$a"
    versions
    gpu_check
    guest "$b" "echo '$a' >/opt/test/verified"
    echo "PASS verify"
}

case "$1" in
    prepare) prepare ;;
    faults|verify)
        a=${SNX_A:?}
        b=${SNX_B:?}
        [[ $a =~ ^sbx-[0-9a-f]{32}$ && $b =~ ^sbx-[0-9a-f]{32}$ ]]
        name=$(inspect "$a" | jq -er .name)
        [[ $name == snx-test-*-a && $(inspect "$b" | jq -er .name) == "${name%-a}-b" ]]
        exclusive "$a" "$b"
        test "$(guest "$b" 'cat /opt/test/checked')" = "$a"
        "$1"
        ;;
    *) exit 2 ;;
esac
