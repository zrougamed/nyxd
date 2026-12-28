//go:build linux

// Package native implements container networking entirely in Go.
// Zero external CNI binaries. Zero external dependencies beyond golang.org/x/sys.
//
// What this replaces:
//   - bridge   CNI plugin  → creates nyxbr0, veth pair, moves peer into netns
//   - host-local CNI plugin → in-process IPAM using a simple file-locked bitmap
//   - loopback CNI plugin  → sets lo up inside the netns
//   - portmap  CNI plugin  → nftables DNAT rules via netlink
//
// All netlink operations use raw syscalls (RTM_* messages) via golang.org/x/sys/unix.
// No netlink library dependency.
package native

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/zrougamed/nyxd/internal/network"

	"golang.org/x/sys/unix"
)

// bridgeConf is the host bridge + IPAM parameters for one native network.
type bridgeConf struct {
	Bridge  string
	Subnet  string
	Gateway string
}

func defaultBridgeConf() bridgeConf {
	cidr, gw := network.Active()
	return bridgeConf{Bridge: BridgeName, Subnet: cidr, Gateway: gw}
}

func bridgeConfFromOpts(opts *network.SetupOptions) (bridgeConf, error) {
	def := defaultBridgeConf()
	if opts == nil || strings.TrimSpace(opts.Bridge) == "" {
		return def, nil
	}
	conf := bridgeConf{
		Bridge:  strings.TrimSpace(opts.Bridge),
		Subnet:  strings.TrimSpace(opts.Subnet),
		Gateway: strings.TrimSpace(opts.Gateway),
	}
	if err := validateNativeBridgeName(conf.Bridge); err != nil {
		return bridgeConf{}, err
	}
	if conf.Subnet == "" || conf.Gateway == "" {
		return bridgeConf{}, fmt.Errorf("native network: bridge %q requires subnet and gateway", conf.Bridge)
	}
	if _, ipnet, err := net.ParseCIDR(conf.Subnet); err != nil {
		return bridgeConf{}, fmt.Errorf("native network: subnet %q: %w", conf.Subnet, err)
	} else if ones, bits := ipnet.Mask.Size(); bits != 32 || ones > 30 {
		// /31 and /32 have no usable host range for gateway+containers.
		return bridgeConf{}, fmt.Errorf("native network: subnet %q: need IPv4 prefix length <= 30", conf.Subnet)
	}
	if net.ParseIP(conf.Gateway).To4() == nil {
		return bridgeConf{}, fmt.Errorf("native network: gateway %q: invalid IPv4", conf.Gateway)
	}
	return conf, nil
}

// validateNativeBridgeName restricts custom bridges to the nyxbr* namespace so
// Setup cannot attach to or address foreign host interfaces (docker0, eth0, …).
func validateNativeBridgeName(name string) error {
	if name == "" {
		return fmt.Errorf("native network: empty bridge name")
	}
	if len(name) > 15 {
		return fmt.Errorf("native network: bridge name %q longer than 15 characters", name)
	}
	if name != BridgeName && !strings.HasPrefix(name, "nyxbr") {
		return fmt.Errorf("native network: bridge name %q must start with \"nyxbr\"", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return fmt.Errorf("native network: bridge name %q has invalid character %q", name, r)
	}
	return nil
}

// containerBridge remembers which bridgeConf each container used (for Teardown IPAM).
var (
	containerBridgeMu sync.Mutex
	containerBridge   = map[string]bridgeConf{}
)

func rememberBridge(containerID string, conf bridgeConf) {
	containerBridgeMu.Lock()
	containerBridge[containerID] = conf
	containerBridgeMu.Unlock()
}

func forgetBridge(containerID string) (bridgeConf, bool) {
	containerBridgeMu.Lock()
	conf, ok := containerBridge[containerID]
	delete(containerBridge, containerID)
	containerBridgeMu.Unlock()
	return conf, ok
}

// tryEnableRouteLocalnet allows IPv4 DNAT from 127.0.0.1 to a bridge-routed
// container IP (nft output) to be forwarded; without it, published ports often
// work from other hosts but not from curl http://localhost:PORT. It is set on
// the nyxd bridge only, not on "all", so loopback stays non-routable on every
// other interface.
func tryEnableRouteLocalnet(bridge string, log *slog.Logger) {
	if bridge == "" {
		bridge = BridgeName
	}
	p := "/proc/sys/net/ipv4/conf/" + bridge + "/route_localnet"
	if err := os.WriteFile(p, []byte("1\n"), 0o644); err != nil {
		log.Warn("route_localnet", "path", p, "err", err)
	}
}

// tryEnableIPv4Forwarding sets net.ipv4.ip_forward so traffic from the bridge
// subnet can be forwarded and SNATed toward the host's default route.
func tryEnableIPv4Forwarding(log *slog.Logger) {
	p := "/proc/sys/net/ipv4/ip_forward"
	if err := os.WriteFile(p, []byte("1\n"), 0o644); err != nil {
		log.Warn("ip_forward", "path", p, "err", err)
	}
}

const (
	// BridgeName is the host-side bridge interface for all nyxd containers.
	BridgeName = "nyxbr0"
	// ContainerSubnet is the default IP range of containers.
	ContainerSubnet = network.DefaultSubnet
	// GatewayIP is the default IP of nyxbr0, the gateway of containers.
	GatewayIP = network.DefaultGateway
	// MTU for veth pairs and the bridge.
	MTU = 1500
	// NetNSDir is where bind-mounted network namespaces are stored.
	NetNSDir = "/run/nyxd/netns"
)

// vethInfoPeer is the netlink nested attribute type for the veth peer spec
// (linux/if_link.h: VETH_INFO_PEER).
const vethInfoPeer = 1

// Setup configures networking for a new container:
//  1. Ensures the target bridge exists and is up (default nyxbr0, or opts.Bridge)
//  2. Allocates an IP from that bridge's subnet
//  3. Creates a veth pair: host-side joins the bridge, peer goes into the container netns
//  4. Sets lo up inside the netns
//  5. Adds nftables DNAT rules for any port mappings
//  6. Optionally adds an nft forward drop for compose internal networks (opts.Internal).
//
// Returns the allocated container IP.
func Setup(ctx context.Context, containerID, netNSPath string, ports []network.PortMapping, opts *network.SetupOptions, log *slog.Logger) (string, error) {
	internal := opts != nil && opts.Internal
	conf, err := bridgeConfFromOpts(opts)
	if err != nil {
		return "", err
	}

	// 1. Bridge
	if err := ensureBridgeConf(conf, log); err != nil {
		return "", fmt.Errorf("bridge: %w", err)
	}

	// 2. IPAM
	ipam, err := getIPAMFor(conf.Subnet, conf.Gateway)
	if err != nil {
		return "", fmt.Errorf("ipam: %w", err)
	}
	ip, err := ipam.allocate(containerID)
	if err != nil {
		return "", fmt.Errorf("ipam: %w", err)
	}
	log.Debug("ip allocated", "container", containerID, "ip", ip, "bridge", conf.Bridge)

	rollbackIPAM := func() { _ = ipam.release(containerID) }

	// 3. Veth + netns plumbing
	hostVeth, peerVeth := vethNames(containerID)
	// Best-effort: drop stale interfaces from a crashed run or older naming that
	// could leave RTM_NEWLINK failing with EEXIST.
	_ = deleteLink(hostVeth)
	_ = deleteLink(peerVeth)
	if err := createVethPair(hostVeth, peerVeth, log); err != nil {
		rollbackIPAM()
		return "", fmt.Errorf("veth: %w", err)
	}

	if err := attachVethToBridge(hostVeth, conf.Bridge, log); err != nil {
		deleteLink(hostVeth) //nolint:errcheck
		rollbackIPAM()
		return "", fmt.Errorf("attach bridge: %w", err)
	}

	if err := moveVethToNetNS(peerVeth, netNSPath, ip, conf.Gateway, conf.Subnet, log); err != nil {
		deleteLink(hostVeth) //nolint:errcheck
		rollbackIPAM()
		return "", fmt.Errorf("move veth: %w", err)
	}

	// 4. Loopback inside netns
	if err := setLoUp(netNSPath); err != nil {
		// Non-fatal — container still has eth0
		log.Warn("set lo up", "container", containerID, "err", err)
	}

	// 4b. Source-address enforcement for this bridge port.
	if err := addAntiSpoof(containerID, ip, log); err != nil {
		deleteLink(hostVeth) //nolint:errcheck
		rollbackIPAM()
		return "", fmt.Errorf("anti-spoof: %w", err)
	}

	// 5. Port mappings
	if len(ports) > 0 {
		if err := addPortMappings(containerID, ip, ports, log); err != nil {
			// Roll back host networking so we do not leave a running container without published ports
			// while the user believes -p succeeded.
			removeAntiSpoof(containerID, log) //nolint:errcheck
			deleteLink(hostVeth)              //nolint:errcheck
			rollbackIPAM()
			return "", fmt.Errorf("port mappings: %w", err)
		}
	}

	// 6. Compose internal: block IPv4 egress outside the bridge CIDR (nft forward).
	if internal {
		if err := addInternalEgressBlock(containerID, ip, conf.Subnet, log); err != nil {
			removePortMappings(containerID, log) //nolint:errcheck
			removeAntiSpoof(containerID, log)    //nolint:errcheck
			deleteLink(hostVeth)                 //nolint:errcheck
			rollbackIPAM()
			return "", fmt.Errorf("internal network egress: %w", err)
		}
	}

	rememberBridge(containerID, conf)
	return ip, nil
}

// Teardown removes all network resources for a container:
//   - releases its IPAM allocation
//   - deletes the host-side veth (peer disappears with the netns)
//   - removes nftables port-mapping rules
//   - removes compose internal egress filter rules when present
func Teardown(ctx context.Context, containerID string, log *slog.Logger) error {
	var errs []error

	if err := removeInternalEgressBlock(containerID, log); err != nil {
		errs = append(errs, fmt.Errorf("remove internal filter: %w", err))
	}

	if err := removeAntiSpoof(containerID, log); err != nil {
		errs = append(errs, fmt.Errorf("remove anti-spoof: %w", err))
	}

	if err := removePortMappings(containerID, log); err != nil {
		errs = append(errs, fmt.Errorf("remove portmap: %w", err))
	}

	hostVeth, _ := vethNames(containerID)
	if err := deleteLink(hostVeth); err != nil && !isNotExist(err) {
		errs = append(errs, fmt.Errorf("delete veth: %w", err))
	}

	conf, ok := forgetBridge(containerID)
	if !ok {
		conf = defaultBridgeConf()
	}
	if ipam, err := getIPAMFor(conf.Subnet, conf.Gateway); err != nil {
		errs = append(errs, fmt.Errorf("ipam: %w", err))
	} else if err := ipam.release(containerID); err != nil {
		errs = append(errs, fmt.Errorf("ipam release: %w", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("teardown %s: %v", containerID, errs)
	}
	return nil
}

// ─── Bridge ───────────────────────────────────────────────────────────────────

var (
	bridgeReadyMu sync.Mutex
	bridgeReady   = map[string]error{} // bridge name → nil once created, or last error
)

// ensureBridge creates the default nyxbr0 bridge (daemon EnsureNetwork path).
func ensureBridge(log *slog.Logger) error {
	return ensureBridgeConf(defaultBridgeConf(), log)
}

// ensureBridgeConf creates conf.Bridge if needed and installs egress NAT for its subnet.
func ensureBridgeConf(conf bridgeConf, log *slog.Logger) error {
	bridgeReadyMu.Lock()
	err, ok := bridgeReady[conf.Bridge]
	if ok && err == nil {
		bridgeReadyMu.Unlock()
		tryEnableIPv4Forwarding(log)
		tryEnableRouteLocalnet(conf.Bridge, log)
		if err := ensureContainerEgressNAT(conf, log); err != nil {
			log.Warn("container egress nat", "err", err)
		}
		ensureBridgeDropRules(conf, log)
		ensureBridgeIsolation(conf, log)
		// Re-assert every call: UFW reload can wipe our ACCEPT rules.
		ensureBridgeFirewall(conf.Bridge, log)
		return nil
	}
	err = createBridgeConf(conf, log)
	bridgeReady[conf.Bridge] = err
	bridgeReadyMu.Unlock()
	if err != nil {
		bridgeReadyMu.Lock()
		delete(bridgeReady, conf.Bridge) // allow retry
		bridgeReadyMu.Unlock()
		return err
	}
	tryEnableIPv4Forwarding(log)
	tryEnableRouteLocalnet(conf.Bridge, log)
	if err := ensureContainerEgressNAT(conf, log); err != nil {
		log.Warn("container egress nat", "err", err)
	}
	ensureBridgeDropRules(conf, log)
	ensureBridgeIsolation(conf, log)
	ensureBridgeFirewall(conf.Bridge, log)
	return nil
}

// ensureBridgeDropRules installs the two always-on filters for a bridge:
//   - containers cannot reach the host's loopback services (packets from the
//     bridge to 127.0.0.0/8 are dropped before routing);
//   - off-bridge hosts reach a container only through a published port or a
//     reply to traffic the container started, never an arbitrary container
//     port that happens to be routable.
//
// Both are idempotent and re-asserted on every ensureBridgeConf call.
func ensureBridgeDropRules(conf bridgeConf, log *slog.Logger) {
	if err := ensureNftFilterTable(); err != nil {
		log.Warn("bridge drop rules: filter table", "err", err)
		return
	}
	_, subnet, err := net.ParseCIDR(conf.Subnet)
	if err != nil {
		log.Warn("bridge drop rules: subnet", "subnet", conf.Subnet, "err", err)
		return
	}

	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	addOnce := func(chain, comment, rule string) {
		lines, err := nftListChainLines("nyxd-filter", chain)
		if err != nil {
			log.Warn("bridge drop rules: list", "chain", chain, "err", err)
			return
		}
		for _, ln := range lines {
			if strings.Contains(ln, comment) {
				return
			}
		}
		if err := runNftUnlocked(rule); err != nil {
			log.Warn("bridge drop rule", "chain", chain, "err", err)
		}
	}

	noLoop := "nyxd-noloopback-" + conf.Bridge
	addOnce("prerouting", noLoop, fmt.Sprintf(
		`nft add rule ip nyxd-filter prerouting iifname %q ip daddr 127.0.0.0/8 drop comment %q`,
		conf.Bridge, noLoop,
	))

	// Published traffic is DNAT (accepted first); a reply to traffic the
	// container started is ESTABLISHED (never "new"). Anything else arriving
	// from off-bridge and addressed into the subnet is a new unsolicited
	// connection to an unpublished port, and is dropped. The accept must
	// precede the drop in the chain.
	ingressOK := "nyxd-ingress-dnat-" + conf.Bridge
	addOnce("forward", ingressOK, fmt.Sprintf(
		`nft add rule ip nyxd-filter forward iifname != %q oifname %q ct status dnat accept comment %q`,
		conf.Bridge, conf.Bridge, ingressOK,
	))
	ingress := "nyxd-ingress-" + conf.Bridge
	addOnce("forward", ingress, fmt.Sprintf(
		`nft add rule ip nyxd-filter forward iifname != %q oifname %q ip daddr %s ct state new drop comment %q`,
		conf.Bridge, conf.Bridge, subnet.String(), ingress,
	))
}

// ensureBridgeIsolation drops forwarded traffic between distinct nyxd bridges so
// a compose stack on its own bridge cannot ingress another stack's bridge.
func ensureBridgeIsolation(conf bridgeConf, log *slog.Logger) {
	if err := ensureNftFilterTable(); err != nil {
		log.Warn("bridge isolation: filter table", "err", err)
		return
	}
	bridgeReadyMu.Lock()
	others := make([]string, 0, len(bridgeReady))
	for name, err := range bridgeReady {
		if err == nil && name != conf.Bridge {
			others = append(others, name)
		}
	}
	bridgeReadyMu.Unlock()

	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()
	for _, other := range others {
		for _, pair := range [][2]string{{conf.Bridge, other}, {other, conf.Bridge}} {
			comment := fmt.Sprintf("nyxd-bridge-iso-%s-%s", pair[0], pair[1])
			lines, err := nftListChainLines("nyxd-filter", "forward")
			if err != nil {
				log.Warn("bridge isolation list", "err", err)
				return
			}
			exists := false
			for _, ln := range lines {
				if strings.Contains(ln, comment) {
					exists = true
					break
				}
			}
			if exists {
				continue
			}
			rule := fmt.Sprintf(
				`nft add rule ip nyxd-filter forward iifname %q oifname %q drop comment %q`,
				pair[0], pair[1], comment,
			)
			if err := runNftUnlocked(rule); err != nil {
				log.Warn("bridge isolation rule", "from", pair[0], "to", pair[1], "err", err)
			}
		}
	}
}

func createBridgeConf(conf bridgeConf, log *slog.Logger) error {
	fd, err := unixSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	// Reuse only an existing *bridge* we own by name. Never adopt eth0/docker0
	// or add addresses to a non-bridge interface.
	if linkExists(conf.Bridge) {
		if !isLinuxBridge(conf.Bridge) {
			return fmt.Errorf("link %q exists but is not a Linux bridge", conf.Bridge)
		}
		log.Debug("bridge already exists", "name", conf.Bridge)
		return ensureBridgeIP(fd, conf)
	}

	// RTM_NEWLINK: create bridge interface.
	req := newNetlinkMsg(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_CREATE|unix.NLM_F_EXCL|unix.NLM_F_ACK)
	ifinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	req.addAttrString(unix.IFLA_IFNAME, conf.Bridge)
	req.addAttrUint32(unix.IFLA_MTU, MTU)

	// IFLA_LINKINFO → IFLA_INFO_KIND = "bridge"
	linkinfo := newNestedAttr(unix.IFLA_LINKINFO)
	linkinfo.addAttrString(unix.IFLA_INFO_KIND, "bridge")
	req.addNested(linkinfo)

	if err := netlinkDo(fd, req); err != nil {
		return fmt.Errorf("create bridge %s: %w", conf.Bridge, err)
	}
	log.Info("bridge created", "name", conf.Bridge, "subnet", conf.Subnet, "gateway", conf.Gateway)

	if err := ensureBridgeIP(fd, conf); err != nil {
		return err
	}

	// Bring bridge up.
	return linkSetUp(fd, conf.Bridge)
}

// ensureBridgeIP assigns the gateway address to the bridge if not already set.
func ensureBridgeIP(fd int, conf bridgeConf) error {
	_, subnet, err := net.ParseCIDR(conf.Subnet)
	if err != nil {
		return fmt.Errorf("bridge subnet: %w", err)
	}
	gwIP := net.ParseIP(conf.Gateway).To4()
	if gwIP == nil {
		return fmt.Errorf("bridge gateway: invalid IPv4 %q", conf.Gateway)
	}
	return addAddr(fd, conf.Bridge, gwIP, subnet)
}

// ─── Veth pair ────────────────────────────────────────────────────────────────

func createVethPair(host, peer string, log *slog.Logger) error {
	fd, err := unixSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	req := newNetlinkMsg(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_CREATE|unix.NLM_F_EXCL|unix.NLM_F_ACK)
	ifinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	req.addAttrString(unix.IFLA_IFNAME, host)
	req.addAttrUint32(unix.IFLA_MTU, MTU)

	// IFLA_LINKINFO → IFLA_INFO_KIND = "veth" → IFLA_INFO_DATA → VETH_INFO_PEER
	linkinfo := newNestedAttr(unix.IFLA_LINKINFO)
	linkinfo.addAttrString(unix.IFLA_INFO_KIND, "veth")
	infoData := newNestedAttr(unix.IFLA_INFO_DATA)
	peerInfo := newNestedAttr(vethInfoPeer)
	peerIfinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC}
	peerInfo.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&peerIfinfo))[:])
	peerInfo.addAttrString(unix.IFLA_IFNAME, peer)
	peerInfo.addAttrUint32(unix.IFLA_MTU, MTU)
	infoData.addNested(peerInfo)
	linkinfo.addNested(infoData)
	req.addNested(linkinfo)

	if err := netlinkDo(fd, req); err != nil {
		return fmt.Errorf("create veth %s/%s: %w", host, peer, err)
	}
	log.Debug("veth pair created", "host", host, "peer", peer)
	return nil
}

// attachVethToBridge sets host veth's master to the bridge and brings it up.
func attachVethToBridge(vethName, bridgeName string, log *slog.Logger) error {
	fd, err := unixSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	bridgeIdx, err := linkIndex(bridgeName)
	if err != nil {
		return fmt.Errorf("bridge index: %w", err)
	}

	// RTM_SETLINK: set master
	req := newNetlinkMsg(unix.RTM_SETLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	vethIdx, err := linkIndex(vethName)
	if err != nil {
		return err
	}
	ifinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC, Index: int32(vethIdx)}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	req.addAttrUint32(unix.IFLA_MASTER, uint32(bridgeIdx))
	if err := netlinkDo(fd, req); err != nil {
		return fmt.Errorf("set master: %w", err)
	}

	return linkSetUp(fd, vethName)
}

// moveVethToNetNS moves peer veth into the container's network namespace,
// assigns it IP address + default route, and brings it up.
func moveVethToNetNS(peerVeth, netNSPath, containerIP, gateway, subnetCIDR string, log *slog.Logger) error {
	// Open the target netns fd.
	nsFd, err := unix.Open(netNSPath, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open netns %s: %w", netNSPath, err)
	}
	defer unix.Close(nsFd)

	fd, err := unixSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	// Move peer into netns via RTM_NEWLINK + IFLA_NET_NS_FD.
	peerIdx, err := linkIndex(peerVeth)
	if err != nil {
		return err
	}
	req := newNetlinkMsg(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	ifinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC, Index: int32(peerIdx)}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	req.addAttrUint32(unix.IFLA_NET_NS_FD, uint32(nsFd))
	req.addAttrString(unix.IFLA_IFNAME, "eth0") // rename to eth0 inside netns
	if err := netlinkDo(fd, req); err != nil {
		return fmt.Errorf("move peer to netns: %w", err)
	}

	// Now configure inside the netns.
	return inNetNS(netNSPath, func() error {
		fd2, err := unixSocket()
		if err != nil {
			return err
		}
		defer unix.Close(fd2)

		ip := net.ParseIP(containerIP).To4()
		_, subnet, err := net.ParseCIDR(subnetCIDR)
		if err != nil {
			return fmt.Errorf("container subnet: %w", err)
		}

		if err := addAddr(fd2, "eth0", ip, subnet); err != nil {
			return fmt.Errorf("add addr to eth0: %w", err)
		}
		if err := linkSetUp(fd2, "eth0"); err != nil {
			return fmt.Errorf("eth0 up: %w", err)
		}

		gw := net.ParseIP(gateway).To4()
		return addDefaultRoute(fd2, gw)
	})
}

// setLoUp brings the loopback interface up inside a netns.
func setLoUp(netNSPath string) error {
	return inNetNS(netNSPath, func() error {
		fd, err := unixSocket()
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		return linkSetUp(fd, "lo")
	})
}

// ─── IPAM ─────────────────────────────────────────────────────────────────────

var (
	ipamMu    sync.Mutex
	ipamByNet = map[string]*ipam{} // subnet|gateway → allocator
)

// resetIPAMForTest clears cached allocators (tests that change NYXD_IPAM_DIR).
func resetIPAMForTest() {
	ipamMu.Lock()
	ipamByNet = map[string]*ipam{}
	ipamMu.Unlock()
}

func ipamRootDir() string {
	dir := strings.TrimSpace(os.Getenv("NYXD_IPAM_DIR"))
	if dir == "" {
		def := "/var/lib/nyxd/ipam"
		if ipamRootWritable(def) {
			return def
		}
		dir = filepath.Join(os.TempDir(), "nyxd-ipam")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		panic("ipam dir: cannot create " + dir + ": " + err.Error())
	}
	return dir
}

// ipamRootWritable is true when dir exists (or can be created) and a file can
// be written there. MkdirAll alone is not enough: the path may already exist
// but be owned by root.
func ipamRootWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".nyxd-write-probe")
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

// getIPAM returns the allocator for the default bridge subnet.
func getIPAM() *ipam {
	cidr, gw := network.Active()
	a, err := getIPAMFor(cidr, gw)
	if err != nil {
		panic(err) // checked when the bridge was created
	}
	return a
}

// getIPAMFor returns a file-backed IP allocator for the given subnet/gateway.
// Default root is /var/lib/nyxd/ipam; override with NYXD_IPAM_DIR. Each network
// uses a subdirectory so leases do not collide across bridges.
func getIPAMFor(cidr, gw string) (*ipam, error) {
	key := strings.TrimSpace(cidr) + "|" + strings.TrimSpace(gw)
	ipamMu.Lock()
	defer ipamMu.Unlock()
	if a, ok := ipamByNet[key]; ok {
		return a, nil
	}
	sum := sha256.Sum256([]byte(key))
	dir := filepath.Join(ipamRootDir(), hex.EncodeToString(sum[:8]))
	a, err := newIPAM(dir, cidr, gw)
	if err != nil {
		return nil, err
	}
	ipamByNet[key] = a
	return a, nil
}

// ipam is a simple file-backed IP allocator.
// Uses one file per allocated IP: /ipamDir/<hex-ip> → containerID
// Thread-safe, crash-safe (atomic writes).
type ipam struct {
	dir    string
	mu     sync.Mutex
	subnet *net.IPNet
	gwU    uint32 // gateway host address (excluded from allocation)
	baseU  uint32 // network address as uint32
	bcU    uint32 // broadcast as uint32
}

func newIPAM(dir, cidr, gwStr string) (*ipam, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ipam dir: %w", err)
	}
	_, subnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, fmt.Errorf("ipam cidr: %w", err)
	}
	ip4 := subnet.IP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("ipam cidr: IPv4 only")
	}
	gw := net.ParseIP(strings.TrimSpace(gwStr)).To4()
	if gw == nil {
		return nil, fmt.Errorf("ipam gateway: invalid IPv4 %s", gwStr)
	}
	gwU := ipToU32(gw)
	base := ipToU32(ip4)
	// An IPv4 prefix (checked above) has a 4-byte mask.
	mask := binary.BigEndian.Uint32(subnet.Mask)
	broadcast := base | ^mask
	// The gateway strictly between network and broadcast address also
	// guarantees a subnet of at least /30.
	if gwU <= base || gwU >= broadcast {
		return nil, fmt.Errorf("ipam: gateway %s not inside subnet %s", gwStr, cidr)
	}
	return &ipam{
		dir:    dir,
		subnet: subnet,
		gwU:    gwU,
		baseU:  base,
		bcU:    broadcast,
	}, nil
}

func (a *ipam) allocate(containerID string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	used := a.usedSet()
	for cand := a.baseU + 1; cand < a.bcU; cand++ {
		if cand == a.gwU {
			continue
		}
		if used[cand] {
			continue
		}
		ip := u32ToIP(cand)
		path := filepath.Join(a.dir, fmt.Sprintf("%08x", cand))
		if err := os.WriteFile(path, []byte(containerID), 0o600); err != nil {
			return "", fmt.Errorf("ipam write: %w", err)
		}
		return ip.String(), nil
	}
	return "", fmt.Errorf("ipam exhausted: subnet %s is full", a.subnet)
}

func (a *ipam) release(containerID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(a.dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if string(data) == containerID {
			return os.Remove(path)
		}
	}
	return nil // already released
}

func (a *ipam) usedSet() map[uint32]bool {
	used := make(map[uint32]bool)
	entries, _ := os.ReadDir(a.dir)
	for _, e := range entries {
		var v uint32
		fmt.Sscanf(e.Name(), "%08x", &v)
		if v != 0 {
			used[v] = true
		}
	}
	return used
}

// ─── Port mappings via nftables ───────────────────────────────────────────────

var portMapNftMu sync.Mutex

// nftBin and nftTimeout are variables for tests (fake nft, hung nft).
var (
	nftBin     = "/usr/sbin/nft"
	nftTimeout = 30 * time.Second
)

// tryEnsureNATOutputChain adds the output NAT hook if missing (older nyxd
// installs only created prerouting/postrouting).
func tryEnsureNATOutputChain() error {
	if err := ensureNftTable(); err != nil {
		return err
	}
	return withTimeout(nftTimeout, func() error {
		cmd := exec.Command(nftBin, "add", "chain", "ip", "nyxd-nat", "output",
			"{", "type", "nat", "hook", "output", "priority", "-100", ";", "policy", "accept", ";", "}")
		out, err := cmd.CombinedOutput()
		if err != nil {
			s := strings.ToLower(strings.TrimSpace(string(out)))
			if strings.Contains(s, "file exists") || strings.Contains(s, "exists") {
				return nil
			}
			return fmt.Errorf("nft add chain output: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
}

// addPortMappings installs PREROUTING DNAT + POSTROUTING MASQUERADE rules
// using nft via the nftables netlink API (no nft binary required).
// For simplicity we shell out to nft here — pure netlink nftables is 1000+ lines.
// The nft binary is tiny (part of nftables package) and has no CVE history.
func addPortMappings(containerID, containerIP string, ports []network.PortMapping, log *slog.Logger) error {
	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	if err := tryEnsureNATOutputChain(); err != nil {
		return err
	}
	tag := portmapCommentPrefix(containerID)
	var errs []error
	for _, p := range ports {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}

		// daddr restricts the DNAT to the published host address. Without a
		// host IP the match is "fib daddr type local": only the host's own
		// addresses (including loopback), never traffic merely forwarded
		// through the host toward port p.HostPort elsewhere.
		daddr := "fib daddr type local"
		if p.HostIP != "" {
			daddr = "ip daddr " + p.HostIP
		}

		type nftRule struct {
			chain string
			rule  string
		}
		var rules []nftRule
		// prerouting handles packets arriving from other hosts. A loopback
		// bind is reachable only from the host itself (the output chain), so
		// it gets no prerouting rule.
		if !isLoopbackHostIP(p.HostIP) {
			rules = append(rules, nftRule{"prerouting", fmt.Sprintf(
				"nft add rule ip nyxd-nat prerouting %s %s dport %d dnat to %s:%d comment %s",
				daddr, proto, p.HostPort, containerIP, p.ContainerPort, strconv.Quote(fmt.Sprintf("%s-p%d-0", tag, p.HostPort)),
			)})
		}
		rules = append(rules,
			nftRule{"output", fmt.Sprintf(
				"nft add rule ip nyxd-nat output %s %s dport %d dnat to %s:%d comment %s",
				daddr, proto, p.HostPort, containerIP, p.ContainerPort, strconv.Quote(fmt.Sprintf("%s-p%d-1", tag, p.HostPort)),
			)},
			nftRule{"postrouting", fmt.Sprintf(
				"nft add rule ip nyxd-nat postrouting ip daddr %s %s dport %d masquerade comment %s",
				containerIP, proto, p.ContainerPort, strconv.Quote(fmt.Sprintf("%s-p%d-2", tag, p.HostPort)),
			)},
		)

		for _, r := range rules {
			if err := runNft(r.rule); err != nil {
				log.Warn("nft rule", "chain", r.chain, "err", err)
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("nft: %v", errs)
	}
	return nil
}

func removePortMappings(containerID string, log *slog.Logger) error {
	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	prefix := portmapCommentPrefix(containerID)
	var errs []error
	for _, chain := range []string{"prerouting", "output", "postrouting"} {
		if err := nftDeleteRulesWithCommentPrefix("nyxd-nat", chain, prefix); err != nil {
			errs = append(errs, fmt.Errorf("chain %s: %w", chain, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func runNft(rule string) error {
	if err := ensureNftTable(); err != nil {
		return err
	}
	return withTimeout(nftTimeout, func() error {
		cmd := exec.Command("/bin/sh", "-c", rule)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
}

var (
	nftTableOnce sync.Once
	nftTableErr  error
)

func ensureNftTable() error {
	nftTableOnce.Do(func() {
		// Postrouting SNAT for container→internet is added by [ensureContainerEgressNAT]
		// (ip saddr <subnet> oifname != bridge masquerade). A rule matching only
		// oifname "nyxbr0" never sees forwarded WAN-bound traffic, so ping/wget to
		// public addresses would fail without the egress rule.
		nftTableErr = nftLoad("nft init", `
table ip nyxd-nat {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
  }
  chain output {
    type nat hook output priority -100; policy accept;
  }
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
  }
}
`)
	})
	return nftTableErr
}

// nftLoad applies a ruleset with nft -f, read from stdin.
func nftLoad(what, rules string) error {
	cmd := exec.Command(nftBin, "-f", "-")
	cmd.Stdin = strings.NewReader(rules)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", what, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// egressNATComment tags the SNAT rule for traffic leaving the host toward non-bridge
// interfaces (typically the default route / internet).
const egressNATComment = "nyxd-container-egress"

func egressNATCommentFor(conf bridgeConf) string {
	if conf.Bridge == BridgeName {
		return egressNATComment
	}
	return egressNATComment + "-" + conf.Bridge
}

// ensureContainerEgressNAT adds a postrouting masquerade rule for the container
// subnet when traffic exits via an interface other than the nyxd bridge. Safe to
// call repeatedly; skips if a rule with the comment is already present.
func ensureContainerEgressNAT(conf bridgeConf, log *slog.Logger) error {
	if err := ensureNftTable(); err != nil {
		return err
	}
	_, subnet, err := net.ParseCIDR(conf.Subnet)
	if err != nil {
		return fmt.Errorf("egress nat: subnet %q: %w", conf.Subnet, err)
	}

	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	comment := egressNATCommentFor(conf)
	lines, err := nftListChainLines("nyxd-nat", "postrouting")
	if err != nil {
		return err
	}
	stale := false
	for _, ln := range lines {
		if strings.Contains(ln, strconv.Quote(comment)) {
			if strings.Contains(ln, " "+subnet.String()+" ") {
				return nil
			}
			stale = true // for the subnet the bridge had before
		}
	}
	if stale {
		if err := nftDeleteRulesWithCommentPrefix("nyxd-nat", "postrouting", comment+`"`); err != nil {
			log.Warn("remove egress nat of the old subnet", "err", err)
		}
	}

	rule := fmt.Sprintf(
		`nft add rule ip nyxd-nat postrouting ip saddr %s oifname != %q masquerade comment %q`,
		conf.Subnet, conf.Bridge, comment,
	)
	if err := runNftUnlocked(rule); err != nil {
		s := strings.ToLower(err.Error())
		if strings.Contains(s, "file exists") || strings.Contains(s, "exists") {
			return nil
		}
		return err
	}
	log.Info("container egress masquerade rule installed", "subnet", conf.Subnet, "bridge", conf.Bridge)
	return nil
}

// runNftUnlocked runs nft like [runNft] but does not call [ensureNftTable] (caller
// must hold [portMapNftMu] when appropriate to avoid races with [ensureNftTable]).
func runNftUnlocked(rule string) error {
	return withTimeout(nftTimeout, func() error {
		cmd := exec.Command("/bin/sh", "-c", rule)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
}

var nftFilterOnce sync.Once
var nftFilterInitErr error

func ensureNftFilterTable() error {
	nftFilterOnce.Do(func() {
		nftFilterInitErr = nftLoad("nft filter init", `
table ip nyxd-filter {
  chain prerouting {
    type filter hook prerouting priority -300; policy accept;
  }
  chain forward {
    type filter hook forward priority 0; policy accept;
  }
}
`)
	})
	return nftFilterInitErr
}

var nftAntiSpoofOnce sync.Once
var nftAntiSpoofInitErr error

func ensureNftAntiSpoofTable() error {
	nftAntiSpoofOnce.Do(func() {
		nftAntiSpoofInitErr = nftLoad("nft antispoof init", `
table bridge nyxd-antispoof {
  chain prerouting {
    type filter hook prerouting priority -300; policy accept;
  }
}
`)
	})
	return nftAntiSpoofInitErr
}

// addAntiSpoof binds a container's bridge port to its allocated address: an
// IPv4 frame entering the bridge from that veth with any other source address
// is dropped. A workload cannot then forge another container's or the host's
// address, even with CAP_NET_RAW. ARP and IPv6 frames are left untouched.
func addAntiSpoof(containerID, containerIP string, log *slog.Logger) error {
	if err := ensureNftAntiSpoofTable(); err != nil {
		return err
	}
	hostVeth, _ := vethNames(containerID)

	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	comment := fmt.Sprintf("%s-as0", antiSpoofCommentPrefix(containerID))
	rule := fmt.Sprintf(
		`nft add rule bridge nyxd-antispoof prerouting iifname %q ip saddr != %s drop comment %q`,
		hostVeth, containerIP, comment,
	)
	if err := runNftUnlocked(rule); err != nil {
		return err
	}
	log.Debug("anti-spoof rule installed", "container", containerID, "veth", hostVeth, "ip", containerIP)
	return nil
}

func removeAntiSpoof(containerID string, log *slog.Logger) error {
	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	prefix := antiSpoofCommentPrefix(containerID)
	err := nftDeleteRulesWithCommentPrefixFamily("bridge", "nyxd-antispoof", "prerouting", prefix)
	if err != nil {
		s := strings.ToLower(err.Error())
		if strings.Contains(s, "could not find") || strings.Contains(s, "no such file") ||
			strings.Contains(s, "does not exist") {
			return nil
		}
		return err
	}
	return nil
}

func addInternalEgressBlock(containerID, containerIP, cidr string, log *slog.Logger) error {
	if err := ensureNftFilterTable(); err != nil {
		return err
	}
	if _, _, err := net.ParseCIDR(cidr); err != nil {
		return fmt.Errorf("internal filter: subnet %q: %w", cidr, err)
	}

	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	tag := internalEgressCommentPrefix(containerID)
	comment := fmt.Sprintf("%s-e0", tag)
	rule := fmt.Sprintf(
		`nft add rule ip nyxd-filter forward ip saddr %s ip daddr != %s drop comment %q`,
		containerIP, cidr, comment,
	)
	if err := runNftUnlocked(rule); err != nil {
		return err
	}
	log.Info("internal network egress blocked", "container", containerID, "ip", containerIP, "allow_cidr", cidr)
	return nil
}

func removeInternalEgressBlock(containerID string, log *slog.Logger) error {
	portMapNftMu.Lock()
	defer portMapNftMu.Unlock()

	prefix := internalEgressCommentPrefix(containerID)
	err := nftDeleteRulesWithCommentPrefix("nyxd-filter", "forward", prefix)
	if err != nil {
		s := strings.ToLower(err.Error())
		if strings.Contains(s, "could not find") || strings.Contains(s, "no such file") ||
			strings.Contains(s, "does not exist") {
			return nil
		}
		return err
	}
	return nil
}

// ─── Netlink helpers ──────────────────────────────────────────────────────────

func unixSocket() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, fmt.Errorf("netlink socket: %w", err)
	}
	addr := &unix.SockaddrNetlink{Family: unix.AF_NETLINK}
	if err := unix.Bind(fd, addr); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("netlink bind: %w", err)
	}
	return fd, nil
}

type nlMsg struct {
	buf []byte
	seq uint32
}

var nlSeq uint32

func newNetlinkMsg(typ, flags uint16) *nlMsg {
	seq := atomic.AddUint32(&nlSeq, 1) // links are set up from concurrent goroutines
	m := &nlMsg{seq: seq}
	hdr := unix.NlMsghdr{
		Type:  typ,
		Flags: flags,
		Seq:   seq,
	}
	m.buf = (*[unix.SizeofNlMsghdr]byte)(unsafe.Pointer(&hdr))[:]
	return m
}

func (m *nlMsg) addBytes(b []byte) {
	m.buf = append(m.buf, b...)
	// Align to 4 bytes.
	for len(m.buf)%4 != 0 {
		m.buf = append(m.buf, 0)
	}
}

func (m *nlMsg) addAttrString(typ int, s string) {
	b := append([]byte(s), 0)
	m.addAttr(typ, b)
}

func (m *nlMsg) addAttrUint32(typ int, v uint32) {
	b := make([]byte, 4)
	binary.NativeEndian.PutUint32(b, v)
	m.addAttr(typ, b)
}

func (m *nlMsg) addAttr(typ int, data []byte) {
	alen := unix.SizeofRtAttr + len(data)
	attr := unix.RtAttr{Len: uint16(alen), Type: uint16(typ)}
	m.buf = append(m.buf, (*[unix.SizeofRtAttr]byte)(unsafe.Pointer(&attr))[:]...)
	m.buf = append(m.buf, data...)
	for len(m.buf)%4 != 0 {
		m.buf = append(m.buf, 0)
	}
}

type nestedAttr struct {
	typ int
	buf []byte
}

func newNestedAttr(typ int) *nestedAttr { return &nestedAttr{typ: typ} }

func (n *nestedAttr) addAttrString(typ int, s string) {
	tmp := &nlMsg{}
	tmp.addAttrString(typ, s)
	n.buf = append(n.buf, tmp.buf...)
}

func (n *nestedAttr) addAttrUint32(typ int, v uint32) {
	tmp := &nlMsg{}
	tmp.addAttrUint32(typ, v)
	n.buf = append(n.buf, tmp.buf...)
}

func (n *nestedAttr) addBytes(b []byte) {
	n.buf = append(n.buf, b...)
	for len(n.buf)%4 != 0 {
		n.buf = append(n.buf, 0)
	}
}

func (n *nestedAttr) addNested(child *nestedAttr) {
	n.buf = append(n.buf, child.serialize()...)
}

func (n *nestedAttr) serialize() []byte {
	alen := unix.SizeofRtAttr + len(n.buf)
	attr := unix.RtAttr{Len: uint16(alen), Type: uint16(n.typ) | unix.NLA_F_NESTED}
	out := (*[unix.SizeofRtAttr]byte)(unsafe.Pointer(&attr))[:]
	out = append(out, n.buf...)
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	return out
}

func (m *nlMsg) addNested(n *nestedAttr) {
	m.buf = append(m.buf, n.serialize()...)
}

// netlinkMessage is one RTNETLINK datagram after the generic header.
type netlinkMessage struct {
	Header unix.NlMsghdr
	Data   []byte
}

func parseNetlinkMessages(b []byte) ([]netlinkMessage, error) {
	var out []netlinkMessage
	off := 0
	for off+unix.NLMSG_HDRLEN <= len(b) {
		hdr := (*unix.NlMsghdr)(unsafe.Pointer(&b[off]))
		msgLen := int(hdr.Len)
		if msgLen < unix.NLMSG_HDRLEN || off+msgLen > len(b) {
			return nil, fmt.Errorf("invalid netlink message length %d", msgLen)
		}
		data := append([]byte(nil), b[off+unix.NLMSG_HDRLEN:off+msgLen]...)
		out = append(out, netlinkMessage{Header: *hdr, Data: data})
		off += nlmsgAlign(msgLen)
	}
	return out, nil
}

func nlmsgAlign(l int) int {
	return (l + unix.NLMSG_ALIGNTO - 1) &^ (unix.NLMSG_ALIGNTO - 1)
}

func netlinkDo(fd int, req *nlMsg) error {
	// Fix up length field in header.
	binary.NativeEndian.PutUint32(req.buf[:4], uint32(len(req.buf)))

	if err := unix.Sendto(fd, req.buf, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return fmt.Errorf("nl send: %w", err)
	}

	rbuf := make([]byte, 4096)
	for {
		n, _, err := unix.Recvfrom(fd, rbuf, 0)
		if err != nil {
			return fmt.Errorf("nl recv: %w", err)
		}
		if done, err := netlinkReply(rbuf[:n]); done {
			return err
		}
	}
}

// netlinkReply interprets one received datagram: done is true once it holds
// the ACK, an error or NLMSG_DONE.
func netlinkReply(b []byte) (done bool, err error) {
	msgs, err := parseNetlinkMessages(b)
	if err != nil {
		return true, fmt.Errorf("nl parse: %w", err)
	}
	for _, msg := range msgs {
		if msg.Header.Type == unix.NLMSG_ERROR {
			if len(msg.Data) < 4 {
				return true, fmt.Errorf("nl error: short ack")
			}
			errno := int32(binary.NativeEndian.Uint32(msg.Data[:4]))
			if errno == 0 {
				return true, nil // ACK
			}
			return true, fmt.Errorf("nl error: %w", syscall.Errno(-errno))
		}
		if msg.Header.Type == unix.NLMSG_DONE {
			return true, nil
		}
	}
	return false, nil
}

// linkSetUp brings a named interface up (IFF_UP).
func linkSetUp(fd int, name string) error {
	req := newNetlinkMsg(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	idx, err := linkIndex(name)
	if err != nil {
		return err
	}
	ifinfo := unix.IfInfomsg{
		Family: unix.AF_UNSPEC,
		Index:  int32(idx),
		Flags:  unix.IFF_UP,
		Change: unix.IFF_UP,
	}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	return netlinkDo(fd, req)
}

// deleteLink removes a network interface by name.
func deleteLink(name string) error {
	fd, err := unixSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	idx, err := linkIndex(name)
	if err != nil {
		// Gone already, e.g. with the container's network namespace.
		return fmt.Errorf("%w: %w", err, unix.ENODEV)
	}
	req := newNetlinkMsg(unix.RTM_DELLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	ifinfo := unix.IfInfomsg{Family: unix.AF_UNSPEC, Index: int32(idx)}
	req.addBytes((*[unix.SizeofIfInfomsg]byte)(unsafe.Pointer(&ifinfo))[:])
	return netlinkDo(fd, req)
}

// addAddr assigns an IPv4 address+prefix to an interface.
func addAddr(fd int, name string, ip net.IP, subnet *net.IPNet) error {
	idx, err := linkIndex(name)
	if err != nil {
		return err
	}
	ones, _ := subnet.Mask.Size()

	req := newNetlinkMsg(unix.RTM_NEWADDR, unix.NLM_F_REQUEST|unix.NLM_F_CREATE|unix.NLM_F_REPLACE|unix.NLM_F_ACK)
	ifaddr := unix.IfAddrmsg{
		Family:    unix.AF_INET,
		Prefixlen: uint8(ones),
		Scope:     unix.RT_SCOPE_UNIVERSE,
		Index:     uint32(idx),
	}
	req.addBytes((*[unix.SizeofIfAddrmsg]byte)(unsafe.Pointer(&ifaddr))[:])
	req.addAttr(unix.IFA_LOCAL, ip.To4())
	req.addAttr(unix.IFA_ADDRESS, ip.To4())
	return netlinkDo(fd, req)
}

// addDefaultRoute adds a 0.0.0.0/0 route via gateway on the interface.
func addDefaultRoute(fd int, gw net.IP) error {
	req := newNetlinkMsg(unix.RTM_NEWROUTE, unix.NLM_F_REQUEST|unix.NLM_F_CREATE|unix.NLM_F_REPLACE|unix.NLM_F_ACK)
	rtmsg := unix.RtMsg{
		Family:   unix.AF_INET,
		Table:    unix.RT_TABLE_MAIN,
		Protocol: unix.RTPROT_BOOT,
		Scope:    unix.RT_SCOPE_UNIVERSE,
		Type:     unix.RTN_UNICAST,
	}
	req.addBytes((*[unix.SizeofRtMsg]byte)(unsafe.Pointer(&rtmsg))[:])
	req.addAttr(unix.RTA_GATEWAY, gw.To4())
	return netlinkDo(fd, req)
}

// linkIndex returns the interface index for a named interface.
func linkIndex(name string) (int, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return 0, fmt.Errorf("interface %s: %w", name, err)
	}
	return iface.Index, nil
}

// linkExists returns true if the named interface exists.
func linkExists(name string) bool {
	_, err := net.InterfaceByName(name)
	return err == nil
}

// isLinuxBridge reports whether name is a Linux bridge. It asks the kernel, not
// sysfs, which shows the network namespace it was mounted in.
func isLinuxBridge(name string) bool {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	info, err := unix.IoctlGetEthtoolDrvinfo(fd, name)
	return err == nil && unix.ByteSliceToString(info.Driver[:]) == "bridge"
}

// ─── netns helpers ────────────────────────────────────────────────────────────

// inNetNS executes fn inside the network namespace at nsPath.
// Uses runtime.LockOSThread to prevent goroutine migration between threads.
func inNetNS(nsPath string, fn func() error) error {
	// We must lock the OS thread because namespace operations are per-thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Save current netns.
	origNS, err := os.Open("/proc/self/ns/net")
	if err != nil {
		return fmt.Errorf("open current netns: %w", err)
	}
	defer origNS.Close()

	// Open target netns.
	targetNS, err := os.Open(nsPath)
	if err != nil {
		return fmt.Errorf("open target netns %s: %w", nsPath, err)
	}
	defer targetNS.Close()

	// Enter target netns via setns(2).
	if err := setns(targetNS.Fd(), unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("setns %s: %w", nsPath, err)
	}

	// Execute fn inside the netns.
	fnErr := fn()

	// Always restore original netns.
	if err := setns(origNS.Fd(), unix.CLONE_NEWNET); err != nil {
		// This is fatal — we're stuck in the wrong netns.
		panic(fmt.Sprintf("restore netns: %v", err))
	}

	return fnErr
}

func setns(fd uintptr, nstype int) error {
	_, _, errno := unix.RawSyscall(unix.SYS_SETNS, fd, uintptr(nstype), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// ─── IP utilities ─────────────────────────────────────────────────────────────

// isLoopbackHostIP reports whether a published port's host IP is a loopback
// address, i.e. the port should be reachable only from the host itself.
func isLoopbackHostIP(hostIP string) bool {
	if hostIP == "" {
		return false
	}
	ip := net.ParseIP(hostIP)
	return ip != nil && ip.IsLoopback()
}

func ipToU32(ip net.IP) uint32 {
	ip = ip.To4()
	return binary.BigEndian.Uint32(ip)
}

func u32ToIP(v uint32) net.IP {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return net.IP(b)
}

func vethNames(containerID string) (host, peer string) {
	// Linux IFNAMSIZ is 16 bytes including NUL — 15 printable chars max.
	// Hash the full container ID so similar IDs (e.g. two nginx-alpine-* refs
	// that share an 8-byte prefix) never collide on interface names.
	sum := sha256.Sum256([]byte(containerID))
	short := hex.EncodeToString(sum[:4]) // 8 hex chars
	return "veth" + short + "h", "veth" + short + "p"
}

func isNotExist(err error) bool {
	return errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOENT) || errors.Is(err, os.ErrNotExist)
}

// ensure timeout on slow netns ops.
func withTimeout(d time.Duration, fn func() error) error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		return fmt.Errorf("timeout after %s", d)
	}
}
