# OpenSandboxRunner

OpenSandboxRunner runs disposable Linux sandboxes. Use `snc`, MCP, or HTTP to run
commands, publish ports, and transfer files. Push commits to a sandbox with Git.

## Table of contents

- [Install](#install)
- [Update](#update)
- [Uninstall](#uninstall)
- [Use the CLI](#use-the-cli)
- [Configure MCP](#configure-mcp)
  - [OpenCode](#opencode)
  - [Codex](#codex)
- [Agent skill](#agent-skill)
- [Releases](#releases)

## Install

On Ubuntu 24.04 (amd64) with Bash, `curl`, systemd, and loop devices,
run this as root or as a user with passwordless `sudo`.

```bash
bash -c 'installer=$(curl -fsSL https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/main/deploy/install.sh) && bash -c "$installer"'
```

Use the printed MCP URL to [configure your client](#configure-mcp). See the
[server access and recovery guide](docs/host.md) for details.

## Update

Run the [same install command](#install). It compares `snx version` with the
latest release, downloads the binary when the versions differ, and restarts
`snx` after an update. It rebuilds the `ubuntu-base` Incus image when the recipe
changes or the image is missing. Existing sandboxes keep their images and data.

## Uninstall

Run this on the server with Bash and `curl`, as root or as a user with
passwordless `sudo`. It removes the runner, its configuration, and all its
sandboxes and their files.

```bash
bash -c 'uninstaller=$(curl -fsSL https://raw.githubusercontent.com/nikitakiselev/OpenSandboxRunner/refs/heads/main/deploy/uninstall.sh) && bash -c "$uninstaller"'
```

Remove the `snx` entry from your MCP client. See the
[removal guide](docs/uninstall.md) if you also want to remove Incus.

## Use the CLI

From the repository root, run `go install ./cmd/snc` with Go installed.
Add Go's bin directory to your `PATH` to run `snc` by name.
Set `SNX_URL` to the runner's base URL, dropping `/mcp` from the URL printed
by the installer. You can also pass `--url` before a command.

```bash
snc runner_info
snc sandbox_create --template ubuntu-base
snc sandbox_exec --id "$SANDBOX_ID" --command 'uname -s'
```

Set `SANDBOX_ID` to the `id` returned by `sandbox_create`. Run `snc --help` to
list commands and `snc COMMAND --help` to see their flags. Command names match
the MCP tools and flag names match the API fields. Pass arrays and objects as
JSON. The runner applies its defaults to omitted flags.

`sandbox_exec` streams NDJSON by default. Pass `--sync false` to start the
command in the background and read its output with `sandbox_execution`.
File commands use standard input and output for file data.

```bash
snc sandbox_upload --id "$SANDBOX_ID" --path /tmp/report.bin < report.bin
snc sandbox_download --id "$SANDBOX_ID" --path /tmp/report.bin > report-copy.bin
```

## Configure MCP

Run the client from a computer that can reach the runner. Replace `MCP_URL`
below with the full MCP URL printed by the installer, including `/mcp`. After
setup, ask your client to call `runner_info` and `image_list` through `snx`.
You should see the runner's capacity and the `ubuntu-base` image.

### OpenCode

With OpenCode 2, run this from your project root.

```bash
opencode mcp add snx --url 'MCP_URL'
```

See the [OpenCode MCP guide](https://opencode.ai/docs/mcp-servers/).

### Codex

Add this to `.codex/config.toml` in your project root. Codex loads this file
when you trust the project.

```toml
[mcp_servers.snx]
url = "MCP_URL"
```

See the [Codex MCP guide](https://developers.openai.com/codex/mcp).

## Agent skill

The [`snx-runner` skill](skills/snx-runner/SKILL.md) shows your coding agent how
to create and remove sandboxes, run commands inside them, transfer files, and
publish ports, etc. You need Node.js with `npx` and Git. Run this from your
project root.

```bash
npx skills add nikitakiselev/OpenSandboxRunner --skill snx-runner
```

Ask your agent to use `snx-runner` to create a sandbox, run `uname -s` inside
it, and remove it when finished.

## Releases

Download the Linux amd64 binary and its SHA-256 checksum from
[GitHub Releases](https://github.com/nikitakiselev/OpenSandboxRunner/releases).

Release Please prepares a PR with the next version and `CHANGELOG.md`. Use
Conventional Commits in PR titles and commits on `main`. `fix:` bumps the
patch version, `feat:` bumps the minor version, and `!` or a `BREAKING CHANGE:`
footer bumps the major version. Use `docs:` for documentation-only changes.

Enable **Allow GitHub Actions to create and approve pull requests** in the
repository's Actions settings. Approve the workflow runs on the bot PR, review
the changelog, and merge when ready. The Release workflow builds from the tag
and publishes the draft after verifying the binary and checksum.

If publication fails, re-run the failed jobs. To rebuild an existing draft,
open **Actions → Release → Run workflow**, select `main`, and enter its tag.
