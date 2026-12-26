# nyxd documentation

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="../assets/readme/nyxd-banner-dark.svg">
    <img alt="nyxd: minimal OCI orchestration for Linux, built around crun" src="../assets/readme/nyxd-banner-light.svg" width="100%">
  </picture>
</p>

<p align="center">
  <a href="https://nyxd.io"><img src="https://img.shields.io/badge/website-nyxd.io-1f8a3b?style=flat-square" alt="Website: nyxd.io"></a>
  <a href="https://github.com/zrougamed/nyxd/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/zrougamed/nyxd/ci.yml?branch=main&amp;style=flat-square&amp;label=CI" alt="CI status"></a>
  <a href="https://github.com/zrougamed/nyxd/releases/latest"><img src="https://img.shields.io/github/v/release/zrougamed/nyxd?style=flat-square&amp;color=1f8a3b" alt="Latest release"></a>
  <a href="../go.mod"><img src="https://img.shields.io/github/go-mod/go-version/zrougamed/nyxd?style=flat-square&amp;color=1f8a3b" alt="Go version"></a>
  <a href="../LICENSE"><img src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-1f8a3b?style=flat-square" alt="License: PolyForm Noncommercial 1.0.0"></a>
  <a href="packaging.md#verifying-downloads-users"><img src="https://img.shields.io/badge/SLSA-level%203-1f8a3b?style=flat-square" alt="SLSA build level 3"></a>
  <a href="../SECURITY.md"><img src="https://img.shields.io/badge/security-policy-1f8a3b?style=flat-square" alt="Security policy"></a>
</p>

| Doc | Purpose |
|-----|---------|
| [INSTALL.md](INSTALL.md) | Linux install, systemd, cross-build |
| [platform-matrix.md](platform-matrix.md) | Feature matrix per OS / rootful / rootless / macOS & Windows machines |
| [packaging.md](packaging.md) | Release packages (deb, rpm, apk, Arch, macOS, Windows), GPG signing, verifying downloads |
| [build.md](build.md) | `nyx build`: Dockerfile builds without Docker/BuildKit, cache, supported syntax |
| [images.md](images.md) | `nyx tag` / `push` / `save` / `load`: registries, archives, credentials |
| [USAGE.md](USAGE.md) | `nyx` CLI (including **`nyx compose`**), `curl` examples |
| [openapi.yaml](openapi.yaml) | Control HTTP API (Unix socket) — OpenAPI 3 |
| [windows.md](windows.md) | Windows: `nyx.exe` + the nyx WSL2 distro (`nyx machine`) |
| [macos.md](macos.md) | macOS: `nyx` + the nyx VM on vfkit (`nyx machine`) |
| [rootless.md](rootless.md) | Run nyxd as a normal user (user namespace, limits, `nyxd unshare`, `-userns-remap`) |
| [security.md](security.md) | Threat model, socket trust boundary, rootless preference, disclosure ([SECURITY.md](../SECURITY.md)) |
| [networking.md](networking.md) | Native vs CNI vs host, flags, `nyx run` / stop |
| [kernel-requirements.md](kernel-requirements.md) | Kernel modules, sysctl, disk |
| [native-network.md](native-network.md) | In-process bridge / IPAM internals |
| [image-layers.md](image-layers.md) | In-process layer extraction, whiteouts, security rules |
| [qemu-alpine.md](qemu-alpine.md) | QEMU + Alpine 3.23 for safe testing |
| [stability.md](stability.md) | What 1.x keeps compatible: API, CLI, flags, data, packages; deprecation and support |
| [stress-testing.md](stress-testing.md) | Load and failure test (`scripts/stress.sh`) and its CI workflow |
| [release-notes.md](release-notes.md) | What changed in each release; check **Changed** before upgrading |
| [ROADMAP.md](ROADMAP.md) | What is shipped, what 1.0 needed, what comes next |
| [../benchmarks/README.md](../benchmarks/README.md) | Docker, Podman and nyxd compared: results, environment, method |

Community: **[../CONTRIBUTING.md](../CONTRIBUTING.md)** · **[../CODE_OF_CONDUCT.md](../CODE_OF_CONDUCT.md)** · **[../LICENSE](../LICENSE)** (PolyForm Noncommercial 1.0.0)

Scripts:

- [`../scripts/qemu-alpine-nyxd.sh`](../scripts/qemu-alpine-nyxd.sh) — boot Alpine 3.23 virt ISO under QEMU  
