package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/pkg/oci"
)

func TestGenerateSeccompDefault(t *testing.T) {
	dir := t.TempDir()
	bundleDir := filepath.Join(dir, "b1")
	_, err := Generate(bundleDir, Options{
		ContainerID: "c1",
		RootFS:      "/tmp/rootfs",
		ImageConfig: &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"sleep", "1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(bundleDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	linux := raw["linux"].(map[string]any)
	sc := linux["seccomp"].(map[string]any)
	if sc["defaultAction"] != "SCMP_ACT_ALLOW" {
		t.Fatalf("seccomp default: %#v", sc["defaultAction"])
	}
}

func TestGenerateTerminal(t *testing.T) {
	dir := t.TempDir()
	bundleDir := filepath.Join(dir, "bt")
	_, err := Generate(bundleDir, Options{
		ContainerID: "ct",
		RootFS:      "/tmp/rootfs",
		Terminal:    true,
		ImageConfig: &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"sh"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(bundleDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if !spec.Process.Terminal {
		t.Fatal("process.terminal not set")
	}
}

func TestGeneratePrivilegedNoSeccomp(t *testing.T) {
	dir := t.TempDir()
	bundleDir := filepath.Join(dir, "b2")
	_, err := Generate(bundleDir, Options{
		ContainerID: "c2",
		RootFS:      "/tmp/rootfs",
		Privileged:  true,
		ImageConfig: &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"sleep", "1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(bundleDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	linux := raw["linux"].(map[string]any)
	if _, ok := linux["seccomp"]; ok {
		t.Fatal("expected no seccomp for privileged")
	}
	proc := raw["process"].(map[string]any)
	if proc["noNewPrivileges"].(bool) {
		t.Fatal("privileged should disable noNewPrivileges")
	}
}

func TestBuildSpecHostNetworkRootless(t *testing.T) {
	img := &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"true"}}}
	cases := []struct {
		name               string
		opts               Options
		wantNetNS, sysBind bool
	}{
		{"default", Options{ImageConfig: img}, true, false},
		{"host rootful", Options{ImageConfig: img, HostNetwork: true}, false, false},
		{"host rootless", Options{ImageConfig: img, HostNetwork: true, Rootless: true}, false, true},
		{"netns rootless", Options{ImageConfig: img, NetNS: "/run/x", Rootless: true}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := buildSpec(c.opts, nil)
			hasNet := false
			for _, ns := range spec.Linux.Namespaces {
				if ns.Type == "network" {
					hasNet = true
				}
			}
			if hasNet != c.wantNetNS {
				t.Fatalf("network namespace = %v, want %v", hasNet, c.wantNetNS)
			}
			var sys *Mount
			for i, m := range spec.Mounts {
				if m.Destination == "/sys/fs/cgroup" && c.sysBind {
					t.Fatal("/sys/fs/cgroup mount kept alongside /sys rbind")
				}
				if m.Destination == "/sys" {
					sys = &spec.Mounts[i]
				}
			}
			if sys == nil {
				t.Fatal("no /sys mount")
			}
			if (sys.Type == "bind") != c.sysBind {
				t.Fatalf("/sys type = %q, want bind=%v", sys.Type, c.sysBind)
			}
		})
	}
}

func TestGenerateApparmorAndUlimits(t *testing.T) {
	dir := t.TempDir()
	_, err := Generate(dir, Options{
		ContainerID:     "c",
		RootFS:          dir,
		Args:            []string{"/bin/true"},
		ApparmorProfile: "gh-buildkit",
		Rlimits: []Rlimit{
			{Type: "RLIMIT_NOFILE", Soft: 65536, Hard: 65536},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Process.ApparmorProfile != "gh-buildkit" {
		t.Fatalf("apparmor=%q", spec.Process.ApparmorProfile)
	}
	if len(spec.Process.Rlimits) != 1 || spec.Process.Rlimits[0].Soft != 65536 {
		t.Fatalf("rlimits=%+v", spec.Process.Rlimits)
	}
}

func TestAppendMountsResolvWins(t *testing.T) {
	base := resolvThenDefault("/host/resolv", false)
	extra := []Mount{{
		Type: "bind", Source: "/caller/resolv", Destination: "/etc/resolv.conf",
		Options: []string{"rbind", "ro"},
	}}
	got := appendMounts(base, extra)
	var resolv int
	var src string
	for _, m := range got {
		if filepath.Clean(m.Destination) == "/etc/resolv.conf" {
			resolv++
			src = m.Source
		}
	}
	if resolv != 1 || src != "/caller/resolv" {
		t.Fatalf("resolv mounts=%d src=%q", resolv, src)
	}
}

func TestWithSwapLimit(t *testing.T) {
	if got := withSwapLimit(nil); got != nil {
		t.Fatalf("nil resources: got %+v", got)
	}
	in := &Resources{Memory: &MemoryRes{Limit: 32 << 20}}
	got := withSwapLimit(in)
	if got.Memory.Swap != 64<<20 {
		t.Fatalf("swap = %d, want %d", got.Memory.Swap, 64<<20)
	}
	if in.Memory.Swap != 0 {
		t.Fatal("caller's resources were changed")
	}
	set := &Resources{Memory: &MemoryRes{Limit: 32 << 20, Swap: -1}}
	if withSwapLimit(set).Memory.Swap != -1 {
		t.Fatal("explicit swap value overridden")
	}
	noLimit := &Resources{Memory: &MemoryRes{Reservation: 16 << 20}}
	if withSwapLimit(noLimit).Memory.Swap != 0 {
		t.Fatal("swap set without a memory limit")
	}
}

// Images that set no PATH (registry.fedoraproject.org/fedora) get Docker's
// default, so "sh" resolves; one the image or the caller sets is kept.
func TestBuildSpecDefaultPath(t *testing.T) {
	pathOf := func(opts Options) string {
		for _, e := range buildSpec(opts, nil).Process.Env {
			if v, ok := strings.CutPrefix(e, "PATH="); ok {
				return v
			}
		}
		return ""
	}
	noPath := &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"sh"}, Env: []string{"container=oci"}}}
	if got := pathOf(Options{ImageConfig: noPath}); got != DefaultPath {
		t.Errorf("image without PATH: %q", got)
	}
	withPath := &oci.ImageConfig{Config: oci.ContainerConfig{Env: []string{"PATH=/opt/bin"}}}
	if got := pathOf(Options{ImageConfig: withPath}); got != "/opt/bin" {
		t.Errorf("image PATH: %q", got)
	}
	if got := pathOf(Options{ImageConfig: noPath, Env: []string{"PATH=/x"}}); got != "/x" {
		t.Errorf("caller PATH: %q", got)
	}
}

// RLIMIT_NPROC counts every process of the real uid on the host, so a default
// one breaks images whose uid the host also uses (moby/buildkit rootless runs
// as 1000): exec fails with EAGAIN. The cgroup pids limit caps a container.
func TestBuildSpecDefaultRlimits(t *testing.T) {
	img := &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"true"}}}
	got := buildSpec(Options{ImageConfig: img}, nil).Process.Rlimits
	if len(got) != 1 || got[0].Type != "RLIMIT_NOFILE" || got[0].Soft != 1024 {
		t.Errorf("default rlimits: %+v", got)
	}
	own := []Rlimit{{Type: "RLIMIT_NPROC", Hard: 64, Soft: 64}}
	if got := buildSpec(Options{ImageConfig: img, Rlimits: own}, nil).Process.Rlimits; len(got) != 1 || got[0] != own[0] {
		t.Errorf("caller rlimits: %+v", got)
	}
}

// Containers get a private cgroup namespace (as runc, cri-o and Docker do on
// cgroup v2) so they see their own cgroup root, not the host hierarchy.
func TestBuildSpecHasCgroupNamespace(t *testing.T) {
	img := &oci.ImageConfig{Config: oci.ContainerConfig{Cmd: []string{"true"}}}
	spec := buildSpec(Options{ImageConfig: img}, nil)
	found := false
	for _, ns := range spec.Linux.Namespaces {
		if ns.Type == "cgroup" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected a cgroup namespace in the spec")
	}
}
