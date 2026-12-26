---
title: Architecture diagrams
sidebar_label: Architecture diagrams
---

# Architecture diagrams

The components of nyxd and what happens on `nyx run` and `nyx compose up`. The source file behind each
component is listed in [Architecture](/docs/project/architecture).

## System context

`nyx` and any other client use the same HTTP API on a Unix socket. nyxd runs `crun` for each container and
sets up networking through the kernel; CNI plugins are used only with `-net-driver=cni`.

```mermaid
flowchart LR
  user([Operator]) -->|commands| nyx[nyx CLI]
  client([API client]) -->|HTTP on Unix socket| nyxd
  nyx -->|HTTP on Unix socket| nyxd[nyxd daemon]
  nyxd -->|exec| crun[crun]
  nyxd -->|HTTPS| registry[(OCI registry)]
  nyxd -->|netlink, mount, nftables| kernel[Linux kernel]
  nyxd -.->|exec, optional| cni[CNI plugins]
  nyxd -->|read and write| data[(Data directory)]
  crun -->|namespaces, cgroups, seccomp| kernel
```

## Inside the daemon

The control API validates requests. The supervisor owns every container from start to removal and calls the
other components.

```mermaid
flowchart LR
  api[Control API] --> compose[Compose builder]
  api --> images[Image store and puller]
  api --> sup[Supervisor]
  compose --> images
  compose --> sup
  sup --> overlay[Overlay manager]
  sup --> net[Network backend]
  sup --> dns[Embedded DNS]
  sup --> bundle[Bundle generator]
  sup --> rt[crun adapter]
  sup --> health[Health checks]
  sup --> logs[Log collector]
  sup --> state[Saved state]
```

## `nyx run`

```mermaid
sequenceDiagram
  actor U as Operator
  participant C as nyx
  participant A as Control API
  participant I as Image store
  participant S as Supervisor
  participant R as crun
  U->>C: nyx run IMAGE
  C->>A: POST /v1/containers/run
  A->>I: Find the image
  opt Image not in the local store
    I->>I: Pull it and check the digests
  end
  A->>S: Start the container
  S->>S: Mount the root filesystem
  S->>S: Set up the network and published ports
  S->>S: Write the OCI bundle
  S->>R: crun run
  R-->>S: Running
  S->>S: Save state, collect logs, run health checks
  S-->>A: Started
  A-->>C: Container ID
```

## `nyx compose up`

```mermaid
sequenceDiagram
  participant C as nyx
  participant A as Control API
  participant B as Compose builder
  participant I as Image store
  participant S as Supervisor
  C->>A: POST /v1/compose/up
  A->>B: Compose file
  B->>B: Parse and check it
  B->>I: Find or pull the image of each service
  B->>S: Services in dependency order
  loop Each service
    S->>S: Wait for its depends_on conditions
    S->>S: Start it, recreate it if it changed, or keep it
  end
  S-->>C: Result per service
```

## Data directory

`/var/lib/nyxd` by default, `$XDG_DATA_HOME/nyxd` for a rootless daemon. Everything except named volumes is
internal to nyxd.

| Path | Contents |
|------|----------|
| `images/` | Compressed layers, manifests and image configs |
| `overlay/` | Extracted layers and the root filesystem of each container |
| `bundles/<id>/` | OCI bundle and run metadata |
| `supervisor/` | Records of running and exited containers |
| `run/` | crun state and the daemon lock |
| `logs/` | Container output as JSON lines |
| `volumes/` | Named volumes |
| `build/` | Build cache |
