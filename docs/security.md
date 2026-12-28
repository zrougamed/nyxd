# Security

What nyxd does to isolate containers and protect its API, and what it does not do. It has not had an
independent security audit.

## Summary

| Area | Status |
|------|--------|
| Container hardening (nnp, caps, seccomp, masked paths, netns) | Implemented by default |
| Rootless daemon | Supported (automatic when started as non-root); the packages install a rootful service |
| Image blob digests | Verified on pull |
| Image signatures (cosign / Notary) | **Key-based cosign signatures** with `-image-policy` (see below); keyless and Notary not implemented |
| Control API | Local Unix socket only; group membership is root-equivalent |
| Independent penetration test or audit | None |
| Vulnerability process | [SECURITY.md](../SECURITY.md) + GitHub private advisories |

## Privilege separation

- **Prefer rootless:** run `nyxd` as a normal user ([rootless.md](rootless.md)). Container “root” maps to your uid (or subordinate IDs).
- **Rootful systemd:** use `-userns-remap=default` when possible so container UIDs are remapped.
- The daemon logs a **warning** when started as root without remapping, and when `-net-driver=host`.

## Container isolation

Defaults (unless overridden in compose / OCI):

- `noNewPrivileges`
- Reduced Linux capabilities; `privileged: true` / `cap_add` weaken this
- Default seccomp profile (`seccomp_profile: unconfined` disables it)
- Optional `apparmor_profile` when AppArmor is available
- Separate network namespace with the **native** or **cni** driver

`nyx run --network host`, compose `network_mode: host`, and privileged services print
**CLI warnings**. Host networking removes network namespace isolation between the
workload and the host.

## Network security

- Default: bridge / native networking with published ports only as configured. A publish spec can
  pin the host address (`127.0.0.1:8080:80` binds the port to loopback only); off-bridge hosts reach
  a container through its published ports and established replies, not through arbitrary container ports.
- On the native driver, containers cannot reach the host's loopback services, and each container's
  source address is pinned to its allocated IP so one container cannot forge another's (or the host's).
- Internal compose networks (`internal: true`) restrict egress on the native driver; the restriction
  holds even against a container that tries to spoof its source address.
- Rootless defaults to host networking, so containers share the host's loopback: see [rootless.md](rootless.md#networking).

## Image supply chain

- Pulls verify **SHA-256 digests** of blobs against the manifest, and the layers against the
  image config, so an image ID stands for the content.
- Use private registries and short-lived credentials; prefer digests over mutable tags in production compose files.
- **Image signatures are checked only with a policy** (below): without `-image-policy`, images are
  digest-checked but not signature-checked. Keyless (Fulcio / Rekor) signatures are not supported.
  If you build from source, scan the Go modules with `make scan` or govulncheck.

## Image signature policy

`nyxd -image-policy /etc/nyxd/policy.yaml` checks key-based cosign signatures (made with
`cosign sign --key`), with the Go standard library only:

```yaml
default: warn            # allow | warn | reject, for images no entry below covers
registries:
  ghcr.io/myorg/*:
    require: signed
    keys: [/etc/nyxd/keys/myorg.pub]      # cosign generate-key-pair (ECDSA P-256)
  docker.io/library/*:
    require: none
```

- Patterns match `registry/repository` (Docker Hub as `docker.io/...`); the most specific wins.
  Capitals, a trailing dot and `:443` in the registry make no difference.
- On pull, before anything is downloaded or stored, nyxd fetches the `sha256-<digest>.sig` artifact
  from the image's repository and needs a signature by one of the keys over a payload naming the
  exact digest the tag points to. A rejected image is not stored, and the pull says why.
- `nyx run`, `compose up` and builds (`FROM`, `COPY --from`) refuse an image that needs a signature but
  was not verified when it came in (`nyx load`, a tag, a local build, or a pull before the policy):
  pull it again. The verification counts for the exact image that was pulled, in its own repository.
- `default: warn` pulls and runs uncovered images with a warning; `default: reject` refuses them.

## Secrets

- Do not bake secrets into images or compose files checked into git.
- Registry passwords may appear in process environment / auth files; protect
  `~/.config/nyx/auth.json` and docker/podman auth stores.
- The control socket must not be exposed over TCP.

## API security

- Default listen: Unix socket (`/run/nyxd/nyxd.sock` or `$XDG_RUNTIME_DIR/nyxd/nyxd.sock`).
- `-socket-group=…` makes the socket `0660` for that group: **membership is
  root-equivalent for container ops**. Restrict like the Docker group.
- nyxd does not serve its control API over TCP.

## Vulnerability management

- Report privately via [SECURITY.md](../SECURITY.md).
- Security-relevant fixes are called out under **Security** in [release-notes.md](release-notes.md).

## Known gaps

- No independent penetration test.
- No keyless (Fulcio / Rekor) or Notary signature verification.
- The packages run nyxd as root without `-userns-remap`; rootless is opt-in.
- Rootless and `-userns-remap` daemons do not apply resource limits.

## Related docs

- [rootless.md](rootless.md): user namespaces  
- [INSTALL.md](INSTALL.md): socket group warnings  
- [networking.md](networking.md): drivers and DNS  
- [ROADMAP.md](ROADMAP.md): signature verification and other gaps  
