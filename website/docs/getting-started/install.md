# Installing nyxd on Linux

nyxd runs on any x86_64 or arm64 Linux host that meets the requirements below, from a Raspberry Pi to a server.

For what works on each system, rootful and rootless, see [Platform matrix](/docs/getting-started/platform-matrix).

## What you need on each Linux host

| Requirement | Notes |
|-------------|--------|
| **Linux** with **overlayfs**, **namespaces**, **cgroups** | Debian, Fedora, Ubuntu, Raspberry Pi OS 64-bit, cloud images, etc. |
| **Root** for `nyxd` | Needed for native networking and resource limits. Without root, nyxd runs [rootless](#rootless-no-root-at-all). |
| **crun** | `apt install crun`, `dnf install crun`, or build from source. |
| **Kernel modules** | See [kernel requirements](/docs/operations/kernel-requirements): `overlay`, `bridge`, `veth`, `br_netfilter`, nftables NAT, etc. |
| **nftables** (`nft`) | Used by the native network driver to publish ports. Packages and `install.sh` newer than 1.5.0 install it; with 1.5.0 or older, add your distribution's `nftables` package where `nft` is missing. |
| **Go 1.27+** (build only) | On the target host or cross-compile from a dev machine. |

Networking defaults to **`-net-driver=native`** (no `/opt/cni/bin`). See [networking](/docs/operations/networking).

## Quick install

One command per platform. On Linux it adds the nyxd package repository for your package manager and
installs from it (so your system's upgrades keep nyxd current); on macOS and Windows it downloads the
release and checks it against the signed `checksums.txt`. Either way `nyxd` is set up as a service that
starts at boot. It takes well under a minute; [Get started](/get-started) walks through it for your system,
up to your first container.

```bash
# Linux and macOS
curl -fsSL https://pkgs.nyxd.io/install.sh | sh
```

```powershell
# Windows (PowerShell, no admin rights needed once WSL is enabled)
irm https://pkgs.nyxd.io/install.ps1 | iex
```

What it does:

| Platform | Installs | Service |
|----------|----------|---------|
| Debian, Ubuntu, Fedora, RHEL, Rocky, openSUSE, Arch, Alpine | the nyxd package repository ([below](#package-repositories)) and the `nyxd` package from it, so upgrades and removal go through your package manager; `crun` comes as a dependency | enabled and started for the init system in use |
| Any other Linux (Void, Gentoo, Slackware, ...) | `nyxd`, `nyx` in `/usr/local/bin`; installs `crun` when it can | same |
| Linux, `--rootless` | `nyxd`, `nyx` in `~/.local/bin`, no root | systemd **user** service |
| macOS | `nyx` in `/usr/local/bin`, vfkit (Homebrew), the nyx VM that runs `nyxd` | launchd agent runs `nyx machine run` at login ([macOS](/docs/getting-started/macos)) |
| Windows | `nyx.exe` in `%LOCALAPPDATA%\Programs\nyx` (added to `PATH`), the nyx WSL2 distro | logon task "nyx machine" runs `nyx machine start` |

The service is set up for **systemd**, **OpenRC**, **runit** or **SysV init**, whichever the machine runs (no
running init, as in a container: it says how to start `nyxd` by hand). Options:

```bash
curl -fsSL .../install.sh | sh -s -- --version v1.5.0     # a given release
curl -fsSL .../install.sh | sh -s -- --method package      # the release package once, no repository
curl -fsSL .../install.sh | sh -s -- --method binary       # skip the native package
curl -fsSL .../install.sh | sh -s -- --rootless            # per user, no root daemon
curl -fsSL .../install.sh | sh -s -- --no-start            # set up and enable, do not start
curl -fsSL .../install.sh | sh -s -- --uninstall [--purge] # --purge also deletes images and containers
```

Afterwards, let your user talk to the daemon without sudo (log in again afterwards):

```bash
sudo usermod -aG nyx "$USER"      # Alpine: sudo addgroup "$USER" nyx
nyx ping
```

## Package repositories

The quick install adds these for you. To set one up by hand (or in configuration management), with the
same signing key as the releases (fingerprint `C910 E8A2 2680 CCCB BB7E  6ED2 F0DC FE8A 242B 1E99`):

**Debian, Ubuntu** (amd64, arm64)

```bash
sudo curl -fsSLo /usr/share/keyrings/nyxd.gpg https://pkgs.nyxd.io/nyxd.gpg
echo "deb [signed-by=/usr/share/keyrings/nyxd.gpg] https://pkgs.nyxd.io/apt stable main" | sudo tee /etc/apt/sources.list.d/nyxd.list
sudo apt-get update && sudo apt-get install -y nyxd
```

**Fedora, RHEL, Rocky, AlmaLinux, CentOS Stream** (x86_64, aarch64)

```bash
sudo curl -fsSLo /etc/yum.repos.d/nyxd.repo https://pkgs.nyxd.io/rpm/nyxd.repo
sudo dnf install -y nyxd          # dnf imports the key on first use
```

**openSUSE, SLES**

```bash
sudo zypper addrepo --refresh https://pkgs.nyxd.io/rpm/nyxd.repo
sudo zypper --gpg-auto-import-keys install -y nyxd
```

**Alpine** (x86_64, aarch64)

```bash
sudo wget -qO /etc/apk/keys/nyxd.rsa.pub https://pkgs.nyxd.io/alpine/nyxd.rsa.pub
echo https://pkgs.nyxd.io/alpine | sudo tee -a /etc/apk/repositories
sudo apk add nyxd nftables        # nftables: needed with 1.5.0 or older
```

**Arch Linux** (x86_64; aarch64 for Arch Linux ARM)

```bash
curl -fsSL https://pkgs.nyxd.io/nyxd.asc | sudo pacman-key --add -
sudo pacman-key --lsign-key C910E8A22680CCCBBB7E6ED2F0DCFE8A242B1E99
printf '[nyxd]\nServer = https://pkgs.nyxd.io/arch/$arch\n' | sudo tee -a /etc/pacman.conf
sudo pacman -Sy nyxd
```

`apt upgrade`, `dnf upgrade`, `zypper update`, `apk upgrade` or `pacman -Syu` installs new nyxd
releases. The repositories keep the last five releases.

## Install from a release package

Each [release](https://github.com/zrougamed/nyxd/releases) has signed packages for amd64 and arm64.
They install `nyxd` and `nyx` to `/usr/bin`, pull in `crun`, create the `nyx` group, and **install, enable and
start the service** for your init system (an upgrade restarts it, removal stops and disables it). Check the
signature first ([verifying downloads](https://github.com/zrougamed/nyxd/blob/main/docs/packaging.md#verifying-downloads-users)).

```bash
sudo apt install ./nyxd_<version>_amd64.deb                 # Debian, Ubuntu
sudo dnf install ./nyxd-<version>-1.x86_64.rpm              # Fedora, RHEL, Rocky, Alma
sudo pacman -U nyxd-<version>-1-x86_64.pkg.tar.zst          # Arch Linux
sudo apk add --allow-untrusted ./nyxd_<version>_x86_64.apk  # Alpine (after checking its .sig)
```

To install without starting it (images built for later, configuration first), put `NYXD_NO_START=1` in
`/etc/default/nyxd` before installing.

## Managing the service

Settings live in **`/etc/default/nyxd`** for every init system; restart after a change:

```bash
NYXD_OPTS="-log-level info -net-driver native"   # any nyxd flags (nyxd -h)
NYXD_NO_START=0                                  # 1: package installs/upgrades do not (re)start it
```

| Init system | Status / restart | Logs |
|-------------|------------------|------|
| systemd | `systemctl status nyxd` / `systemctl restart nyxd` | `journalctl -u nyxd` |
| OpenRC | `rc-service nyxd status` / `rc-service nyxd restart` | `/var/log/nyxd.log` |
| runit | `sv status nyxd` / `sv restart nyxd` | runit's log (stderr) |
| SysV | `/etc/init.d/nyxd status` / `/etc/init.d/nyxd restart` | `/var/log/nyxd.log` |

`/usr/lib/nyxd/nyxd-service` (`/usr/local/lib/nyxd/` for `install.sh` binary installs) does the same on any of
them: `nyxd-service status|restart|setup|teardown|detect`.

## Install to `/usr/bin`

From a repo build:

```bash
sudo make install-usr
# equivalent: sudo make install BINDIR=/usr/bin
```

## Rootless (no root at all)

Run **`nyxd` as your normal user** and it switches to rootless mode on its own: it creates a user namespace,
keeps data in `~/.local/share/nyxd`, and listens on `$XDG_RUNTIME_DIR/nyxd/nyxd.sock`, which `nyx` finds
automatically. Requirements, limits and the systemd user unit are in **[Rootless](/docs/operations/rootless)**.

## Windows

On Windows, `nyx.exe` runs `nyxd` in its own small WSL2 distro: `nyx machine init` then `nyx machine start`.
See **[Windows](/docs/getting-started/windows)**.

## Use `nyx` without sudo (rootful daemon)

With a **rootful** `nyxd`, the **`nyx` client** can run as a normal user if it can open the control socket.

The packages and installers set this up with the group `nyx`: only step 2 is left, with `nyx` as the group. By hand:

1. **Create a group**, for example `nyxd`:

   ```bash
   sudo getent group nyxd >/dev/null || sudo groupadd --system nyxd
   ```

2. **Add your user** to that group, then **log out and back in** (or `newgrp nyxd`) so `id` lists `nyxd` among your groups:

   ```bash
   sudo usermod -aG nyxd "$USER"
   ```

3. Start **nyxd** with **`--socket-group=nyxd`**. The daemon keeps **`/run/nyxd/nyxd.sock`** at mode **`0660`** and **`chown`s it to `root:nyxd`**, so anyone in group `nyxd` can connect.

   ```bash
   sudo nyxd --base-dir=/var/lib/nyxd --socket-group=nyxd
   ```

   With **systemd**, append `--socket-group=nyxd` to `ExecStart=` in **`nyxd.service`** (the group must exist before the unit starts).

4. Install **`nyx`** (and **`nyxd`**) to **`PATH`**, for example `/usr/bin`. Access is controlled by the socket, not by the file mode of `nyx`:

   ```bash
   sudo make install-usr
   ```

5. As your user: `nyx ping`, `nyx ps`, `nyx run -d …` without `sudo`.

Socket-group membership is **root-equivalent for container operations**: the API accepts
`privileged`, capability changes, host bind mounts, and host networking. Treat the `nyx` /
`nyxd` group like the `docker` group and add only trusted operators.

## Build on the target host

```bash
git clone https://github.com/zrougamed/nyxd.git
cd nyxd
make build build-nyx
sudo make install              # default: /usr/local/bin
# or system-wide:
sudo make install-usr          # nyxd + nyx → /usr/bin
# or:   sudo make install BINDIR=/usr/bin
```

## Cross-compile (e.g. arm64 from x86_64)

```bash
make build-arm64
# Example: copy to an arm64 host (replace user/hostname/path)
scp bin/nyxd-arm64 myarm64:/tmp/nyxd && ssh myarm64 'sudo install -m 755 /tmp/nyxd /usr/local/bin/nyxd'
```

Build the **nyx** client for `GOOS=linux GOARCH=arm64` the same way.

## Optional: CNI plugins

Only if you set **`nyxd -net-driver=cni`**:

```bash
sudo make install-cni
```

## systemd

```bash
sudo cp packaging/linux/nyxd.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now nyxd
```

The unit starts `/usr/bin/nyxd` (install with `make install-usr`) and gives the `nyx` group access to the socket, so the
group must exist.

## Data directories

Default **`--base-dir=/var/lib/nyxd`**. Ensure the filesystem is persistent (SD card or USB disk), not a tiny tmpfs-only root.

Only **one nyxd** may use a given base-dir at a time: the daemon takes an exclusive non-blocking flock on **`{base-dir}/run/nyxd-daemon.lock`**. A second start exits with an error instead of corrupting state.

## SD cards: keep logs in memory

Container logs are small, constant writes, which wear an SD card out over months. On a Raspberry
Pi or another SD-card host, put them on a tmpfs with `-log-dir` and keep them small:

```bash
# /etc/default/nyxd (or the service's environment)
NYXD_OPTS="-log-dir /run/nyxd/logs -log-max-size 1m -log-max-files 2"
```

- `/run` is a tmpfs on systemd and OpenRC hosts. Each container then keeps at most
  `-log-max-size` × `-log-max-files` of logs in RAM (2 MiB here), so size them for your memory.
- **The logs are gone after a reboot.** `nyx logs` works as before until then.
- Mount the data partition with `noatime` so reads do not cause writes either.
- To check the effect, compare the card's written sectors (field 10 of
  `grep mmcblk0 /proc/diskstats`) over an hour before and after the change.
- A USB SSD for `--base-dir` keeps images and volumes off the card too.

## Next steps

- **[Usage](/docs/getting-started/usage)**: `nyx` commands and `curl` examples  
- **[OpenAPI spec](https://raw.githubusercontent.com/zrougamed/nyxd/main/docs/openapi.yaml)**: HTTP API contract  
- **[Networking](/docs/operations/networking)**: native vs CNI, `nyx run` / stop behavior  
- **[QEMU Alpine](/docs/operations/qemu-alpine)**: try nyxd in an Alpine 3.23 VM  

## Security scanning (dev machine)

From the repo root (install [Trivy](https://aquasecurity.github.io/trivy/) and [Grype](https://github.com/anchore/grype) first):

```bash
make scan-trivy
make scan-grype
# or both:
make scan
```
