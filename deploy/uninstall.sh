#!/usr/bin/env bash
set -euo pipefail

fail() {
    printf 'OpenSandboxRunner: %s\n' "$*" >&2
    exit 1
}

(( $# == 0 )) || fail 'Usage: uninstall.sh'

if (( EUID != 0 )); then
    command -v sudo >/dev/null || fail 'Uninstallation requires root privileges.'
    if [[ -n ${BASH_SOURCE[0]:-} ]]; then
        exec sudo -n bash "${BASH_SOURCE[0]}"
    fi
    [[ -n ${BASH_EXECUTION_STRING:-} ]] || fail 'Run the streamed uninstaller as root.'
    exec sudo -n bash -c "$BASH_EXECUTION_STRING"
fi

exec 9>/run/lock/snx-install.lock
flock -n 9 || fail 'Another installation or removal is running.'
plan=/etc/snx/install-plan

incus() {
    INCUS_PROJECT=default command incus --force-local "$@"
}

remove_forward() {
    if iptables -w 5 -C FORWARD "$@" -j ACCEPT 2>/dev/null; then
        iptables -w 5 -D FORWARD "$@" -j ACCEPT
    fi
}

remove_runner() {
    if test -f /etc/systemd/system/snx.service; then
        systemctl disable --now snx.service
    fi
    rm -f -- /etc/systemd/system/incus.service.d/snx.conf
    systemctl daemon-reload

    ids=$(incus list --project default --format=json | jq -r '.[] | select(
        .config["user.snx.managed"] == "true" and .config["user.snx.id"] == .name and
        .expanded_devices.root.pool == "snxpool") | .name')
    while IFS= read -r id; do
        if test -n "$id"; then incus delete --force "$id"; fi
    done <<< "$ids"
    if incus info snx-build >/dev/null 2>&1; then incus delete --force snx-build; fi
    for alias in ubuntu-base snx-source; do
        if incus image info "$alias" >/dev/null 2>&1; then incus image delete "$alias"; fi
    done
    if incus profile show snx >/dev/null 2>&1; then incus profile delete snx; fi
    if incus network show snxbr0 >/dev/null 2>&1; then incus network delete snxbr0; fi
    if incus storage show snxpool >/dev/null 2>&1; then incus storage delete snxpool; fi

    uplink=$(<"$plan/uplink")
    subnet=$(python3 -c 'from ipaddress import ip_interface; import sys; print(ip_interface(sys.argv[1]).network)' "$(<"$plan/bridge-address")")
    if test -f /etc/systemd/system/snx-bridge.service; then systemctl stop snx-bridge.service; fi
    remove_forward -i snxbr0 -o "$uplink" -s "$subnet" -p tcp --dport 443
    remove_forward -i "$uplink" -o snxbr0 -d "$subnet" -m conntrack --ctstate ESTABLISHED,RELATED
    if nft list table inet snx >/dev/null 2>&1; then nft delete table inet snx; fi
    if mountpoint -q /srv/snxpool; then systemctl stop srv-snxpool.mount; fi
    if test -d /srv/snxpool; then rmdir /srv/snxpool; fi

    rm -f -- /usr/local/bin/snx /usr/local/sbin/snx-bridge /var/lib/snxpool.ext4 \
        /etc/systemd/system/{snx.service,snx-bridge.service,srv-snxpool.mount} \
        /etc/snx/{snx.json,bridge.nft}
    rm -rf -- /var/lib/snx "$plan"
    if getent passwd snx >/dev/null; then userdel snx; fi
    if getent group snx >/dev/null; then groupdel snx; fi
    rmdir /etc/snx 2>/dev/null || true
    systemctl daemon-reload
}

if [[ -d $plan ]]; then
    remove_runner
    printf 'OpenSandboxRunner removed.\n'
elif [[ -e /etc/snx/snx.json || -e /etc/systemd/system/snx.service || -e /usr/local/bin/snx ]]; then
    fail 'The existing installation is missing the installer state.'
else
    printf 'OpenSandboxRunner is already removed.\n'
fi
