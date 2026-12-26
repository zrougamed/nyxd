# Kernel and system requirements

## Kernel Version

| Requirement | Minimum | Recommended |
|---|---|---|
| Kernel | 5.11 | **6.1 LTS** |
| overlayfs in user namespaces | 5.11 | 6.1 |
| cgroup v2 (resource limits) | 5.2 | 6.1 |
| Seccomp notify (crun) | 5.6 | 6.1 |
| nftables masquerade | 4.9 | 6.1 |

## Required Kernel Modules

Create `/etc/modules-load.d/nyxd.conf`:

```
# nyxd: required kernel modules
# Load at boot via systemd-modules-load.service

# Container rootfs (overlayfs)
overlay

# Container networking
bridge
veth
br_netfilter

# iptables / nftables (used by native network plugin)
ip_tables
iptable_nat
iptable_filter
nf_nat
nf_conntrack
nft_masq
nft_nat
nft_chain_nat
```

Seccomp / Seccomp BPF are **built into the kernel** (`CONFIG_SECCOMP`, `CONFIG_SECCOMP_FILTER`). There is no `seccomp` module to load.

Verify after boot (the file reports size 0, so read it instead of testing its size):

```bash
test -r /proc/sys/kernel/seccomp/actions_avail && cat /proc/sys/kernel/seccomp/actions_avail
```

Load immediately (without rebooting):

```bash
modprobe overlay bridge veth br_netfilter \
         ip_tables iptable_nat iptable_filter \
         nf_nat nf_conntrack nft_masq nft_nat nft_chain_nat
```

Verify loadable modules (seccomp is not a module, so it is not listed):

```bash
lsmod | grep -E 'overlay|bridge|veth|br_netfilter|ip_tables|nf_nat|nf_conntrack|nft'
```

## Required sysctls

Create `/etc/sysctl.d/99-nyxd.conf`:

```ini
# IP forwarding: containers need to route to the internet
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1

# Bridge netfilter: iptables/nftables must see bridged container traffic
net.bridge.bridge-nf-call-iptables = 1
net.bridge.bridge-nf-call-ip6tables = 1
net.bridge.bridge-nf-call-arptables = 1

# Asymmetric routing: don't drop valid container reply packets
net.ipv4.conf.all.rp_filter = 0
net.ipv4.conf.default.rp_filter = 0

# Connection tracking table size (tune to your workload)
net.netfilter.nf_conntrack_max = 131072

# Increase local port range for port-mapped containers
net.ipv4.ip_local_port_range = 1024 65535

# Disable IPv6 router advertisements on container bridge
net.ipv6.conf.nyxbr0.accept_ra = 0
```

Apply immediately:

```bash
sysctl --system
# or specifically:
sysctl -p /etc/sysctl.d/99-nyxd.conf
```

## crun Requirements

nyxd needs crun **1.4.4** or later, which fixes CVE-2022-27650 (non-empty inheritable capabilities). The nyxd packages
install your distribution's crun. By hand:

```bash
sudo apt-get install -y crun      # or dnf, zypper, apk, pacman
crun --version
```

If the distribution's version is too old, build it from [source](https://github.com/containers/crun#build).

### Capabilities

A rootful nyxd runs `crun` as root. crun needs these Linux capabilities on the **host process**:

```
CAP_SYS_ADMIN      # mount, unshare namespaces
CAP_NET_ADMIN      # veth creation, bridge setup, netns ops
CAP_MKNOD          # create device nodes in container /dev
CAP_SETUID         # drop to container user
CAP_SETGID         # drop to container group
CAP_SYS_CHROOT     # pivot_root into container rootfs
CAP_DAC_OVERRIDE   # read/write across container rootfs layers
```

Root has all of these by default. Without root, nyxd runs in a user namespace: see [Rootless](rootless.md).

## Filesystem Requirements

```
/var/lib/nyxd/        # base data dir (ext4 or xfs recommended, not tmpfs)
/run/nyxd/            # runtime state (tmpfs is fine, cleared on reboot)
/run/netns/           # network namespace bind-mounts
/opt/cni/bin/         # only with nyxd -net-driver=cni (see docs/networking.md)
```

See **[networking](/docs/operations/networking)** for default native networking vs optional CNI.

Disk space: allow **10 GB minimum** for image blob cache under `/var/lib/nyxd/images/`.

overlayfs requires the underlying filesystem to support `d_type` (directory entry type).
ext4 supports it by default, and xfs when `ftype=1`. Check with:

```bash
xfs_info /var/lib/nyxd | grep ftype            # xfs: ftype=1
tune2fs -l /dev/sdX | grep -o filetype         # ext4: prints filetype
```

## Check a host

[`docs/preflight.sh`](https://github.com/zrougamed/nyxd/blob/main/docs/preflight.sh) checks the kernel, modules,
sysctls, binaries and overlayfs. From a checkout:

```bash
sudo make preflight
```
