# Server access and recovery

The [installer](../README.md#install) compiles `snx` and builds the base sandbox
image on the server. It prints the MCP and OpenAPI URLs once the runner is
ready. If installation stops early, run the installer again to resume it.

## Connect after installation

If the installer printed `LAN access`, use an MCP client on the computer at
that address. If it printed `Access is limited to the server itself`, use a
client running on the server.

Follow the [MCP setup for OpenCode or Codex](../README.md#configure-mcp). For
another MCP client, add the printed URL as a Streamable HTTP server. Read the
tool descriptions in your client for arguments and results.

For HTTP requests, open the OpenAPI URL printed by the installer.
