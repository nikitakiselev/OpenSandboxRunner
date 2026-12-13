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

remove_sandboxes() {
    local ids id alias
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
}

remove_forward_rules() {
    if ! command -v iptables >/dev/null; then return; fi
    # Identify the two rules installed by snx-bridge without reading installer state.
    python3 - <<'PY'
import shlex
import subprocess

iptables = ["iptables", "-w", "5"]
for line in subprocess.check_output(iptables + ["-S", "FORWARD"], text=True).splitlines():
    rule = shlex.split(line)
    args = rule[2:]
    if rule[:2] != ["-A", "FORWARD"] or len(args) % 2:
        continue
    options = dict(zip(args[::2], args[1::2]))
    if len(options) * 2 != len(args) or options.get("-j") != "ACCEPT":
        continue
    outbound = (
        set(options) in ({"-s", "-i", "-o", "-p", "--dport", "-j"},
                         {"-s", "-i", "-o", "-p", "-m", "--dport", "-j"})
        and options["-i"] == "snxbr0" and options["-p"] == "tcp"
        and options.get("-m", "tcp") == "tcp" and options["--dport"] == "443"
    )
    inbound = (
        set(options) == {"-d", "-i", "-o", "-m", "--ctstate", "-j"}
        and options["-o"] == "snxbr0" and options["-m"] == "conntrack"
        and set(options["--ctstate"].split(",")) == {"ESTABLISHED", "RELATED"}
    )
    if outbound or inbound:
        subprocess.run(iptables + ["-D", "FORWARD", *args], check=True)
PY
}

remove_runner() {
    if test -f /etc/systemd/system/snx.service; then
        systemctl disable --now snx.service
    fi
    rm -f -- /etc/systemd/system/incus.service.d/snx.conf
    systemctl daemon-reload

    if command -v incus >/dev/null && systemctl cat incus.service >/dev/null 2>&1; then
        remove_sandboxes
    fi
    if test -f /etc/systemd/system/snx-bridge.service; then systemctl stop snx-bridge.service; fi
    remove_forward_rules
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

for path in /etc/snx /usr/local/bin/snx /usr/local/sbin/snx-bridge /var/lib/snx /var/lib/snxpool.ext4 \
    /etc/systemd/system/{snx.service,snx-bridge.service,srv-snxpool.mount,incus.service.d/snx.conf}; do
    if [[ -e $path || -L $path ]]; then
        remove_runner
        printf 'OpenSandboxRunner removed.\n'
        exit
    fi
done
printf 'OpenSandboxRunner is already removed.\n'
