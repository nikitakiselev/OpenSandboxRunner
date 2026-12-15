# Published ports in Git hooks

SNX passes `SNX_PORTS_JSON` to `post-checkout` and `post-init`.
It is a JSON array with the same fields as `sandbox_inspect.ports`.
Only active ports of the current sandbox are included. With no active
ports the value is `[]`. Each hook sees a fresh snapshot.

Use the publication name and protocol to select an endpoint. Its external
address is `host` and `host_port`. The guest listens on `port`.
