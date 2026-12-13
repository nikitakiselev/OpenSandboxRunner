# Uninstall OpenSandboxRunner

Run this command on the server. It removes `snx`, its sandboxes, and its state.

```bash
bash -c 'uninstaller=$(curl -fsSL https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/main/deploy/uninstall.sh) && bash -c "$uninstaller"'
```

Remove the `snx` entry from your MCP client.

## Remove Incus

If you installed Incus exclusively for OpenSandboxRunner, remove its Ubuntu
packages separately. See the [Incus documentation for Ubuntu](https://linuxcontainers.org/incus/docs/main/installing/#ubuntu)
and [Ubuntu's instructions for purging packages](https://documentation.ubuntu.com/security/common-mistakes/unnecessary-packages/#purging-packages).
