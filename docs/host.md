# Server access and recovery

The [installer](../README.md#install) downloads `snx` from the latest published
GitHub release and checks its SHA-256 checksum. It builds the base sandbox
image on the server and prints the MCP and OpenAPI URLs when the runner is
ready. Run the same command to resume an interrupted installation or update a
completed one. Updates preserve the server configuration and existing sandboxes.

## Connect after installation

If the installer printed `LAN access`, use an MCP client on the computer at
that address. If it printed `Access is limited to the server itself`, use a
client running on the server.

Follow the [MCP setup for OpenCode or Codex](../README.md#configure-mcp). For
another MCP client, add the printed URL as a Streamable HTTP server. Read the
tool descriptions in your client for arguments and results.

For HTTP requests, open the OpenAPI URL printed by the installer.
