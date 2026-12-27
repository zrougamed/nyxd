package network

import (
	"os"
	"path/filepath"
	"testing"
)

func TestActive(t *testing.T) {
	t.Cleanup(func() { Adopt("", "") })
	for _, tc := range []struct{ subnetEnv, gatewayEnv, subnet, gateway string }{
		{"", "", DefaultSubnet, DefaultGateway},
		{"10.9.0.0/16", "10.9.0.254", "10.9.0.0/16", "10.9.0.254"},
		{"10.88.0.0/24", "", "10.88.0.0/24", "10.88.0.1"},
		{"", "10.88.0.254", "10.88.0.0/16", "10.88.0.254"},
		{"", "fd00::1", DefaultSubnet, "fd00::1"},
	} {
		t.Setenv("NYXD_CONTAINER_SUBNET", tc.subnetEnv)
		t.Setenv("NYXD_GATEWAY_IP", tc.gatewayEnv)
		if s, g := Active(); s != tc.subnet || g != tc.gateway {
			t.Errorf("subnet %q, gateway %q: got %s, %s; want %s, %s", tc.subnetEnv, tc.gatewayEnv, s, g, tc.subnet, tc.gateway)
		}
		if Configured() != (tc.subnetEnv+tc.gatewayEnv != "") {
			t.Errorf("subnet %q, gateway %q: Configured() = %v", tc.subnetEnv, tc.gatewayEnv, Configured())
		}
	}
	Adopt("10.88.0.0/16", "10.88.0.1")
	t.Setenv("NYXD_CONTAINER_SUBNET", "10.9.0.0/16")
	t.Setenv("NYXD_GATEWAY_IP", "")
	if s, _ := Active(); s != "10.9.0.0/16" {
		t.Errorf("adopted subnet replaces the environment: %s", s)
	}
	t.Setenv("NYXD_CONTAINER_SUBNET", "")
	if s, g := Active(); s != "10.88.0.0/16" || g != "10.88.0.1" {
		t.Errorf("adopted: got %s, %s", s, g)
	}
}

// A CNI configuration that is there already keeps its subnet.
func TestExistingConfListIsAdopted(t *testing.T) {
	t.Setenv("NYXD_CONTAINER_SUBNET", "")
	t.Setenv("NYXD_GATEWAY_IP", "")
	t.Cleanup(func() { Adopt("", "") })
	for name, tc := range map[string]struct{ conf, subnet, gateway string }{
		"with gateway":    {`{"plugins":[{"type":"bridge","ipam":{"ranges":[[{"subnet":"10.88.0.0/16","gateway":"10.88.0.9"}]]}}]}`, "10.88.0.0/16", "10.88.0.9"},
		"without gateway": {`{"plugins":[{"type":"tuning"},{"ipam":{"ranges":[[{"subnet":"fd00::/64"}],[{"subnet":"10.4.0.0/24"}]]}}]}`, "10.4.0.0/24", "10.4.0.1"},
		"no range":        {`{"plugins":[{"type":"bridge"}]}`, DefaultSubnet, DefaultGateway},
		"not JSON":        {`{`, DefaultSubnet, DefaultGateway},
	} {
		Adopt("", "")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "10-nyx.conflist"), []byte(tc.conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := NewManager("nyx", dir, dir).EnsureNetwork(); err != nil {
			t.Fatal(err)
		}
		if s, g := Active(); s != tc.subnet || g != tc.gateway {
			t.Errorf("%s: got %s, %s; want %s, %s", name, s, g, tc.subnet, tc.gateway)
		}
	}
}
