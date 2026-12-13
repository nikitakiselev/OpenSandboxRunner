# Install OpenSandboxRunner

Run this command on an Ubuntu 24.04 server with systemd and loop devices.

```bash
bash -c 'installer=$(curl -fsSL https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/main/deploy/install.sh) && bash -c "$installer"'
```

The installer requires root or passwordless sudo. It installs Incus from the
Ubuntu package repository, sets up the storage and network needed by `snx`,
builds the base image, and prints the MCP URL. It runs without configuration
prompts.

When run over a direct IPv4 SSH connection on a private LAN, it allows the SSH
client's address to access the API. Otherwise, access is limited to the server.

Run the same command again to resume an interrupted installation. See
[Uninstall](uninstall.md) to remove OpenSandboxRunner.
