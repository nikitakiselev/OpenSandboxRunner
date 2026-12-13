# OpenSandboxRunner

Use the [`snx-runner` skill](.agents/skills/snx-runner/SKILL.md) when working with
OpenSandboxRunner through the `snx` API.

Change the HTTP API, OpenAPI schema, MCP tools, and tests in the same commit.
The contract lives in `internal/snx/openapi.json`. Every operation must have an
MCP tool with the same name. Keep fields, required parameters, defaults, results,
and errors in sync. Cover both transport forms for NDJSON and file transfers in tests.

For local verification on Linux, set `git config core.hooksPath .githooks`.
Before committing, run `go test ./internal/snx -run '^TestContractParity$' -count=1`.
Run `go test -race ./...` on Linux for the full check.
