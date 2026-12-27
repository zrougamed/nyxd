//go:build linux

package native

import (
	"context"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/internal/network"
)

// oldBridge leaves the host as a nyxd with another default subnet did.
func oldBridge(t *testing.T) {
	t.Helper()
	t.Setenv("NYXD_CONTAINER_SUBNET", "10.88.0.0/16")
	if err := NewManager(quiet).EnsureNetwork(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NYXD_CONTAINER_SUBNET", "")
	bridgeReadyMu.Lock()
	bridgeReady = map[string]error{} // a new process
	bridgeReadyMu.Unlock()
	t.Cleanup(func() { network.Adopt("", "") })
}

func egressRules(t *testing.T) string {
	t.Helper()
	lines, err := nftListChainLines("nyxd-nat", "postrouting")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func TestAdoptBridgeWithoutContainers(t *testing.T) {
	if !inNS(t) {
		return
	}
	m := NewManager(quiet)
	if err := m.AdoptBridge(false); err != nil { // nothing there
		t.Fatal(err)
	}
	oldBridge(t)
	if err := m.AdoptBridge(false); err != nil {
		t.Fatal(err)
	}
	if err := m.EnsureNetwork(); err != nil {
		t.Fatal(err)
	}
	gw, subnet, err := network.BridgeIPv4(BridgeName)
	if err != nil || gw != GatewayIP || subnet != ContainerSubnet {
		t.Errorf("bridge has %s, %s (%v)", gw, subnet, err)
	}
	if r := egressRules(t); strings.Contains(r, "10.88.") || strings.Count(r, "ip saddr "+ContainerSubnet) != 1 {
		t.Errorf("egress rules:\n%s", r)
	}
	if err := m.AdoptBridge(false); err != nil || !linkExists(BridgeName) {
		t.Errorf("bridge with the right address replaced (%v)", err)
	}
	ip, err := m.Setup(context.Background(), "c", newNetNS(t), nil, nil)
	if err != nil || !strings.HasPrefix(ip, "10.87.") {
		t.Errorf("container got %s, %v", ip, err)
	}
}

func TestAdoptBridgeWithContainers(t *testing.T) {
	if !inNS(t) {
		return
	}
	oldBridge(t)
	m := NewManager(quiet)
	if err := m.AdoptBridge(true); err != nil {
		t.Fatal(err)
	}
	if err := m.EnsureNetwork(); err != nil {
		t.Fatal(err)
	}
	if gw, _, err := network.BridgeIPv4(BridgeName); err != nil || gw != "10.88.0.1" {
		t.Errorf("bridge has %s (%v)", gw, err)
	}
	ip, err := m.Setup(context.Background(), "c", newNetNS(t), nil, nil)
	if err != nil || !strings.HasPrefix(ip, "10.88.") {
		t.Errorf("container got %s, %v", ip, err)
	}
	if r := egressRules(t); strings.Count(r, "ip saddr 10.88.0.0/16") != 1 || strings.Contains(r, ContainerSubnet) {
		t.Errorf("egress rules:\n%s", r)
	}
}
