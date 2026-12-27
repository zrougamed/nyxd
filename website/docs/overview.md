---
id: overview
title: Overview
slug: /
---

# nyxd

`nyxd` runs OCI containers and Compose stacks on a Linux host. It starts each container with `crun` and needs
no Docker, Podman or containerd. `nyx` is its command-line client.

## What you get

- Networking built into the daemon, with optional CNI plugins.
- Compose stacks with `nyx compose`.
- Restart policies, and containers that keep running when the daemon crashes.
- Image pull, build, push, save and load.
- Health checks (exec, HTTP, TCP), logs, metrics and an HTTP API on a Unix socket.

## Compared with Docker

In the [benchmarks](/docs/project/benchmarks), nyxd starts a container twice as fast as Docker and uses 87% less memory
when idle. An nginx container that logs its requests serves 24% more of them, with less than half the 99th percentile
latency at full load. Without the access log, both are level.

## Start here

- Installation: [Install nyxd](/docs/getting-started/install)
- Feature matrix (Linux / macOS / Windows, rootful / rootless): [Platform matrix](/docs/getting-started/platform-matrix)
- CLI and daemon usage: [Usage](/docs/getting-started/usage)
- Networking model: [Networking](/docs/operations/networking)
- HTTP API: [API reference](/docs/reference/api)

## Source layout

[Architecture](/docs/project/architecture) describes how these work together.

- `internal/image`: OCI image fetch and digest verification.
- `internal/overlay`: overlayfs rootfs lifecycle.
- `internal/network`: native and CNI networking backends.
- `internal/bundle`: OCI `config.json` generation.
- `internal/supervisor`: lifecycle and restart orchestration.
- `internal/compose`: compose parsing and service orchestration.

## License

nyxd is licensed under PolyForm Noncommercial 1.0.0. See the repository `LICENSE` for terms.
