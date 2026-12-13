# OpenSandboxRunner acceptance testing

Use a dedicated test host running `snx` with an empty sandbox list. The `faults`
step stops `snx` for six seconds to test TTL expiry. The Mac and the host must
reach the API and published ports, including TCP 31996 and 31997. Guests must
reach DNS and HTTPS at example.com. Connections from guests to the LAN, including
`192.168.88.123:22`, should time out.

The test host must be able to connect to the Homelab gateway's control TCP port.
Before testing isolation, the host checks that port without sending data and
checks the proxy for sandbox B. Sandbox B fetches its own HTTP marker over the
Incus network. Connections from A to those targets and the API should time out.
The example gives each sandbox 8 GiB of RAM and 32 GiB of disk. Specify RAM in
whole GiB. Keep an additional 12 GiB of disk and 8 GiB of RAM above the host reserve.

## Test procedure

1. On Linux, as root, check the two local images. `ubuntu-base` needs Bash, Git
   with its HTTP backend, Python 3, systemd, and curl. `ubuntu-docker` also needs
   Docker Compose and the loaded `snx-python:local` image with Python, fallocate,
   and EGL/GL libraries. For GPU tests, nested Docker needs NVIDIA CDI and
   nvidia-smi. The host script requires incus, jq, openssl, and curl.

   ```bash
   export SNX_URL=http://192.168.88.68:8080
   bash acceptance/host.sh prepare
   ```

   Save the printed fingerprint and APP. The script publishes a copy of
   `SOURCE_IMAGE` (defaults to `ubuntu-docker`) with hooks and local bare
   repositories named dep and leaf. A hook in the test image allows the
   `file://` protocol for one test-submodule Git command. Use the repository
   supplied by the script. It removes its temporary build container automatically.

2. Run this command on the Mac with the APP value from step 1. Git, jq, and curl
   must be available.

   ```bash
   bash acceptance/run.sh http://192.168.88.68:8080 ubuntu-base "$APP"
   ```

   To verify that the check can fail, pass `ubuntu-docker` in place of APP. The
   HTTP marker check should fail. For a standard run, wait for `Waiting for checked`
   and copy the printed export with the sandbox IDs to Linux. Both Linux
   checkpoints time out after 180 seconds each. Prepare the checker ahead of time.

3. On Linux, run these checks for HTTP/MCP, UDP, isolation, and races from the
   module root.

   ```bash
   SNX_URL=http://192.168.88.68:8080 go run ./acceptance
   ```

   If the host lacks Go, build the checker in advance with
   `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o check ./acceptance` and run
   `./check` with the same environment variables. The checker needs access to
   the Incus operation list. On success it writes A's ID to
   `/opt/test/checked` inside B. The Mac updates Compose through exec, then
   tests an unavailable revision and initialization retry on a third sandbox.
   The service mounts a stable directory outside the checkout. The script
   resolves `/workspace` again and recreates the container after an update.

4. After `Ready for faults and verify`, run both commands on Linux.

   ```bash
   bash acceptance/host.sh faults && bash acceptance/host.sh verify
   ```

   Save stdout with versions, PCI information, timestamps, and frame SHA-256
   hashes. Rendering runs before and after the fault checks. Expect a SKIP on
   hosts without a GPU. The disk overflow check uses a separate 3 GiB sandbox.
   Before stopping the daemon, the script checks that only A, B, and its own TTL
   sandbox exist. It checks that `snx` remains stopped and the TTL sandbox
   remains in Incus before and after expiry. After `snx` starts, the sandbox
   should disappear from the API and Incus.

5. Wait for `run.sh` to finish on the Mac. After the verify signal, it deletes
   A, checks B's response and volume, and removes its sandboxes. Confirm their
   IDs are absent from `incus list`, active SQLite tables, and the API listing.
   The retired ID table retains the IDs to prevent reuse. Remove the test image
   by its saved fingerprint with `incus image delete`. Run `go test -race ./...`
   again on Linux.
