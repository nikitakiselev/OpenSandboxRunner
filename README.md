# OpenSandboxRunner

OpenSandboxRunner runs disposable Linux sandboxes for testing local Git commits.
Its `snx` utility exposes an HTTP API and MCP tools for delivering code, running
commands, publishing ports, and retrieving files.

```bash
bash -c 'installer=$(curl -fsSL https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/main/deploy/install.sh) && bash -c "$installer"'
```

- [Install on Ubuntu](docs/host.md)
- [Uninstall](docs/uninstall.md)
- [Agent skill](.agents/skills/snx-runner/SKILL.md)

The running server serves its OpenAPI schema at `/openapi.json`.
