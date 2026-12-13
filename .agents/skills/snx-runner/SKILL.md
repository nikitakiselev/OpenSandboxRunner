---
name: snx-runner
description: Use OpenSandboxRunner through snx to create sandboxes, test local Git commits, run commands, transfer files, or publish a service.
---

# OpenSandboxRunner

Use `snx` to choose a sandbox image, deliver a commit through Git, run checks, and retrieve results.

## Connect

Use the configured `snx` MCP server over Streamable HTTP at `/mcp`. Read the tools exposed by the client or discover them with `tools/list`. Check the tool description and input schema before calling it.

For HTTP, use the same runner address and fetch `GET /openapi.json`. Find the operation by its `operationId`, which matches its MCP tool name. Use the live schema for the method, path, request, and response. Use a configured runner on a trusted network.

## Test a commit

1. To reuse a sandbox, get its `id` from `sandbox_list` and check it with `sandbox_inspect`. To create one, check resources with `runner_info` and find an image with `image_list`. Call `sandbox_create` with that `template` and a suitable TTL, such as `1h`. Keep the returned `id`, `git_url`, and `expires_at`.
2. Wait for the sandbox to be `running` and for its initial setup to finish. A fresh sandbox has `workspace.state=empty`. Capture the full SHA and push from the local worktree.

   ```sh
   sha=$(git rev-parse --verify HEAD) &&
     git push "$git_url" HEAD:refs/heads/main
   ```

   To test uncommitted changes, prepare a commit in a separate worktree. Follow-up pushes to the same sandbox must fast-forward. Use a different sandbox for diverged history.
3. After each push, poll `sandbox_inspect` with a delay. Wait for `state=running`, `workspace.state=ready`, and `workspace.active_sha` equal to the full SHA. On a workspace failure, read `workspace.phase` and `workspace.error`. Look up the failed hook's execution ID in `workspace.hooks` and read it with `sandbox_execution`. Correct the cause before calling `sandbox_retry`. If the service reports `unknown outcome; stop/start before retry`, confirm the sandbox stops and starts before retrying. Stopping interrupts running commands.
4. Run checks with `sandbox_exec` and confirm their exit codes. Retrieve requested files before the TTL expires and report the checked SHA, outcome, and output locations. Extend the TTL if the task needs the sandbox longer. Remove a disposable sandbox created for the task when it is finished, unless the user asked to keep it. Remove an existing sandbox only when the user asks.

## Commands, files, and services

- With `sync: true`, MCP returns `execution` and `chunks`. HTTP streams NDJSON ending in an `exit` event. For longer commands, use `sync: false`, save the returned ID as `exec_id`, and use `sandbox_execution` with `cursor: 0` followed by each `next_cursor`. Check `truncated` and confirm both `state: completed` and `exit_code: 0`. After a stream disconnect, recover the result by ID.
- Deliver source code through Git. For other uploads, use an existing directory outside the managed checkout, such as `/tmp`. MCP transfers up to 64 KiB of raw file data inline as `data_base64`. For larger transfers, follow the returned HTTP `PUT` or `GET` URL and transfer raw bytes. Downloading over HTTP also returns raw bytes.
- Check `sandbox_ports` for an existing service publication. If needed, create one through `sandbox_publish` and use the `host` and `host_port` from the active publication.

## Errors and retries

Read `code`, `message`, `details`, and any returned `id`. On `busy`, check the sandbox and wait for the pending operation. On `insufficient_resources`, compare requested and available resources. If a create response was lost, check `sandbox_list` for the sandbox before retrying. When an execution ID is available, check it through `sandbox_execution`. Establish the outcome of commands with side effects before retrying.
