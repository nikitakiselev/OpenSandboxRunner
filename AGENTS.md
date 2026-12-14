# OpenSandboxRunner

Use the [`snx-runner` skill](skills/snx-runner/SKILL.md) when using the
OpenSandboxRunner API through `snx`.

Change the HTTP API, OpenAPI schema, CLI, MCP tools, and tests in the same commit.
The contract lives in `internal/snx/openapi.json`. Every operation must have an
MCP tool and an `snc` command with the same name. Keep fields, required
parameters, defaults, results, and errors in sync. Cover both transport forms
for NDJSON and file transfers in tests.

For local verification on Linux, set `git config core.hooksPath .githooks`.
Before a commit, run
`go test ./internal/snx -run '^TestContractParity$' -count=1`.
Run `go test -race ./...` on Linux for the full check.

## Documentation

- Write docs in plain English. Use short sentences and familiar words. Use
  technical terms when they make the meaning clear.
- Wrap prose at 80 characters per line. Keep long links, tables, and commands
  intact when wrapping would break them.
- Give one command users can copy and run. Say what they need to run it. Test
  the exact command the way users will run it before calling it supported.
- Leave out values that differ from one server to another. Let the tool find
  those values and print them when users need them.
- Keep setup and removal steps in the scripts. In the docs, give the command to
  run. Skip lists that repeat what the script does.
- Point readers to the live OpenAPI schema and MCP tool descriptions for API
  details. Link to the official docs for other tools. Keep details that change
  out of this guide.
