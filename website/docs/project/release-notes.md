# Release notes

## 1.6.0

Lower latency for containers that log a lot, and a default subnet that does not clash with Podman. Compatible with 1.x;
see [Stability and compatibility](/docs/reference/stability).

### Changed

- nyxd reads the output of a busy container in batches, at most every 10 ms. For an nginx container with an access log
  at full load, the 99th percentile latency falls from 4.1 to 2.5 ms and the CPU use of nyxd from 24% to 15%
  ([benchmarks](/docs/project/benchmarks)). Log lines that are read together have the same `time`. The log format does not change.
- A container that writes log lines as fast as it can is slowed down less: 100 MB take 1.0 s instead of 3.9 s.
- Containers get addresses from `10.87.0.0/16` by default. The old default, `10.88.0.0/16`, is also that of Podman;
  with both on one host, published ports of one of them did not answer.
- When only one of `NYXD_CONTAINER_SUBNET` and `NYXD_GATEWAY_IP` is set, the other follows from it.

### Upgrading

- nyxd moves its bridge to the new subnet when it starts and no container is running. Change firewall rules and
  configuration that name `10.88.0.0/16`, or keep that subnet with `NYXD_CONTAINER_SUBNET=10.88.0.0/16` in the
  environment of nyxd ([Subnet](/docs/operations/networking#subnet)).
- An existing CNI configuration keeps its subnet.

## 1.5.2

Fixes for stopping nyxd and for stopping containers. Compatible with 1.x; see
[Stability and compatibility](/docs/reference/stability).

### Fixed

- Stopping or restarting nyxd left the port rules, network namespace, overlay mount and crun state of its running
  containers behind, and took about 20 seconds. The next container that published the same port could not be reached.
- Containers stopped with nyxd are listed as exited by `nyx ps -a`, and `nyx start` brings them back. They
  disappeared from the list.
- The last log lines a container writes while nyxd stops are kept.
- `nyx stop` and `nyx kill` on a container that waits for its next restart reported success, and the container
  started again. It stays stopped.

### Upgrading

- The first start of 1.5.2 releases the port rules and other resources that an earlier version left behind.
- Containers that an earlier version stopped are not listed by `nyx ps -a`: create them again with `nyx run` or
  `nyx compose up`.

## 1.5.1

Packaging fix for published ports. Compatible with 1.x; see
[Stability and compatibility](/docs/reference/stability).

### Fixed

- The packages, and `install.sh` where it installs the binaries, install `nftables`. Without `nft`, containers with
  published ports did not start.

### Upgrading

- `apt upgrade`, `dnf upgrade`, `apk upgrade` and `pacman -Syu` install `nftables` with the new version.
  `apt-get upgrade` does not add packages: use `apt-get install nyxd`.

## 1.5.0

Security fixes for image IDs and for images pinned by digest, and the first part of Kubernetes
support. Compatible with 1.x; see
[Stability and compatibility](/docs/reference/stability).

### Security

- The layers of an image are checked against its config (`diff_ids`) on pull and load, and before an image
  already in the store is run or built on. A registry or an archive could give an image the ID of another one.
- `nyx tag`, `nyx load` and `nyx build` can no longer store an image under a name with a digest
  (`name@sha256:...`) that it does not have. `nyx tag` and `nyx build` refuse such names; `nyx load` stores
  the image as `nyx-load:<id>`.

Both were found in a security review by the maintainers.

### New

- **`name:tag@sha256:...`** is accepted wherever an image is named. The digest decides which image it is.
- **`GET /v1/images?details=1`** adds the ID, normalized name, registry digest, size and user of each image.
- **`nyxd-cri`** (experimental, built from source with `make build-cri`) serves the image part of the Kubernetes
  Container Runtime Interface. It does not run pods.

### Fixed

- `nyx` over SSH or WSL reports the error message of the other side when the connection fails, and does not
  hang when ssh leaves a background process behind, as with `ControlPersist`.
- `POST /v1/images/pull` accepts registry tokens larger than 4 KiB.
- A layer with the wrong size in the store is downloaded again by the next `nyx pull`.

### Upgrading

- Existing images are kept, and checked when they are next used. One that does not match its config is
  refused; pull it again.
- nyxd cannot tell whether an image stored under a digest was replaced by an older version. Run `nyx image rm` and
  `nyx pull` for pinned images if that is a concern.
- Images with zstd-compressed layers, which nyxd cannot run, are refused by `nyx pull`.
- `nyx load` can store an image that was saved under a digest as `nyx-load:<id>`, because `nyx save` writes its
  own manifest.

## 1.4.0

Security fixes in the image store and the image policy. Upgrade before pulling from registries you
do not control, and if you use `-image-policy`. Compatible with 1.x; see
[Stability and compatibility](/docs/reference/stability).

### Security

- Digests and sizes in manifests received from a registry are validated before they are used.
- The image policy's "verified" record belongs to the exact image that was pulled. An image that
  replaces it under the same reference (`nyx tag`, `nyx load`, `nyx build`) has to be verified itself.
- The image policy also applies to the base images of a build (`FROM`, `COPY --from`) that are
  already in the store, and to `nyx start` when a container's own layers were pruned.
- Images of different registries with the same repository and tag are stored separately; one could
  replace the other.
- Image references are validated everywhere, including the names inside archives given to `nyx load`.
- Policy entries, mirrors and credentials apply to every spelling of a registry host (capitals, a
  trailing dot, `:443`, `index.docker.io`).
- A download stops when a registry sends more than the size the manifest declares.
- A FIFO in an image or build context (`/etc/passwd`, `Dockerfile`, an `ADD` source) no longer blocks nyxd.
- Rootless nyxd without `XDG_RUNTIME_DIR` refuses to use `/tmp/nyxd-<uid>` if another user owns it or
  can write to it.
- `/sys/devices/virtual/powercap` is masked in containers.
- Built with Go 1.27.5 and `golang.org/x/net` 0.64.0, which fix GO-2026-7038, GO-2026-7049,
  GO-2026-7051 and GO-2026-7052.

### Upgrading

- Existing images are kept. With `-image-policy`, images that need a signature must be pulled once
  more (`nyx pull`) before `nyx run` or `nyx compose up` accepts them.
- With `default: reject`, builds need a policy entry for their base images, including local ones.

## 1.3.0

Info, metrics, events, `nyx cp`, system df/prune, compose secrets/depends_on/pull, registry
mirrors, opt-in image updates, key-based cosign image policy, and SLSA provenance on every
release file. Compatible with 1.x; see [Stability and compatibility](/docs/reference/stability).

### New

- **`nyx cp`**: copy files and directories between the host and a running container, both ways,
  with `-` for a tar stream; no shell or `tar` needed in the image. Writes stay inside the container
  (symlinks resolve against its root). API: `GET` / `PUT /v1/containers/{id}/archive`.
- **`nyx system df` / `nyx system prune`**: disk use by images (shared layers counted once), build
  cache, containers, logs and volumes; prune removes what nothing references (`--images`,
  `--volumes`, `--dry-run`).
- **`nyx events`**: stream container and image events (`create`, `start`, `die`, `oom`, `restart`,
  `health_status`, `remove`, `pull`, `build`, `update`) with filters and `--since`. API: `GET /v1/events`.
- **`nyx info`**: mode, storage, kernel, cgroups, crun, mirrors and counts; `--json` for bug reports.
- **Prometheus metrics** at `GET /v1/metrics`, and on a TCP listener with `nyxd -metrics-listen`.
- **Remote daemon over SSH**: `nyx --host ssh://user@host` (or `NYX_HOST`).
- **Compose**: `depends_on` conditions (`service_healthy`, `service_completed_successfully`,
  `--wait-timeout`); `nyx compose pull`, and `compose up` reports what it recreated
  (`--force-recreate`, `--no-recreate`); `secrets:` (on a tmpfs, at `/run/secrets/<name>`) and
  `configs:`.
- **Registry mirrors**: `nyxd -registry-mirror REGISTRY=URL` and `-registry-mirror-only`.
- **Automatic image updates** for containers labelled `nyx.update=digest` (`nyxd -update-interval`,
  `nyx update [--check]`), rolled back when the new image fails its health check. `nyx run --label`.
- **`nyxd -log-dir`** to keep container logs on a tmpfs (SD cards).
- **SLSA build provenance** for every release file (`nyxd.intoto.jsonl`): see
  [Verifying downloads](/docs/getting-started/verify-downloads).
- **`nyx run` limits and filesystem flags:** `-m` / `--memory`, `--memory-swap`, `--cpus`,
  `--pids-limit`, `--oom-score-adj`, `--read-only` and `--tmpfs PATH[:OPTIONS]` (repeatable).
  Same fields on `POST /v1/containers/run`. Compose services accept `tmpfs:` (one path or a
  list), which was ignored before. tmpfs mounts default to `nosuid,nodev,noexec`.
- **`nyx compose logs`**: logs of a stack's services, each line prefixed with the service
  name (coloured on a terminal), merged by time. `-f` follows until the services exit,
  `-n` / `--tail`, `-t` / `--timestamps`, `--no-prefix`, `--no-color`, optional service names.
  As in `docker compose logs`, `-f` means follow here; give the compose file with `--file`.
- **`nyx start`, `nyx restart [-t SECONDS]`, `nyx compose start|restart [SERVICE...]`**: a
  container that exits for good now keeps its settings until `nyx rm`, so it can be started
  again without repeating the `nyx run` flags. `nyx ps -a` lists exited containers with their
  exit code. API: `POST /v1/containers/{id}/start|restart`, `POST /v1/compose/start|restart`,
  `GET /v1/containers?detail=1&all=1`.

### Security

- **`nyxd -image-policy`**: key-based cosign signatures (`cosign sign --key`) checked on pull and
  before `run` / `compose up`. Keyless (Fulcio / Rekor) is not supported.
- A manifest fetched by digest (a pinned `image@sha256:` reference, or an index entry) is now
  checked against that digest, so a registry, mirror or proxy cannot swap it.
- Built with Go 1.27.4: fixes GO-2026-6859 in `net/http`, which nyxd reaches through the
  control API server and registry pulls.

### Fixed

- `nyx version` reported `commit: unknown` for the daemon in the WSL distro and the macOS VM.
- `nyx stats` printed its header again on every refresh in a narrow terminal, and its columns ran
  together; rootless containers reported the whole user session's CPU and memory.
- Rootless subordinate group IDs were looked up by group instead of user, so a user whose primary
  group differs from their uid lost them.
- Container names starting with `_` could collide with nyxd's own overlay directories: refused now.

### Changed

- **Exited containers are kept until `nyx rm`** (their spec under
  `{base-dir}/supervisor/exited/`; `--rm` containers excepted). `nyx image prune` keeps the
  images they use, as Docker does. `nyx run --name X` over an exited `X` replaces it, as before.
- **`nyx stop` returns once the container is torn down**, so `nyx ps` no longer shows it as
  `absent` for a moment and a `nyx run --name` right after a stop does not fail with
  "already running".

## 1.2.0

Compose host networking and `compose ps`, security process/docs/warnings, UFW-friendly
bridge firewall rules, and Docker-compatible `WORKDIR` / `VOLUME` / `COPY` behaviour.
Compatible with 1.x; see [Stability and compatibility](/docs/reference/stability).

### New

- **`nyx compose ps`**: list stack services with container id, image, status, ports, and IP
  (`-q` / `--no-trunc`; optional service names). Like `docker compose ps`.
- **SECURITY.md** and **docs/security.md**: vulnerability reporting, threat model, and
  operator guidance (socket = root-equivalent, rootless preference, known gaps such as
  unsigned images).
- **Security warnings:** `nyx run --network host` / control-socket binds; `compose up` for
  host network, privileged, or host socket mounts; daemon warns when rootful without
  `-userns-remap` or when `-net-driver=host`.
- **`nyx ps` / `nyx compose ps`:** host-network containers show `host` in the PORTS and IP
  columns (they have no bridge address or DNAT publish map; processes bind on the host).

### Fixed

- **`nyx compose`**: honour per-service `network_mode: host` (and compose networks with
  `driver: host`). Previously the field was ignored and services stayed on the bridge,
  so `127.0.0.1` URLs between services failed. Same rules as `nyx run --network host`
  (no published `ports:`; service names resolve via `/etc/hosts` on loopback).
- **Image tag / build meta:** concurrent writes of the same image ref (e.g. `nyx compose up
  --build` while another pull/build finishes) no longer fail with
  `rename .../ref.tmp .../ref: no such file or directory`. Meta files use unique temp
  names and image-directory updates are serialised.
- **Native bridge + UFW:** with `bridge-nf-call-iptables=1`, UFW's FORWARD DROP no longer
  black-holes container DNS to the gateway or east-west bridge traffic. nyxd installs
  idempotent `iptables` ACCEPT rules (comment `nyxd-fw-`) ahead of UFW on each bridge
  ensure — see [Networking](/docs/operations/networking#host-firewalls-ufw--forward-drop).
- **`nyx build`:** `WORKDIR` and `VOLUME` create their paths; `COPY`/`ADD` destinations of
  `.` and `/.` are directories (a single file no longer replaces the workdir). `--chmod`
  and `--checksum` expand like `--chown`; ADD of local archives honours `--chown`/`--chmod`.

## 1.1.7

### New

- **`nyx stats`** / **`nyx compose stats`**: live CPU, memory, net/block I/O and PIDs
  (docker/podman-like; `--no-stream` for one sample). API: `GET /v1/containers/stats`.
- **`nyx inspect`**: low-level container JSON (array, like docker inspect).
  API: `GET /v1/containers/{id}/inspect`.

### Security

- Built with Go 1.27.3: fixes GO-2026-6809 in `crypto/x509` (compromised intermediate
  certificates were trusted), reachable through image pulls over TLS.

## 1.1.6

### New

- **`nyx run -v SRC:DST[:ro]`**: bind mounts (SRC is an absolute path on the nyxd host),
  and **`nyx run --network host`**: share the host's network. API: `volumes` and `network`
  on `POST /v1/containers/run`.
- `scripts/repo-smoke.sh` runs on nyxd as well as Docker (`ENGINE=nyx`), so the `repos`
  CI job runs on the local runners.

### Fixed

- `nyx run --rm` printed nothing and failed with `no matching container` for a command
  that exits at once: the logs were removed before nyx could stream them. The output now
  comes from the run stream, as with `-i` / `-t`.
- Images that set no `PATH` (e.g. `registry.fedoraproject.org/fedora`) could not run
  `sh`: containers now get Docker's default `PATH`.
- No default `RLIMIT_NPROC` (it was 512): the kernel counts it over every process of the
  uid on the host, so a container running as a uid the host also uses (the rootless
  `moby/buildkit` image runs as 1000) failed with `exec …: Resource temporarily
  unavailable`. The cgroup pids limit (`pids_limit`) still caps a container.

## 1.1.5

### Fixed

- `nyx run -it`: stop doubling every PTY byte (prompt, echo, and output) caused by
  merging distinct stdout/stderr MultiWriters that both wrapped the client stream.
- `nyx run -it … bash` on images without bash: clearer tip to use `sh` (e.g. alpine).

## 1.1.4

### New

- **`nyx run --rm`**: remove container logs when the workload exits (Docker-compatible;
  incompatible with `--restart always` / `unless-stopped`).
- **`nyx run -i` / `-t` / `-it`**: attach stdin and/or a PTY to the container init
  (interactive shells and piped stdin), via `application/x-nyxd-run+v1` on
  `POST /v1/containers/run`.

## 1.1.3

### Fixed

- macOS: vfkit exited immediately (`the VM stopped on its own`) when the machine
  lived under `~/Library/Application Support/…` — spaces break vfkit’s `unix://`
  vsock URLs. Machines now live in `~/Library/nyx/machines` (legacy dirs are
  moved on first use). `nyx machine logs` also shows `vfkit.log`.

## 1.1.2

### Fixed

- macOS: after a failed start or an upgrade, a leftover `run.pid` made `nyx machine run`
  exit with "already running", so vfkit never restarted and `nyx` fell back to
  `/run/nyxd/nyxd.sock`. `nyx machine start` and upgrades now replace a supervisor that
  is not answering.

## 1.1.1

### Fixed

- macOS: `nyx machine start` timed out with `nyxd did not answer within 120s` even when
  the VM console showed nyxd ready. vfkit was started with vsock `listen` (guest dials
  host) while the VM image listens on vsock; it now uses `connect` so the Mac can reach
  the API and shutdown ports. Reinstall or replace `nyx` only — the VM image is unchanged.

## 1.1.0

Compose and native-network controls for multi-bridge stacks, plus a macOS VM init fix
and docs for what works in each environment. Compatible with 1.0; see
[Stability and compatibility](/docs/reference/stability).

### New

- **Compose `apparmor_profile`**: applied when the host has AppArmor and the named profile
  is loaded; otherwise logged and skipped so the same file works on SELinux-only or Alpine
  hosts.
- **Compose `dns` and `/etc/resolv.conf`**: set nameservers from the compose file, or keep a
  caller-owned resolv.conf bind mount without nyxd rewriting it.
- **Compose `ulimits` and `memory_swap`**: `ulimits` map to OCI rlimits; deploy memory swap
  follows Docker-style defaults when omitted.
- **`GET /v1/network`**: returns the active driver, bridge, gateway and subnet over the
  control socket.
- **Per-network native bridges**: compose `networks` with `bridge` + `subnet` get their own
  `nyxbr*` bridge, IPAM, NAT, cross-bridge isolation and embedded DNS zone; services that
  omit `networks` stay on `nyxbr0`.
- **Platform matrix**: feature availability for Linux rootful/rootless/userns-remap and
  macOS/Windows machines — [Platform matrix](/docs/getting-started/platform-matrix).
- **Docker socket docs**: mounting a host `docker.sock` or running DinD under nyxd —
  [Docker sockets](/docs/operations/docker-socket).

### Changed

- Socket-group access (`--socket-group`) is documented as root-equivalent for container
  operations (same trust model as the Docker group).
- Custom native bridge names must start with `nyxbr`; foreign host interfaces are not
  adopted.

### Fixed

- macOS: `nyx machine init` failed with `VM image: rootfs.img missing` because release
  tarballs pack that file as a GNU sparse member.
- Embedded DNS could race or deadlock under concurrent zone updates and shutdown.
- Reject unsafe container IDs on `run` so paths cannot escape the data directory.
- IPAM no longer panics on `/31` or `/32` subnets; tiny prefixes are rejected with an error.
- Website dependency advisory on the old Faker 5 package used by the OpenAPI explorer.

## 1.0.0

The first stable release. From here on, nyxd follows [Semantic Versioning](https://semver.org): the
`/v1` API, the `nyx` CLI and its flags, daemon flags, on-disk data, the log format and the packages
stay compatible for all of 1.x. What is covered, and what is not, is in
[Stability and compatibility](/docs/reference/stability).

### New

- **Bounded container logs**: size rotation with `-log-max-size` and `-log-max-files` (3 × 10 MiB
  per container by default). `nyx logs --tail` reads from the end of the file, `nyx logs -f`
  follows across rotations, and lines over 64 KiB are split instead of ending the stream.
- **No leftovers**: bundle directories are removed when a container exits or is removed, and
  `nyx rm` deletes the logs of an exited container.
- **Load and failure testing**: `scripts/stress.sh` (`make test-stress`) and the **Stress** workflow
  run 50 containers at once, 200 short-lived ones, a log flood, an OOM kill and a daemon crash with
  containers running. See [Load and failure testing](/docs/operations/stress-testing).
- **Package repositories**: signed apt, dnf/yum, zypper, apk and pacman repositories at
  `pkgs.nyxd.io`, and one-line installers for Linux, macOS and Windows. See
  [Get started](/get-started).
- **`make help`**: `make` with no target lists every target.
- **`nyx --version`** (`-v`) prints the client version without needing the daemon.
- **Clearer errors when nyxd can't be reached**: `nyx` says whether the daemon isn't running or
  you lack access to its socket (join the `nyx` group), instead of a raw `dial unix` error.

### Changed

Check these before upgrading from 0.9:

- **`nyx run` no longer restarts containers by default.** Without `--restart`, the policy is now
  `no`, as in Docker and in `nyx compose`. Before, it was `unless-stopped`. Add
  `--restart unless-stopped` to containers that should come back after they exit.
- **A memory limit now limits swap too.** A container with a memory limit and no swap value can
  use at most twice the limit in memory plus swap (Docker's default). Before, swap was unlimited,
  so a container over its limit swapped instead of being OOM-killed.
- **Container logs are rotated.** Logs used to grow without bound; they now keep 3 × 10 MiB per
  container unless you set `-log-max-size` / `-log-max-files`.

### Fixed

- `nyx rm` of a container that had just stopped could leave its log files behind.
- The last output of a container that exits right after writing it could be missing from its
  log.
- Rootless: after the daemon was killed, `nyx exec` into the containers it re-adopted could fail with
  `Permission denied`. The new daemon now joins the user namespace those containers run in.
- A foreground `nyx run` of a very short command could hang while its container restarted in a
  loop.
