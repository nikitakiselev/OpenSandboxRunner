#!/usr/bin/env bash
set -Eeuo pipefail

fail() {
    printf 'OpenSandboxRunner: %s\n' "$*" >&2
    exit 1
}

(( $# <= 1 )) || fail 'Pass at most one source archive URL.'
source_archive=${1:-}
if (( $# == 1 )); then
    [[ $source_archive == https://* ]] || fail 'The source archive URL must use HTTPS.'
fi
repository=https://github.com/nikitakiselev/OpenSandboxRunner

download() {
    curl --proto '=https' --proto-redir '=https' -fsSL "$@"
}

if (( EUID != 0 )); then
    command -v sudo >/dev/null || fail 'Installation requires root privileges.'
    if [[ -n ${BASH_SOURCE[0]:-} ]]; then
        exec sudo -n --preserve-env=SSH_CONNECTION bash "${BASH_SOURCE[0]}" "$@"
    fi
    installer=${BASH_EXECUTION_STRING:-}
    if [[ -z $installer ]]; then
        installer=$(download https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/main/deploy/install.sh)
    fi
    exec sudo -n --preserve-env=SSH_CONNECTION bash -c "$installer" -- "$@"
fi
[[ -r /etc/os-release ]] || fail 'Ubuntu 24.04 is required.'
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || fail 'Ubuntu 24.04 is required.'
[[ -d /run/systemd/system ]] || fail 'Installation requires a running systemd.'

exec 9>/run/lock/snx-install.lock
flock -n 9 || fail 'Another installation is running.'
plan=/etc/snx/install-plan
image=/var/lib/snxpool.ext4

report() {
    local address
    address=$(jq -er .listen /etc/snx/snx.json) || return
    if ! curl --noproxy '*' --retry 12 --retry-connrefused --retry-delay 1 --max-time 5 \
        -fs "http://$address/api/v1/info" >/dev/null; then
        printf 'OpenSandboxRunner: snx did not become ready at http://%s.\n' "$address" >&2
        return 1
    fi
    printf 'MCP: http://%s/mcp\nOpenAPI: http://%s/openapi.json\n' "$address" "$address"
    if [[ -s $plan/client ]]; then
        printf 'LAN access: %s\n' "$(<"$plan/client")"
    else
        printf 'Access is limited to the server itself.\n'
    fi
}

incus() {
    INCUS_PROJECT=default command incus --force-local "$@"
}

reject_existing() {
    local resource=$1
    shift
    if "$@" >/dev/null 2>&1; then fail "$resource already exists."; fi
}

write_atomic() {
    local mode=$1 source=$2 target=$3 temp
    temp=$(mktemp "$target.XXXXXX") || return
    if ! install -m "$mode" "$source" "$temp" || ! mv -fT -- "$temp" "$target"; then
        rm -f -- "$temp"
        return 1
    fi
}

prepare_base_image() {
    local config=$1 source=images:ubuntu/24.04 alias_path=/1.0/images/aliases/ubuntu-base
    local current fingerprint recipe candidate metadata disk alias_update
    cat > "$work/base-provision.sh" <<'GUEST'
export DEBIAN_FRONTEND=noninteractive
for source in /etc/apt/sources.list /etc/apt/sources.list.d/*.sources /etc/apt/sources.list.d/*.list; do
    if test -f "$source"; then sed -i 's|http://|https://|g' "$source"; fi
done
apt-get -o Acquire::Retries=2 -o APT::Update::Error-Mode=any update
apt-get -y --no-install-recommends install ca-certificates curl git python3 util-linux
test -x "$(git --exec-path)/git-http-backend"
install -d /etc/snx/hooks
apt-get clean
truncate -s0 /etc/machine-id
GUEST
    recipe=$( { printf '%s\n' "$source"; cat "$work/base-provision.sh"; } | sha256sum)
    recipe=${recipe%% *}
    current=$(incus query "$alias_path" 2>/dev/null || true)
    if [[ -n $current ]]; then
        fingerprint=$(jq -er .target <<< "$current")
        if [[ -f $plan/base-recipe ]]; then
            if [[ $(<"$plan/base-recipe") == "$recipe $fingerprint" ]]; then return; fi
        elif $installed && [[ $installed_tag == v0.1.0 &&
            $recipe == ea1314c6f7bca8766074f23fdf8f105bed8fcd8e1a546faf8b8b1308ee001204 ]]; then
            # v0.1.0 used this recipe and did not record its hash.
            printf '%s %s\n' "$recipe" "$fingerprint" > "$work/base-recipe"
            write_atomic 644 "$work/base-recipe" "$plan/base-recipe"
            return
        fi
    fi

    printf 'Preparing the base image...\n'
    candidate="snx-base-${recipe:0:16}"
    if ! metadata=$(incus query "/1.0/images/aliases/$candidate" 2>/dev/null); then
        disk=$(jq -er '.defaults.disk | strings | select(length > 0)' "$config")
        if incus info snx-build >/dev/null 2>&1; then incus delete --force snx-build; fi
        if ! incus image info snx-source >/dev/null 2>&1; then
            incus image copy "$source" local: --alias snx-source
        fi
        incus init snx-source snx-build --profile snx --storage snxpool --network snxbr0 \
            -c security.nesting=true -c security.privileged=false -c security.guestapi=false \
            -c boot.autostart=false -c limits.memory.enforce=hard -c limits.memory.swap=false </dev/null
        incus config device set snx-build root size="$disk"
        incus config device set snx-build eth0 security.port_isolation=true name=eth0
        incus start snx-build
        incus exec snx-build -- bash -se < "$work/base-provision.sh"
        incus stop snx-build
        incus publish snx-build --alias "$candidate"
        metadata=$(incus query "/1.0/images/aliases/$candidate")
    fi
    fingerprint=$(jq -er .target <<< "$metadata")
    if [[ -n $current ]]; then
        alias_update=$(jq -c --arg target "$fingerprint" '{description, target: $target}' <<< "$current")
        incus query -X PUT -d "$alias_update" "$alias_path"
        incus image alias delete "$candidate"
    else
        incus image alias rename "$candidate" ubuntu-base
    fi
    if incus info snx-build >/dev/null 2>&1; then incus delete snx-build; fi
    if incus image info snx-source >/dev/null 2>&1; then incus image delete snx-source; fi
    printf '%s %s\n' "$recipe" "$fingerprint" > "$work/base-recipe"
    write_atomic 644 "$work/base-recipe" "$plan/base-recipe"
}

update_runner() {
    local binary=/usr/local/bin/snx unit=/etc/systemd/system/snx.service
    if [[ -f $binary ]]; then cp -p -- "$binary" "$work/previous-snx"; fi
    if [[ -f $unit ]]; then cp -p -- "$unit" "$work/previous-unit"; fi
    printf '%s\n' "$tag" > "$work/release-tag"
    printf 'Updating OpenSandboxRunner to %s...\n' "$tag"
    if write_atomic 755 "$work/snx" "$binary" &&
        write_atomic 644 deploy/snx.service "$unit" &&
        systemctl daemon-reload && systemctl restart snx.service && report &&
        write_atomic 644 "$work/release-tag" "$plan/release-tag"; then
        return
    fi

    printf 'OpenSandboxRunner: restoring the previous service after update failure.\n' >&2
    if [[ -f $work/previous-snx ]]; then
        write_atomic 755 "$work/previous-snx" "$binary"
    else
        rm -f -- "$binary"
    fi
    if [[ -f $work/previous-unit ]]; then
        write_atomic 644 "$work/previous-unit" "$unit"
    else
        rm -f -- "$unit"
    fi
    systemctl daemon-reload
    if [[ -f $binary && -f $unit ]]; then systemctl restart snx.service; fi
    fail "Update to $tag failed."
}

installed=false
if [[ -f $plan/complete ]]; then installed=true; fi
arch=$(dpkg --print-architecture)
[[ $arch == amd64 ]] || fail "No OpenSandboxRunner binary for Linux $arch. Use amd64."
asset=snx-linux-amd64

work=$(mktemp -d)
stage=
probe_loop=
cleanup() {
    if [[ -n $probe_loop ]]; then losetup --detach "$probe_loop" || true; fi
    rm -rf -- "$work"
    if [[ -n $stage ]]; then rm -rf -- "$stage"; fi
}
trap cleanup EXIT
trap 'printf "OpenSandboxRunner installation failed at line %s.\n" "$LINENO" >&2' ERR
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l GIT_TERMINAL_PROMPT=0

if ! $installed && ! mountpoint -q /srv/snxpool; then
    truncate -s 1M "$work/loop-check"
    if ! probe_loop=$(losetup --find --show "$work/loop-check" 2>/dev/null); then
        if command -v modprobe >/dev/null; then modprobe loop 2>/dev/null || true; fi
        probe_loop=$(losetup --find --show "$work/loop-check" 2>/dev/null) ||
            fail 'Linux loop devices are required to mount the sandbox quota filesystem.'
    fi
    losetup --detach "$probe_loop"
    probe_loop=
fi

if [[ ! -d $plan ]]; then
    for path in "$image" /srv/snxpool /etc/systemd/system/srv-snxpool.mount \
        /etc/snx/bridge.nft /usr/local/sbin/snx-bridge /etc/systemd/system/snx-bridge.service \
        /etc/systemd/system/incus.service.d/snx.conf /usr/local/bin/snx \
        /etc/snx/snx.json /etc/systemd/system/snx.service /var/lib/snx; do
        [[ ! -e $path && ! -L $path ]] || fail "An existing installation owns $path."
    done
    if getent passwd snx >/dev/null || getent group snx >/dev/null; then
        fail 'The snx account or group already exists.'
    fi
fi

installed_tag=
if [[ -f $plan/release-tag ]]; then installed_tag=$(<"$plan/release-tag"); fi
if ! $installed && [[ -n $installed_tag ]]; then
    tag=$installed_tag
else
    release_url=$(download --head --output /dev/null --write-out '%{url_effective}' \
        "$repository/releases/latest") || fail 'Could not find a published GitHub release.'
    [[ $release_url == "$repository/releases/tag/"* ]] || fail 'No published GitHub release was found.'
    tag=${release_url#"$repository/releases/tag/"}
fi
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'Expected a stable GitHub release tag.'
current_version=
if $installed && [[ -x /usr/local/bin/snx ]]; then
    if ! current_version=$(/usr/local/bin/snx version 2>/dev/null) && [[ $installed_tag == v0.1.0 ]]; then
        current_version=$installed_tag
    fi
fi

if [[ $current_version == "$tag" && $installed_tag == "$tag" && -f /etc/systemd/system/snx.service ]]; then
    printf 'OpenSandboxRunner %s is already installed.\n' "$tag"
    systemctl start incus.service
    prepare_base_image /etc/snx/snx.json
    systemctl start snx.service
    report
    exit
fi

if [[ $current_version == "$tag" ]]; then
    cp -- /usr/local/bin/snx "$work/snx"
else
    release_assets="$repository/releases/download/$tag"
    printf 'Downloading OpenSandboxRunner %s for Linux %s...\n' "$tag" "$arch"
    download --output "$work/SHA256SUMS" "$release_assets/SHA256SUMS" || fail "Could not download checksums for $tag."
    checksum=$(awk -v asset="$asset" 'NF == 2 && $2 == asset { print $1 }' "$work/SHA256SUMS")
    [[ $checksum =~ ^[[:xdigit:]]{64}$ ]] || fail "Expected one SHA-256 checksum for $asset in $tag."
    download --output "$work/snx" "$release_assets/$asset" || fail "Could not download $asset for $tag."
    printf '%s  %s\n' "$checksum" "$work/snx" | sha256sum --check --status || fail "SHA-256 mismatch for $asset in $tag."
fi

if [[ -z ${BASH_SOURCE[0]:-} || -n $source_archive ]]; then
    # Use the release's service and configuration files for streamed installs.
    source_archive=${source_archive:-"$repository/archive/refs/tags/$tag.tar.gz"}
    mkdir "$work/source"
    download "$source_archive" |
        tar -xz --strip-components=1 --no-same-owner --no-same-permissions -C "$work/source"
    cd -- "$work/source"
else
    cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
fi
[[ -f deploy/snx.service && -f deploy/snx.json ]] || fail 'The source files are missing the runner service or configuration.'

if $installed; then
    systemctl start incus.service
    prepare_base_image /etc/snx/snx.json
    update_runner
    exit
fi

printf 'Installing dependencies...\n'
packages=(incus dnsmasq-base nftables iptables iproute2 e2fsprogs jq git curl ca-certificates python3)
apt-get update
apt-get -y --no-install-recommends -o Dpkg::Options::=--force-confold install "${packages[@]}"
systemctl start incus.service

if [[ ! -d $plan ]]; then
    reject_existing 'Firewall table inet snx' nft list table inet snx
    reject_existing 'Network interface snxbr0' ip link show snxbr0
    reject_existing 'Incus pool snxpool' incus storage show snxpool
    reject_existing 'Incus profile snx' incus profile show snx
    reject_existing 'Incus network snxbr0' incus network show snxbr0
    reject_existing 'Incus instance snx-build' incus info snx-build
    reject_existing 'Incus image snx-source' incus image info snx-source
    reject_existing 'Incus image ubuntu-base' incus image info ubuntu-base
    install -d -m 755 /etc/snx
    stage=$(mktemp -d /etc/snx/.install.XXXXXX)
    python3 - "$stage" <<'PY'
import ipaddress as ip
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys


def ip_query(*args):
    return json.loads(subprocess.check_output(["ip", "-j", "-4", *args], text=True))


def one(options, message):
    result = next(iter(options), None)
    if result is None:
        raise SystemExit(message)
    return result


output = Path(sys.argv[1])
addresses = {
    ip.IPv4Address(address["local"]): (interface["ifname"], address["prefixlen"])
    for interface in ip_query("address", "show", "scope", "global")
    for address in interface.get("addr_info", [])
}
route = ip_query("route", "get", "192.0.2.1")[0]
uplink = route["dev"]
server = ip.IPv4Address(route["prefsrc"])
client_rule = client_address = ""
private_lans = [ip.IPv4Network(cidr) for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")]
ssh = os.environ.get("SSH_CONNECTION", "").split()
if len(ssh) == 4:
    try:
        peer, endpoint = map(ip.IPv4Address, (ssh[0], ssh[2]))
    except ip.AddressValueError:
        pass
    else:
        if endpoint in addresses and any(peer in network and endpoint in network for network in private_lans):
            interface, prefix = addresses[endpoint]
            connected = ip.IPv4Network((endpoint, prefix), strict=False)
            if peer in connected and peer not in (endpoint, connected.network_address, connected.broadcast_address):
                if not re.fullmatch(r"[a-zA-Z0-9_.-]+", interface):
                    raise SystemExit("Unsupported LAN interface name.")
                server = endpoint
                client_rule = f'        iifname "{interface}" ip saddr {peer} accept'
                client_address = str(peer)
if server not in addresses or not re.fullmatch(r"[a-zA-Z0-9_.-]+", uplink):
    raise SystemExit("No usable IPv4 address and Internet route were found.")

routes = ip_query("route", "show", "table", "all")
networks = [
    ip.IPv4Network(entry["dst"], strict=False)
    for entry in routes
    if entry.get("dst", "default") not in ("default", "0.0.0.0/0")
]
networks.extend(ip.IPv4Network((address, prefix), strict=False) for address, (_, prefix) in addresses.items())
subnet = one(
    (net for block in ("10.232.0.0/16", "172.30.0.0/16", "192.168.0.0/16")
     for net in ip.IPv4Network(block).subnets(new_prefix=24)
     if not any(net.overlaps(existing) for existing in networks)),
    "No free IPv4 subnet could be found for the sandbox bridge.",
)
gateway = subnet.network_address + 1
listeners = subprocess.check_output(["ss", "-H", "-lntu"], text=True).splitlines()
ports_in_use = {int(line.split()[4].rsplit(":", 1)[1]) for line in listeners if line.strip()}
api_port = one((port for port in (8080, 8081, 18080, 28080) if port not in ports_in_use),
               "No API port is available.")
first_port, last_port = one(
    ((first, last) for first, last in ((31100, 31999), (30000, 30999), (29000, 29999))
     if ports_in_use.isdisjoint(range(first, last + 1))),
    "No publication range is available.",
)

gib = 1024**3
root_free = shutil.disk_usage("/").free // gib
storage_free = shutil.disk_usage("/var/lib").free // gib
keep_disk = min(16, max(1, min(root_free, storage_free) // 10))
pool_size = min(128, (storage_free - keep_disk) * 2 // 3)
same_filesystem = os.stat("/").st_dev == os.stat("/var/lib").st_dev
host_remaining = root_free - (pool_size if same_filesystem else 0)
disk = min(32, pool_size - keep_disk - 1, host_remaining - keep_disk - 1)
if disk < 4:
    raise SystemExit("Not enough disk space to install a sandbox pool while reserving space for the host.")
meminfo = Path("/proc/meminfo").read_text()
available_mib = int(re.search(r"^MemAvailable:\s+(\d+)", meminfo, re.M)[1]) // 1024
memory_max = Path("/sys/fs/cgroup/memory.max")
if memory_max.is_file() and (limit := memory_max.read_text().strip()).isdigit():
    used = int(Path("/sys/fs/cgroup/memory.current").read_text())
    available_mib = min(available_mib, (int(limit) - used) // 1024**2)
keep_ram = min(4096, max(256, available_mib // 5))
ram = min(8192, (available_mib - keep_ram) // 2)
if ram < 512:
    raise SystemExit("Not enough available RAM for the server and a sandbox.")
cpu = min(4, len(os.sched_getaffinity(0)))
cpu_max = Path("/sys/fs/cgroup/cpu.max")
if cpu_max.is_file():
    limit, period = cpu_max.read_text().split()
    if limit.isdigit():
        cpu = min(cpu, max(1, int(limit) // int(period)))

blocked = [
    ip.IPv4Network(cidr) for cidr in
    ("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
     "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16",
     "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3")
]
blocked.extend(ip.IPv4Network((address, prefix), strict=False) for address, (_, prefix) in addresses.items())
values = {
    "SSH_CLIENT_RULE": client_rule,
    "GATEWAY": str(gateway),
    "SERVER_IP": str(server),
    "API_PORT": str(api_port),
    "PORTS": f"{first_port}-{last_port}",
    "UPLINK": uplink,
    "SUBNET": str(subnet),
    "BLOCKED_IPS": ", ".join(map(str, ip.collapse_addresses(blocked))),
}
for name in ("bridge.nft", "snx-bridge"):
    template = (Path("deploy/host") / name).read_text()
    (output / name).write_text(re.sub(r"@([A-Z_]+)@", lambda match: values[match[1]], template))

config = json.loads(Path("deploy/snx.json").read_text())
config.update(listen=f"{server}:{api_port}", port_min=first_port, port_max=last_port,
              gpu_pci="", keep_ram=keep_ram * 1024**2, keep_disk=keep_disk * gib)
config["defaults"].update(cpu=cpu, ram=f"{ram}MiB", disk=f"{disk}GiB", gpu=False)
(output / "snx.json").write_text(json.dumps(config, indent=2) + "\n")
(output / "pool-size").write_text(f"{pool_size}G\n")
(output / "bridge-address").write_text(f"{gateway}/{subnet.prefixlen}\n")
(output / "uplink").write_text(f"{uplink}\n")
(output / "client").write_text(client_address)
PY
    nft -c -f "$stage/bridge.nft"
    printf '%s\n' "$tag" > "$stage/release-tag"
    mv -T -- "$stage" "$plan"
    stage=
fi

printf 'Configuring the sandbox network and storage...\n'
install -d -m 755 /srv/snxpool /etc/systemd/system/incus.service.d
if [[ ! -e $image ]]; then
    (umask 077; set -o noclobber; : > "$image")
fi
filesystem=$(blkid -p -s TYPE -o value "$image" || true)
if [[ -z $filesystem ]]; then
    pool_size=$(<"$plan/pool-size")
    pool_gib=${pool_size%G}
    while ! fallocate -l "${pool_gib}G" "$image"; do
        (( pool_gib > 8 )) || fail 'The disk quota is too small for the sandbox pool.'
        pool_gib=$((pool_gib / 2))
        if (( pool_gib < 8 )); then pool_gib=8; fi
        truncate -s 0 "$image"
        printf 'Trying a smaller sandbox pool of %s GiB.\n' "$pool_gib"
    done
    mkfs.ext4 -q -O project,quota -m 0 -E nodiscard,quotatype=prjquota "$image"
elif [[ $filesystem != ext4 ]]; then
    fail "Unexpected filesystem $filesystem in $image."
fi
pool_gib=$(($(stat -c '%s' "$image") / 1024**3))
jq --argjson pool "$pool_gib" '
    .keep_disk = ([.keep_disk, ($pool / 5 | floor) * 1073741824] | min) |
    .defaults.disk = ([(.defaults.disk | rtrimstr("GiB") | tonumber),
        ($pool - (.keep_disk / 1073741824) - 1)] | min | tostring) + "GiB"
' "$plan/snx.json" > "$work/snx.json"
install -m 644 deploy/host/srv-snxpool.mount /etc/systemd/system/srv-snxpool.mount
install -m 644 "$plan/bridge.nft" /etc/snx/bridge.nft
install -m 755 "$plan/snx-bridge" /usr/local/sbin/snx-bridge
install -m 644 deploy/host/snx-bridge.service /etc/systemd/system/snx-bridge.service
install -m 644 deploy/host/incus-snx.conf /etc/systemd/system/incus.service.d/snx.conf
systemctl daemon-reload
systemctl start srv-snxpool.mount snx-bridge.service incus.service
install -d -m 711 /srv/snxpool/data
if ! incus storage show snxpool >/dev/null 2>&1; then
    incus storage create snxpool dir source=/srv/snxpool/data
fi
if ! incus profile show snx >/dev/null 2>&1; then
    incus profile create snx
fi
if ! incus network show snxbr0 >/dev/null 2>&1; then
    incus network create snxbr0 ipv4.address="$(<"$plan/bridge-address")" ipv4.nat=true ipv6.address=none
fi

prepare_base_image "$work/snx.json"

printf 'Starting snx...\n'
if ! getent passwd snx >/dev/null; then
    useradd --system --user-group --home-dir /var/lib/snx --shell /usr/sbin/nologin snx
fi
install -m 755 "$work/snx" /usr/local/bin/snx
install -o root -g snx -m 640 "$work/snx.json" /etc/snx/snx.json
install -m 644 deploy/snx.service /etc/systemd/system/snx.service
systemctl daemon-reload
systemctl enable --now snx.service
report
touch "$plan/complete"
