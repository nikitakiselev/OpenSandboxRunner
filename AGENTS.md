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

## Documentation

- Write documentation in English. Document one supported, copy-pasteable procedure and its actual prerequisites. Verify the exact command through its normal entry point before presenting it as working.
- Keep machine-specific values out of the documentation, including IP addresses, usernames, interfaces, ports, and resource sizes. Let the software discover them and print any values the user needs.
- Keep installation and removal logic in the scripts. Document the command to run and avoid duplicating its steps or inventory of resources.
- Refer to the live OpenAPI schema and MCP tool descriptions for API details. Link to maintained upstream documentation for third-party tools. Avoid copying details that can change independently of this repository.
