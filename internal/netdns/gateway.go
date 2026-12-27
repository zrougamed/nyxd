package netdns

import (
	"net"

	"github.com/zrougamed/nyxd/internal/network"
)

// DefaultGateway returns the IPv4 bridge gateway used for native networking
// and for the embedded resolver bind address.
func DefaultGateway() net.IP {
	_, gw := network.Active()
	if ip4 := net.ParseIP(gw).To4(); ip4 != nil {
		return ip4
	}
	return net.ParseIP(network.DefaultGateway).To4()
}
