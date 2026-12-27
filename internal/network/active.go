package network

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
)

// The network of containers when neither NYXD_CONTAINER_SUBNET nor
// NYXD_GATEWAY_IP is set. It lies outside the ranges that Docker, Podman and
// common Kubernetes setups take by default.
const (
	DefaultSubnet  = "10.87.0.0/16"
	DefaultGateway = "10.87.0.1"
)

var (
	adoptedMu sync.Mutex
	adopted   struct{ subnet, gateway string }
)

// Adopt makes subnet and gateway replace the defaults in this process, because
// the network of the host already uses them. The environment still wins.
func Adopt(subnet, gateway string) {
	adoptedMu.Lock()
	adopted.subnet, adopted.gateway = subnet, gateway
	adoptedMu.Unlock()
}

// Configured reports whether the environment sets the container network.
func Configured() bool {
	return env("NYXD_CONTAINER_SUBNET") != "" || env("NYXD_GATEWAY_IP") != ""
}

// Active returns the IPv4 CIDR and the gateway of the container network. When
// only one of the environment variables is set, the other follows from it: the
// first address of the subnet, or the /16 around the gateway.
func Active() (subnet, gateway string) {
	subnet, gateway = env("NYXD_CONTAINER_SUBNET"), env("NYXD_GATEWAY_IP")
	switch {
	case subnet != "" && gateway != "":
	case subnet != "":
		gateway = firstIP(subnet)
	case gateway != "":
		subnet = DefaultSubnet
		if ip := net.ParseIP(gateway).To4(); ip != nil {
			subnet = fmt.Sprintf("%s/16", ip.Mask(net.CIDRMask(16, 32)))
		}
	default:
		adoptedMu.Lock()
		defer adoptedMu.Unlock()
		if adopted.subnet != "" {
			return adopted.subnet, adopted.gateway
		}
		return DefaultSubnet, DefaultGateway
	}
	return subnet, gateway
}

func env(key string) string { return strings.TrimSpace(os.Getenv(key)) }

// adoptConfList adopts the first IPv4 range of a CNI configuration that exists
// already, so that the embedded DNS listens on the gateway of its bridge.
func adoptConfList(data []byte) {
	var conf struct {
		Plugins []struct {
			IPAM struct {
				Ranges [][]struct {
					Subnet  string `json:"subnet"`
					Gateway string `json:"gateway"`
				} `json:"ranges"`
			} `json:"ipam"`
		} `json:"plugins"`
	}
	if json.Unmarshal(data, &conf) != nil {
		return
	}
	for _, p := range conf.Plugins {
		for _, set := range p.IPAM.Ranges {
			for _, r := range set {
				if ip, _, err := net.ParseCIDR(r.Subnet); err != nil || ip.To4() == nil {
					continue
				}
				if r.Gateway == "" {
					r.Gateway = firstIP(r.Subnet)
				}
				Adopt(r.Subnet, r.Gateway)
				return
			}
		}
	}
}
