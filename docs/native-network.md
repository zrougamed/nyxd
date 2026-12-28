# Native networking

For **daemon flags**, **systemd**, **`nyx` vs `nyxd`**, and the **`network.Backend`** abstraction, see [Networking overview](networking.md).

## Compose networks with their own bridge

A compose `networks:` entry may set both `bridge` (host interface name, ≤15 chars)
and `subnet` (IPv4 CIDR). Services that list that network attach to it; the gateway
is the first usable address in the subnet (e.g. `10.86.0.0/16` → `10.86.0.1`).
Embedded DNS listens on that gateway and answers only names registered there.
nftables drops forwarded traffic between distinct nyxd bridges. Services that omit
`networks` stay on `nyxbr0`.

```yaml
networks:
  runner:
    driver: bridge
    bridge: nyxbr-runner
    subnet: 10.86.0.0/16
services:
  job:
    image: runner:latest
    networks: [runner]
```

## No CNI binaries

The CNI plugins are separate binaries (`bridge`, `host-local`, `loopback`, `portmap`) that every host must
install and update, and that run on each container start and stop. The native driver does the same work inside
nyxd, with netlink calls from Go.

## What the native driver does

```
internal/network/native/
├── bridge.go    Core: bridge, veth, IPAM, netns, port mappings, nftables
└── manager.go   Manager: same interface as the CNI manager
```

### On container start (Setup)

```
1. ensureBridge()       → creates nyxbr0 (10.87.0.1/16), brings it up
                           idempotent (sync.Once), safe for concurrent calls
                           also installs host firewall ACCEPT rules (see below)
2. globalIPAM.allocate() → atomically assigns next free IP from 10.87.0.0/16
                            file-backed: /var/lib/nyxd/ipam/<hex-ip> → containerID
                            crash-safe: files survive daemon restart
3. createVethPair()     → best-effort RTM_DELLINK on computed host/peer names (stale crash recovery),
                            then RTM_NEWLINK with IFLA_INFO_KIND="veth"; names are a **short hash of the
                            full container ID** (≤IFNAMSIZ), so distinct IDs never collide on an 8-byte prefix.
4. attachVethToBridge() → RTM_SETLINK IFLA_MASTER=nyxbr0_index, brings host end up
5. moveVethToNetNS()    → RTM_NEWLINK IFLA_NET_NS_FD=<netns_fd>
                            renames peer to "eth0" inside the netns
                            enters netns via setns(2), assigns IP + default route
6. setLoUp()            → enters netns, RTM_NEWLINK IFF_UP on lo
7. addPortMappings()    → nft DNAT rules in table ip nyxd-nat
```

### Host firewall (UFW)

With `bridge-nf-call-iptables=1`, UFW’s FORWARD DROP blocks container↔container and INPUT can block embedded DNS to `10.87.0.1:53`. `ensureBridgeFirewall` inserts commented `iptables` ACCEPT rules at the head of FORWARD/INPUT for each bridge (same role as Docker’s `docker0` rules). See [networking.md](networking.md#host-firewalls-ufw--forward-drop).

### On container stop (Teardown)

```
1. removePortMappings() → delete nft rules for this containerID
2. deleteLink()         → RTM_DELLINK on host veth (peer disappears with netns)
3. globalIPAM.release() → os.Remove of the IPAM lease file
```

## IPAM design

Each lease is a file, so leases survive a crash:

```
/var/lib/nyxd/ipam/
├── 0a570002    → "web-1"              (10.87.0.2)
├── 0a570003    → "cache-1"            (10.87.0.3)
└── 0a570004    → "worker-1"           (10.87.0.4)
```

- Each file is named by the hex-encoded 32-bit IP address
- File content is the container ID
- Allocation: scan for lowest unused address, write atomically
- Release: find file with matching container ID content, remove
- Concurrent-safe via `sync.Mutex`
- Leases stay on disk across daemon restarts

## Port mappings

Published ports use nftables through the `nft` binary: the table and chains are created once, then each
mapping adds its rules. Without `nft`, a container with published ports does not start.

The nftables table created:

```nftables
table ip nyxd-nat {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
    # per-container DNAT rules added here, matched to the published host
    # address so transit traffic to the same port is not redirected:
    # fib daddr type local tcp dport 8080 dnat to 10.87.0.3:80
  }
  chain output {
    type nat hook output priority -100; policy accept;
    # same DNAT rules duplicated here so traffic to 127.0.0.1:8080 is rewritten
  }
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    oifname "nyxbr0" masquerade   # outbound container traffic
  }
}
```

A publish spec may pin the host address: `127.0.0.1:8080:80` keeps the port
reachable only from the host (the DNAT rule matches `ip daddr 127.0.0.1` and
has no prerouting entry), while `8080:80` publishes on every host address
(`fib daddr type local`). Without a host IP the DNAT still matches only the
host's own addresses, so traffic merely routed through the host toward
port 8080 elsewhere is left alone.

On daemon start, **native** mode best-effort enables
**`net.ipv4.conf.<bridge>.route_localnet=1`** on the nyxd bridge so IPv4
**localhost → published port → container** DNAT is routed. Without that sysctl,
`curl http://127.0.0.1:<hostPort>` often fails while the same port from another
machine works. It is set on the bridge only, so loopback stays non-routable on
other interfaces, and containers cannot reach the host's loopback services:
packets from the bridge to `127.0.0.0/8` are dropped, and an off-bridge host
reaches a container only through a published port or a reply to a connection
the container opened.

**IPv6:** published ports are IPv4 only; use `curl -4` or `http://127.0.0.1:...` if your resolver prefers `::1` for `localhost`.

## Switching between native and exec CNI

By default, `nyxd` uses **`-net-driver=native`**: in-process bridge/veth/IPAM
(`internal/network/native`). No `bridge` / `host-local` binaries under `/opt/cni/bin`.

To use standard CNI plugins instead:

```text
nyxd --net-driver=cni --cni-bin-dir=/opt/cni/bin --cni-conf-dir=/etc/cni/net.d --network=nyx
```

In code, both backends implement `network.Backend` and are passed to `supervisor.New`:

```go
// Native (default CLI flag)
import "github.com/zrougamed/nyxd/internal/network/native"
net := native.NewManager(logger)

// Exec-based CNI plugins
import "github.com/zrougamed/nyxd/internal/network"
net := network.NewManager("nyx", cfg.CNIConfDir, cfg.CNIBinDir)
```

## Kernel modules

```
bridge          # nyxbr0 bridge interface type
veth            # virtual ethernet pairs
br_netfilter    # iptables/nftables sees traffic crossing the bridge
nf_nat          # NAT connection tracking
nf_conntrack    # stateful packet tracking
nft_masq        # nftables masquerade target
nft_nat         # nftables NAT
nft_chain_nat   # nftables NAT chain hooks
```

See [Kernel requirements](kernel-requirements.md) for the full module list and sysctls.
