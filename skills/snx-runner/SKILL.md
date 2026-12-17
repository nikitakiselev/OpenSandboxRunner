---
name: snx-runner
description: >-
  Use OpenSandboxRunner when checks need Linux unavailable locally or an
  isolated environment with its own services, database, or ports. Prefer
  local checks when they suffice.
---

# OpenSandboxRunner

## Connect

On a trusted network, use the configured Streamable HTTP server at `/mcp`.
Read tool descriptions and input schemas in the client or via `tools/list`.
For HTTP, use `/openapi.json`. Each `operationId` matches an MCP tool name.

## Choose a template

The installer provides `ubuntu-base`, an Ubuntu 24.04 container image with
Git, curl, and Python 3. Start there for one-off checks with light setup. Use
an existing project image when it has the required stack. Build a project
image when checks repeatedly need a pinned toolchain, large dependencies, or
services such as a database, or when they need a different distribution.

Call `image_list` on the target runner. Pass a listed alias or full fingerprint
as `template` to `sandbox_create`. The field is required even for `ubuntu-base`.
Pin the fingerprint when you need the exact same image across runs.

## Build a project template

On the runner host, use Incus admin access to create a fresh build container
from `ubuntu-base` or a compatible Incus image. Use the runner's storage pool,
profile, and bridge. Run the project's build script to install pinned runtimes
and services. For another base, include `/bin/sh`, GNU coreutils, Git with its
HTTP backend, and `flock`. Keep credentials and live data out of the image.
Initialize each sandbox's own database after it starts.

Clean instance-specific state and stop the build container. Use `incus publish`
with `--alias` to give the image a versioned name in the runner's local Incus
`default` project. For a prebuilt image, use `incus image import` in the same
project. With MCP access alone, ask the runner operator to publish or import
it. Confirm the image in `image_list`, then create a sandbox from it and verify
the required tools and services.

See the Incus guides for [creating images][incus-create] and
[copying or importing images][incus-import].

[incus-create]: https://linuxcontainers.org/incus/docs/main/howto/images_create/
[incus-import]: https://linuxcontainers.org/incus/docs/main/howto/images_copy/

## Manage a sandbox

- Check `runner_info` for capacity. Call `sandbox_create` with the chosen
  template and a TTL such as `1h`. Save `id`, `git_url`, and `expires_at`.
- Find existing sandboxes with `sandbox_list`. Use `sandbox_start` to resume a
  stopped sandbox. `sandbox_stop` interrupts running commands.
- After `sandbox_create` or `sandbox_start`, call `sandbox_wait` with `id` and
  no `sha`. A fresh workspace is ready for a push when its state is `empty`.
  Use `sandbox_inspect` for a snapshot or diagnostics. Do not poll it for
  readiness.
- Use `sandbox_set_ttl` if you need more time. Retrieve outputs before expiry.
  Use `sandbox_remove` when done with a sandbox created for this task, unless
  the user asks to keep it. Remove pre-existing sandboxes only on request.

## Push a Git commit

Set `git_url` to the returned URL and run this from your local Git worktree.

```sh
sha=$(git rev-parse --verify HEAD) &&
  git push "$git_url" HEAD:refs/heads/main
```

Commit uncommitted changes in a separate worktree. Follow-up pushes must
fast-forward. Use another sandbox for diverged history. After a successful
push, call `sandbox_wait` with `id` and the full `sha` from `git rev-parse`.
It waits for that exact commit and its hooks. The default `timeout` is `2m`.
On timeout, check `details.workspace` before deciding whether to wait longer.
The checkout and hooks can still be running.

## Commands, files, and services

- Run commands with `sandbox_exec`. With `sync: true`, MCP returns `execution`
  and `chunks`. HTTP streams NDJSON through the `exit` event.
- Use `sync: false` for long commands. Save the returned ID as `exec_id` and
  poll `sandbox_execution` from `cursor: 0` using each `next_cursor`. Use the
  execution ID to recover results after a disconnect. Check `truncated`,
  `execution.state=completed`, and `execution.exit_code=0`. Report the outcome,
  commit SHA, and output paths when relevant.
- Send source through Git. Upload other files outside the checkout, such as
  to `/tmp`. MCP uses `data_base64` for up to 64 KiB of file data. For larger
  files, use the returned HTTP `PUT` or `GET` URL with raw bytes.
- Check `sandbox_ports` before using `sandbox_publish`. Connect to the active
  publication's `host` and `host_port`.

## Errors and retries

- Read `code`, `message`, `details`, and any `id`. On `busy`, wait for the
  pending operation. On `insufficient_resources`, check runner capacity.
- For a failed workspace, read `workspace.phase` and `workspace.error`. Use
  the execution ID in `workspace.hooks` to read the failed hook's output. Fix
  the cause before calling `sandbox_retry`. On `unknown outcome; stop/start
  before retry`, confirm both the stop and start before retrying.
- After a lost create response, check `sandbox_list`. For a known execution
  ID, check `sandbox_execution`. Confirm the outcome before retrying an
  operation with side effects.
