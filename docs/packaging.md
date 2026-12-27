# Release packaging and signing

Every `v*` tag builds, packages, signs and publishes a GitHub release with
[GoReleaser](https://goreleaser.com) (`.goreleaser.yaml`, run by
`.github/workflows/release.yml`).

## What a release contains

| Platform | Files | Contents |
|----------|-------|----------|
| Ubuntu / Debian | `nyxd_<ver>_amd64.deb`, `_arm64.deb` | `nyxd`, `nyx`, the service (set up on install, see below) |
| Fedora / RHEL / openSUSE | `nyxd-<ver>-1.x86_64.rpm`, `.aarch64.rpm` | same |
| Arch Linux | `nyxd-<ver>-1-x86_64.pkg.tar.zst`, `-aarch64` | same |
| Alpine | `nyxd_<ver>_x86_64.apk`, `_aarch64.apk` | same |
| Linux (any) | `nyxd_<ver>_linux_<arch>.tar.gz`, `nyxd-linux-<arch>`, `nyx-linux-<arch>` | archive (binaries + service files), bare binaries |
| macOS (Apple silicon, Intel) | `nyxd_<ver>_darwin_arm64.tar.gz`, `_amd64`, `nyx-darwin-<arch>` | the `nyx` client |
| Windows (x64, ARM64) | `nyxd_<ver>_windows_amd64.zip`, `_arm64`, `nyx-windows-<arch>.exe` | `nyx.exe` |
| Windows WSL2 | `nyx-wsl-<arch>.tar.gz` (+ `.sha256`) | the distro `nyx machine init` imports |
| macOS VM | `nyx-vm-<arch>.tar.gz` (+ `.sha256`) | the VM image `nyx machine init` boots with vfkit ([macos.md](macos.md)) |
| Installers | `install.sh` (Linux, macOS), `install.ps1` (Windows) | one-command install, upgrade and removal ([INSTALL.md](INSTALL.md#quick-install)); also at `https://pkgs.nyxd.io/install.sh` and `/install.ps1` |

`nyxd` is Linux-only; on macOS and Windows, `nyx` drives a `nyxd` running in
the nyx VM (vfkit) or in the nyx WSL2 distro. All Linux packages depend on `crun`
and `nftables`.

Signatures:

- `checksums.txt`: sha256 of every file, with a detached GPG signature `checksums.txt.sig`.
- Every archive, package and binary has a detached GPG signature `<file>.sig`
  (pacman uses these for `.pkg.tar.zst` files).
- `.deb` files also carry an embedded signature (`_gpgorigin`, dpkg-sig style);
  `.rpm` files carry a native RPM signature (`rpm -K`).
- `.apk` files are signed natively only if an RSA key is configured (see below);
  their `.sig` covers them either way.
- `nyxd-release-key.asc`: the public key.
- `nyxd.intoto.jsonl`: [SLSA](https://slsa.dev) Build Level 3 provenance for
  every file in `checksums.txt`, made by the
  [slsa-github-generator](https://github.com/slsa-framework/slsa-github-generator)
  and signed with Sigstore (no key to manage). It records the repository,
  commit, tag and workflow run that built each file.

## One-time setup (maintainers)

### 1. Create the signing key

Use RSA 4096: older rpm (RHEL 8) and dpkg-sig do not verify Ed25519
signatures. Do this on a trusted machine, not on CI.

```bash
gpg --full-generate-key
#   kind: (1) RSA and RSA      size: 4096      expiry: 2y (renewable)
#   name: nyxd release signing    email: a project address
FPR=$(gpg --list-secret-keys --with-colons "nyxd release signing" | awk -F: '/^fpr/ {print $10; exit}')
echo "$FPR"
```

Keep a revocation certificate offline
(`~/.gnupg/openpgp-revocs.d/$FPR.rev` is created for you) and back up the
secret key (`gpg --armor --export-secret-keys "$FPR"`) somewhere offline.

### 2. Add the repository secrets

Settings → Secrets and variables → Actions → *New repository secret*:

| Secret | Value |
|--------|-------|
| `GPG_PRIVATE_KEY` | output of `gpg --armor --export-secret-keys "$FPR"` |
| `GPG_PASSPHRASE` | the key's passphrase |
| `APK_RSA_PRIVATE_KEY` (optional) | `openssl genrsa 4096` output; enables native apk signatures |

With the GitHub CLI:

```bash
gpg --armor --export-secret-keys "$FPR" | gh secret set GPG_PRIVATE_KEY
gh secret set GPG_PASSPHRASE            # prompts for the value
openssl genrsa 4096 | gh secret set APK_RSA_PRIVATE_KEY   # optional
```

Better still, put them on a `release` environment that only `v*` tags may
use, and add `environment: release` to the `publish` job.

### 3. Publish the public key

```bash
gpg --armor --export "$FPR" > nyxd-release-key.asc
gpg --keyserver hkps://keys.openpgp.org --send-keys "$FPR"   # then confirm by email
```

Put the fingerprint in [INSTALL.md](INSTALL.md#package-repositories), on the website and under
[Verifying downloads](#verifying-downloads-users) so users can check the key they download. Every release also ships `nyxd-release-key.asc`.

## Package repositories

`https://pkgs.nyxd.io` serves signed repositories built from the packages of the last five releases, so users
install and upgrade nyxd with their package manager ([INSTALL.md](INSTALL.md#package-repositories)):

| Path | Format | Signed with |
|------|--------|-------------|
| `/apt` | apt (`stable main`, amd64, arm64) | `InRelease` / `Release.gpg`: the release GPG key |
| `/rpm/<arch>`, `/rpm/nyxd.repo` | dnf, yum, zypper (x86_64, aarch64) | `repomd.xml.asc` and every rpm: the release GPG key |
| `/alpine/<arch>` | apk (x86_64, aarch64) | `APKINDEX.tar.gz` and every apk: `APK_RSA_PRIVATE_KEY` (`/alpine/nyxd.rsa.pub`) |
| `/arch/<arch>` | pacman (x86_64, aarch64) | `nyxd.db.sig` and a `.sig` per package: the release GPG key |
| `/nyxd.asc`, `/nyxd.gpg` | the release public key (armored, binary keyring) | |
| `/install.sh`, `/install.ps1`, `/` | the installers, a landing page | |

`scripts/build-repos.sh PKGDIR OUTDIR` builds them (indexes in Debian, Fedora, Alpine and Arch containers,
signatures with the local gpg). The **Package repositories** workflow (`.github/workflows/repos.yml`) runs it
after every release (and by hand to rebuild): it downloads the packages of the last five releases, builds the
repositories and force-pushes them as a single commit to the `gh-pages` branch of `zrougamed/nyxd-packages`,
which GitHub Pages serves at `pkgs.nyxd.io`. Nothing accumulates: each run replaces the whole site.

`scripts/repo-smoke.sh` (`make test-repos`, and the **Repository smoke** workflow, `.github/workflows/repo-smoke.yml`) builds a snapshot signed with throwaway
keys, builds the repositories, serves them from inside each container and runs the one-line install in fresh Ubuntu 24.04 and
22.04, Debian 12, Fedora 41, Rocky 9, openSUSE Leap 15.6, Alpine 3.20 and Arch containers: each must finish
within 60 seconds, leave a working `nyxd`, and uninstall cleanly. It uses Docker when a Docker daemon answers, otherwise nyxd
(`ENGINE=nyx`, nyxd v1.1.6 or later, with the temporary directory at the same path on the nyxd host, as on
the gh-runners local runners).

### One-time setup (maintainers)

1. Create the public repository `zrougamed/nyxd-packages` (empty).
2. Add a deploy key with **write access**, and its private half as the secret `PACKAGES_DEPLOY_KEY` here:

   ```bash
   ssh-keygen -t ed25519 -N '' -C nyxd-packages -f nyxd-packages
   gh repo deploy-key add nyxd-packages.pub -R zrougamed/nyxd-packages --allow-write -t "release workflow"
   gh secret set PACKAGES_DEPLOY_KEY -R zrougamed/nyxd < nyxd-packages
   rm nyxd-packages nyxd-packages.pub
   ```

3. Run the workflow once (`gh workflow run repos.yml -R zrougamed/nyxd`), then in `nyxd-packages`:
   Settings → Pages → *Deploy from a branch*: `gh-pages`, `/ (root)`; custom domain `pkgs.nyxd.io`;
   *Enforce HTTPS* once the certificate is issued.
4. DNS: a `CNAME` record `pkgs.nyxd.io` → `zrougamed.github.io`.
5. `APK_RSA_PRIVATE_KEY` must be set for the Alpine repository (the same key signs the packages and the index).

## Services and installers

Every install method ends in the same service setup, done by one script,
`packaging/linux/nyxd-service` (installed as `/usr/lib/nyxd/nyxd-service`):
it detects the init system (systemd, OpenRC, runit, SysV; none in a container
or chroot) and installs, enables and starts the matching file from
`/usr/share/nyxd/init/`:

| Init | File | Enabled with |
|------|------|--------------|
| systemd | `nyxd.service` (`/usr/lib/systemd/system`; `/etc/systemd/system` for binary installs) | `systemctl enable` |
| OpenRC | `nyxd.openrc` → `/etc/init.d/nyxd` | `rc-update add nyxd default` |
| runit | `runit/run` → `/etc/sv/nyxd` (or `/etc/runit/sv`) | link in `/etc/runit/runsvdir/default` (or `/var/service`) |
| SysV | `nyxd.sysv` → `/etc/init.d/nyxd` | `update-rc.d` / `chkconfig` |

All of them read `NYXD_OPTS` (and `NYXD_NO_START`) from `/etc/default/nyxd`.
The package scripts call it:

- **post-install / post-upgrade** (`packaging/linux/postinstall.sh`): create the `nyx` group, `nyxd-service setup`
  (install, enable, start; an upgrade restarts with the new binary). apk and pacman run separate upgrade hooks,
  wired to the same script.
- **pre-remove** (`preremove.sh`): `nyxd-service teardown` on removal only (deb `upgrade`, rpm `$1 = 1` skip it).
- **post-remove** (`postremove.sh`): on `dpkg --purge`, also `/etc/default/nyxd`. `/var/lib/nyxd` is never removed
  by a package.

`scripts/install.sh` (published with each release and at `pkgs.nyxd.io`) adds the package repository and installs
from it where a supported package manager exists (`--method package`: the release's package file once), else the archive under
`/usr/local` plus the same service files, and runs `nyxd-service setup` itself. `packaging/windows/install.ps1`
does the Windows side: `nyx.exe` on the user `PATH`, `nyx machine init`, and a logon task running
`nyx machine start`; run again, it replaces `nyxd` inside the existing distro so its data survives.

### Testing installers

`scripts/install-smoke.sh` builds a snapshot, stages it as a fake `v9.9.9` release and runs, in podman containers:
the `.deb` under a real systemd, the `.apk` under a booted OpenRC (install, upgrade, remove), binary installs under
SysV (Debian) and runit (Void), the `.rpm` and Arch package, `--rootless`, and a tampered download. Run it after
changing anything in `packaging/` or the installers:

```bash
scripts/install-smoke.sh            # everything (~5 min)
scripts/install-smoke.sh openrc     # one scenario
```

`install.ps1` is checked by parsing it (`pwsh`); the logon task and WSL steps need a Windows machine.

## Cutting a release

```bash
git tag -s vX.Y.Z -m "vX.Y.Z"     # or -a for an unsigned tag
git push origin vX.Y.Z
```

The workflow runs CI, builds and signs the WSL tarballs, then GoReleaser
builds every binary, archive and package, signs them and creates the release.

Try packaging changes without tagging:

- **Locally:** `make snapshot` (needs [goreleaser v2](https://goreleaser.com/install/)); everything lands in `dist/`, unsigned.
- **On CI:** Actions → Release → *Run workflow*; the unsigned packages are attached to the run.

To test signing locally, export a throwaway key's fingerprint and passphrase:

```bash
GPG_FINGERPRINT=<fpr> GPG_PASSPHRASE=<pass> NFPM_KEY_FILE=key.asc NFPM_PASSPHRASE=<pass> \
  goreleaser release --snapshot --clean --skip=publish
```

## Verifying downloads (users)

```bash
FPR=C910E8A22680CCCBBB7E6ED2F0DCFE8A242B1E99
curl -fsSLO https://github.com/zrougamed/nyxd/releases/download/v1.5.0/nyxd-release-key.asc
gpg --import nyxd-release-key.asc
gpg --fingerprint "$FPR"                       # must show that fingerprint

gpg --verify checksums.txt.sig checksums.txt   # "Good signature from nyxd release signing"
sha256sum --ignore-missing -c checksums.txt    # macOS: shasum -a 256 --ignore-missing -c checksums.txt
```

Build provenance, with [slsa-verifier](https://github.com/slsa-framework/slsa-verifier#installation)
(no key needed; releases after v1.2.0):

```bash
TAG=v1.5.0
curl -fsSLO "https://github.com/zrougamed/nyxd/releases/download/$TAG/nyxd.intoto.jsonl"
slsa-verifier verify-artifact nyxd_${TAG#v}_amd64.deb \
  --provenance-path nyxd.intoto.jsonl \
  --source-uri github.com/zrougamed/nyxd \
  --source-tag "$TAG"                          # "PASSED: SLSA verification passed"
```

Package managers:

```bash
# Debian / Ubuntu
sudo apt install ./nyxd_1.5.0_amd64.deb

# Fedora / RHEL
sudo rpm --import nyxd-release-key.asc
rpm -K nyxd-1.5.0-1.x86_64.rpm                # "digests signatures OK"
sudo dnf install ./nyxd-1.5.0-1.x86_64.rpm

# Arch Linux (keep the .sig next to the package)
sudo pacman-key --add nyxd-release-key.asc
sudo pacman-key --lsign-key "$FPR"
sudo pacman -U nyxd-1.5.0-1-x86_64.pkg.tar.zst

# Alpine (verify the .sig first; --allow-untrusted unless you installed the RSA key under /etc/apk/keys)
gpg --verify nyxd_1.5.0_x86_64.apk.sig nyxd_1.5.0_x86_64.apk
sudo apk add --allow-untrusted ./nyxd_1.5.0_x86_64.apk
```

Windows (PowerShell, with [Gpg4win](https://www.gpg4win.org/)):

```powershell
gpg --verify nyx-windows-amd64.exe.sig nyx-windows-amd64.exe
```

## Not covered

- **macOS notarization / Windows Authenticode.** GPG signatures prove the
  files come from the project; Gatekeeper and SmartScreen only trust Apple
  Developer ID and Authenticode signatures. Until those are added, macOS users
  run `xattr -d com.apple.quarantine nyx` after verifying, and Windows shows
  a SmartScreen prompt on first run.
- **Homebrew, Scoop and winget.** On macOS and Windows, running `install.sh` or `install.ps1` again upgrades nyxd.
  On Linux, the [package repositories](#package-repositories) deliver upgrades.
