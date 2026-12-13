# OpenSandboxRunner — disposable Linux sandboxes

December 13, 2026 · Draft MVP specification

The coordinating agent develops in a local Git worktree on a MacBook. When a
commit is ready to test, the agent creates a clean sandbox on an Ubuntu PC,
pushes the commit, and inspects the result. It can update the source and reuse
build caches throughout the task. The next task gets a new instance from the
image. Two concurrent tasks can use the same internal ports, keep separate data,
and share a GPU.

## Product scope

The MVP covers the `snx` utility and its verification in independent test
environments. LegacySentry 2 integration, a long-lived ls-lab image, and changes
to Compose and project commands are future work. Prepared Incus images and a
test Git repository are sufficient for acceptance.

`snx` manages environments, code delivery, commands, files, resources, and
ports. The coordinator handles testing, review, and release decisions. Project
catalogs, cross-task mirrors, pull requests, merges, execution agents, OpenCode,
prompts, and model management are outside the MVP. The MacBook holds source and
history. Intermediate changes are ordinary commits. The project sets any
worktree cleanliness rules before a push. Only pushed commits reach `snx`.

The first version targets one owner and a trusted home network. One Linux host
runs one Go process, `snx daemon`, under systemd. The MacBook needs Git and either
an MCP client or curl. Dedicated management clients, host SSH, a web UI, TLS,
authentication, external network support, scheduling, and lease pools are
outside the MVP. Access to the HTTP port allows code reads, command execution,
and sandbox deletion. The API listens on a configured LAN address. The examples
use `192.168.88.68:8080`.

### Comparison with GitHub Actions

| Capability | GitHub Actions | OpenSandboxRunner |
|---|---|---|
| Environment | Runner for a job | LXC for a task |
| Base image | For example, ubuntu-latest | Incus image such as ubuntu-base |
| Step sequence | YAML workflow | Coordinator follows project instructions and command results |
| Code delivery | actions/checkout | Git push from the MacBook, checkout in the sandbox |
| Command execution | run step | HTTP API and MCP |
| Resources | Runner configuration | CPU, RAM, disk, and shared GPU access |
| Artifacts | actions/upload-artifact | HTTP download |
| Lifetime | Usually one job on a GitHub-hosted runner | Until deletion or TTL expiry |
| Repeat a check | Follow-up step or new run | Agent can repeat it in the same environment |

## Alternatives considered

- Incus and unprivileged LXC provide system containers, storage, networking,
  nested Docker, and shared GPUs. Guests share the host kernel. The trust
  model assumes projects owned by the operator.
- Docker with Sysbox retains the Docker API on the host. It requires a separate
  runtime and coordination of nested Docker storage with the shared quota.
- KVM and microVMs provide separate kernels with higher resource costs.
  Two sandboxes need simultaneous access to one consumer RTX 3060.
- The previous lab reused slots. Its rsync exclusions, persistent databases,
  and builds made it hard to reproduce the initial state. Git Bundle over HTTP
  would require staging and removing temporary files. Git Smart HTTP supports
  normal pushes and sends missing objects on follow-up iterations.
- Build the image with dependencies prepared. A snapshot of a built main branch
  makes first startup faster but includes binaries that need invalidating.
  Incus already provides image management for `snx`.

## Typical workflow

1. The coordinator selects an available local Incus image. It checks resources
   with `runner_info` and creates a sandbox with `sandbox_create`.
2. `snx` reserves resources, creates and starts the container, sets up port
   publications and Git receive, and runs an optional `post-create` hook. It
   returns a stable ID, Git URL, and actual service addresses.
3. The coordinator pushes from its worktree with
   `git push http://192.168.88.68:8080/git/sbx-a7f3b2.git HEAD:refs/heads/main`.
   The local branch can have any name, and a shared worktree remote is optional.
4. `snx` prepares the checkout, runs hooks, and exposes status through
   `sandbox_inspect`. The coordinator waits for `ready` and its full SHA.
   The image can start project services automatically on first delivery.
5. The agent checks services at their published addresses and runs commands
   inside LXC. It commits fixes on the MacBook and pushes again. For follow-up
   revisions, it explicitly starts incremental builds and checks through `sandbox_exec`.
6. The agent retrieves any results it needs and deletes the sandbox. TTL expiry
   cleans up forgotten sandboxes.

## Architecture

OpenAPI defines the HTTP contract. MCP uses Streamable HTTP at `/mcp` and calls
the same application layer as HTTP, with shared validation and errors. The Go
Incus client uses a local Unix socket. Each container has its own Docker
daemon. The physical host's Incus and Docker sockets stay on the host.

The following contract details, defaults, and recovery rules are MVP proposals
unless a decision is already stated above.

SQLite on the host stores IDs, names, image fingerprints, configuration,
reservations, UTC timestamps, ports, SHAs, hook and command states, and references
to bounded logs. The Incus labels `user.snx.managed` and `user.snx.id` allow
reconciliation on startup. Files, Git objects, Docker, containerd, databases, and
caches belong to their individual LXC containers.

### Images and provisioning

The operator creates and updates images through Incus. `snx` lists local
container images, resolves the supplied alias to a fingerprint, and records
the fingerprint for each sandbox. Use a configured pool and managed bridge.
Before startup, check Incus capabilities, quotas, and any requested GPU.
Use `security.nesting=true` and `security.privileged=false`. Probe command
readiness through exec. Image hooks own checks of Docker and image-specific
services. A sandbox can run without a Git push.

The container and workspace states are independent.

| Field | Values |
|---|---|
| `state` | creating, running, stopping, stopped, starting, deleting, failed |
| `workspace.state` | empty, preparing, initializing, ready, failed |
| `execution.state` | running, completed, failed, interrupted |

`running / empty` supports arbitrary commands. `ready` confirms the checkout
and required hooks. After a repeat push, separately verify which binaries are
running. `post-create` runs once during creation. Hook failures leave the
sandbox available for diagnosis and explicit retry. Resource allocation
failures before container readiness trigger rollback. Names are unique until
deletion. Operations use stable IDs that are never reused.

### Git delivery and hooks

Each sandbox has an empty bare repository. Use Git's standard
`git-http-backend` with receive-pack enabled for that repository. Run Git in LXC
through Incus exec with streaming I/O. Accept only fast-forward updates of
`refs/heads/main`. Rewritten history requires a new sandbox. Serialize
delivery, checkout switching, and command execution within a sandbox. While an
operation holds the workspace, reject conflicts before changing refs. Status,
logs, and deletion remain available.

A successful push confirms receipt of objects and the updated ref. Builds may
take minutes. `snx` starts preparation automatically. Inspect reports
`requested_sha`, `active_sha`, phase, time, and error. Git post-receive cannot
undo a successful push. On startup, reconcile the accepted ref with SQLite so
a restart between receipt and preparation preserves pending deliveries. Retry
can resume preparation for the same SHA after a failure. A successful
initialization runs only once.

The image provides executable files in `/etc/snx/hooks/`. Missing hooks are
skipped. `snx` supplies the sandbox ID, checkout path, and SHA when available
through environment variables. It records stdout, stderr, and exit status.
Hooks run within LXC.

1. `post-create` runs after system startup and before exposing the Git endpoint.
2. Prepare each new SHA in a separate clean checkout on the same disk. Run
   `post-checkout` there and verify the SHA, permissions, deletions, symlinks,
   and cleanliness of tracked files. On failure, keep the old checkout active.
   Switch `/workspace` atomically to the prepared revision. Remove superseded
   versions when the container is confirmed stopped or deleted. Docker may
   still use old directories while the container is running. Count all
   checkouts toward its quota. Share Git objects between revisions in the same
   sandbox when possible. If space runs out, report that stop/start can remove
   superseded versions. After a daemon restart, prune old versions only for
   containers confirmed stopped.
3. `post-init` runs in `/workspace` after the first successful checkout. If it
   fails, keep the checkout available, record the failure, and allow retry.
   Each new SHA triggers initialization until one attempt succeeds. Hooks must
   tolerate partially completed attempts. An unknown outcome after a crash
   requires explicit retry. Later deliveries run only `post-checkout`.

Images that support submodules run `git submodule sync --recursive` and
`git submodule update --init --recursive` in `post-checkout` and verify the pinned
revisions. The sandbox must reach the sources for those commits. The push
transfers unpublished commits in the main repository. A local submodule commit
must be published to a reachable remote before the sandbox can fetch it. Report
the path and SHA when a dependency is missing. Keep mutable build files, logs,
and databases outside the source tree. Deployment commands should resolve the
current revision path again and recreate bind mounts whenever it changes.
Running Docker containers retain their existing mounts when a symlink changes.
To start services after stop/start, point autostart, data, and artifacts at
stable paths outside superseded checkout directories.

## Management contract

HTTP paths are relative to `/api/v1`. Here `S` means `/sandboxes/{id}`.
The two transports share field and error semantics.

| HTTP | MCP | Purpose |
|---|---|---|
| GET /info | runner_info | Capacity, defaults, GPUs, version, and sandbox count |
| GET /images | image_list | Aliases, fingerprints, and port publication metadata |
| POST /sandboxes | sandbox_create | Create and initialize a sandbox |
| GET /sandboxes | sandbox_list | List sandboxes and expiration times |
| GET S | sandbox_inspect | Configuration, states, hooks, URLs, ports, and SHAs |
| POST S/start, POST S/stop | sandbox_start, sandbox_stop | Start and stop |
| DELETE S | sandbox_remove | Remove |
| PATCH S/ttl | sandbox_set_ttl | Set TTL from now or disable expiry with zero |
| POST S/retry | sandbox_retry | Retry failed workspace preparation |
| POST S/exec | sandbox_exec | Run a command |
| GET S/executions/{exec_id} | sandbox_execution | Read status and output from a cursor |
| GET S/ports | sandbox_ports | List active and reserved publications |
| POST S/ports | sandbox_publish | Add a publication |
| DELETE S/ports/{port_id} | sandbox_unpublish | Remove a publication |
| PUT S/files, GET S/files | sandbox_upload, sandbox_download | Write or read a file by path |

HTTP streams raw file bytes. Writes use a temporary file and an atomic rename.
MCP transfers small files as base64 and returns an HTTP method and URL for
larger files. Upload callers provide bytes from the local file. Create and
inspect return the separate Git Smart HTTP endpoint at `/git/{id}.git`.
File paths are scoped to the container filesystem. Block direct uploads to
managed Git directories and checkouts.

The contract test compares OpenAPI operation IDs with MCP `tools/list` and
checks input schemas, required fields, defaults, and output schemas including
binary adapters. Record the parity rules in AGENTS.md and run the test at
pre-commit and in CI. Change both interfaces together.

### Create request example

```json
{
  "name": "vip-menu",
  "template": "ubuntu-docker",
  "cpu": 4,
  "ram": "8GiB",
  "disk": "32GiB",
  "gpu": true,
  "ttl": "24h",
  "publish": []
}
```

`template` is required. The server can generate a name. The proposed CPU, RAM,
and disk defaults match the example and can be changed in the host's `snx`
configuration. GPU access is off by default. Errors include `code`, `message`,
`details`, and an ID when available. HTTP uses 400 for invalid parameters,
404 for a missing resource, 409 for conflicts, and 503 when Incus is unavailable.
The `insufficient_resources` error includes requested and available resources.
Create returns the ID when the sandbox can accept a push or reaches a
diagnosable `post-create` failure.

### Commands

```json
{"command":"make test","workdir":"/workspace","env":{},"sync":true}
```

A command is a shell string executed in LXC without an interactive terminal.
Defaults are `/workspace`, no additional environment entries, and `sync: true`.
Create the empty workspace before the first checkout. Synchronous HTTP returns
NDJSON with the execution ID, separate stdout and stderr chunks, and a final
exit code. Synchronous MCP waits and returns the ID and bounded output.
With `sync: false`, both return the ID and state immediately. Results remain
available until sandbox deletion and include an output truncation indicator.
Hooks share this result format. A nonzero exit is separate from transport
failure. Disconnecting the client leaves the command running.

`snx` keeps its Incus connection independent of the HTTP client. Subscribe to
completion when launching and persist the result promptly because completed
Incus operations expire quickly. Background jobs may write their output to
files for later retrieval. If observation is lost, reconcile active operations
and mark an unrecoverable result interrupted. Do not retry commands automatically.
Block checkout switching until the process has terminated or the sandbox has
stopped. The MVP admits one external command at a time per sandbox.
Project tooling can start long-lived services in the background, for example
with `docker compose up -d`.

### Networking and named ports

Use a dedicated IPv4 Incus bridge with DHCP and NAT outside the LAN and Docker
subnets. Enable port isolation on all sandbox NICs. Check forwarding rules when
the host runs Docker. Block access from the bridge to the management API, peers,
and the home network, including routes through published ports. DNS and HTTPS
allow access to external dependencies. The host operator sets any exceptions.

At provisioning time, configure the bridge, NAT, input and forwarding rules,
and Docker compatibility. `snx` verifies the managed bridge and profile,
enables per-instance port isolation, and manages its own proxies. Host network
tests cover the system firewall. The MacBook reaches `snx` at the host's LAN
address. The home router provides DHCP for the host.

Proposed Incus image properties:

```yaml
user.snx.port.web: "8000/tcp"
user.snx.port.metrics: "8125/udp"
```

Merge the image's optional list of ports with the create request's `publish`
field. A request can be `{"name":"web","port":8000,"protocol":"tcp","host_port":0}`.
The name is optional. A missing or zero host port selects a free port within
the configured range. Return the ID, name, host address, both ports, protocol,
and state. TCP and UDP are independent. Identical repeated requests are
idempotent. Return an error for a name conflict or an occupied explicitly
requested port. For automatic assignment, reserve the address, protocol, and
port and create an Incus proxy. Select a different port on collision. Bind on
the configured LAN address. Support changes without restarting the sandbox.
Stopping preserves assignments. Starting checks availability again. Roll back
partially created publications on failure.

### Resources and removal

CPU limits describe logical processors and allow overcommit. RAM limits are
hard with an explicit swap policy. The disk quota covers the full root
filesystem, including Docker, containerd, and service data. Prefer ext4 with
working project quotas. Separate writable host mounts are outside the MVP.
Sandboxes share a selected GPU without a guaranteed share of VRAM.

Count RAM limits for running and creating sandboxes and disk quotas for all
existing sandboxes. Check actual RAM and disk free on the host and in the pool.
Available budget is the lower of remaining reservations and actual free
capacity after the host reserve. Count used bytes once. Shared pools use their
backing filesystem capacity. The proposed host reserve is 4 GiB of RAM and
30 GiB of disk, configurable. Check and write reservations in a single
transaction, including concurrent creates and starts. Return insufficient
resource errors immediately. Stop releases CPU and RAM reservations. Start
checks them again and retains stored data and successful one-time hooks.

Support manual removal and TTL. The proposed TTL is 24 hours from creation.
Zero disables expiry. Stopping or using a sandbox leaves the deadline unchanged.
Store `expires_at` in UTC. On expiry, reject new commands, allow a bounded
shutdown for running operations, and remove the container and its port
publications, Git data, temporary files, and results. Removal is idempotent.
On partial failure, keep the sandbox in `deleting` and retry. Release resources
after confirmed cleanup. Reconcile overdue sandboxes, pending work, and Incus
IDs and labels after a restart. Limit cleanup to managed resources.

## Acceptance criteria

1. From a MacBook, create two unprivileged LXC sandboxes from one image on a
   prepared Incus host. Push different local commits from a test Git repository
   without SSH, GitHub access, or a local `snx` installation. On first push,
   `post-init` starts a test Compose service in each sandbox. Each service
   returns its own revision marker and has a separate volume.
2. Verify identical internal ports, different published addresses, TCP and UDP,
   and isolation from sibling sandboxes and the management API. Delete A and
   check that B still serves its own data. On a GPU host, run simultaneous
   hardware renders on the same card through nested Docker. Check the renderer
   and output in each sandbox.
3. Push a revision that adds, changes, and removes files. Compare the SHA,
   tree, and submodules against a reachable test remote. Confirm `post-init`
   ran once. Explicitly update the service via exec and verify its new marker.
   A failed `post-checkout` leaves the previous checkout active. A failed
   `post-init` exposes its logs and can be retried in place.
4. Test concurrent requests for the last available RAM and port, disk quota
   exhaustion, rollback after partial creation, stop/start, and TTL expiry
   during inactivity and after a restart. Deleting and recreating a sandbox
   with the same name produces a fresh instance with fresh data and keys.
5. Test synchronous and asynchronous execution, separate output streams,
   nonzero exit status, client disconnects, and reading results after the
   Incus operation ends. Compare HTTP and MCP. With a base image without hooks,
   test exec before Git delivery, file transfer, and publishing a port after
   the application starts.

The implementation selects Go libraries, packages, tables, and buffering.
Include kernel, Incus, Docker, and NVIDIA Toolkit versions in acceptance results.

## Appendix: Incus feasibility for LegacySentry 2

### Experiment on December 13, 2026

On Ubuntu 24.04 with Incus 6.0.0, Docker 29.1.3 ran inside two unprivileged LXC
containers provisioned at 4 CPUs, 8 GiB of RAM, and 32 GiB of disk each. Both
Compose stacks used local images and seed data and reached healthy. Both
clients ran de_dust2_2x2 concurrently with conn=active, GL_RENDERER RTX 3060,
and approximately 399 MiB of VRAM each. They produced distinct 1280×720 frames.
The experiment covered Harness commands, noVNC over WebSocket from the MacBook,
UDP through host loopback, quota enforcement, exec returning 17, and deleting
one container while the other continued. Clean client builds took 430 and
432 seconds. Unchanged rebuilds took 5 and 6 seconds. These timings are
observations from the test.

The original Compose configuration required adaptation. Docker's bridge
encountered an AppArmor/runc restriction, so the stacks used each LXC container's
network with distinct client and server ports and an eth0 IP. NVIDIA legacy
mode could not find a path in procfs. CDI with the EGL descriptor
`10_nvidia.json` provided hardware rendering. Without that descriptor, EGL
used llvmpipe even though nvidia-smi worked. Bridge forwarding rules were
required. The test infrastructure was removed. The experiment used copies of
the seed data. Complete Git delivery and the unmodified Compose stack using
a permanent ls-lab image remain future LegacySentry 2 integration work.
