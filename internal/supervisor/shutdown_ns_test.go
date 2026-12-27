//go:build linux

package supervisor_test

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zrougamed/nyxd/internal/network"
	"github.com/zrougamed/nyxd/internal/network/native"
	"github.com/zrougamed/nyxd/internal/runtime"
	"github.com/zrougamed/nyxd/internal/supervisor"
	"github.com/zrougamed/nyxd/internal/testutil/daemon"
	"github.com/zrougamed/nyxd/internal/testutil/nsrun"
)

// checkNothingLeft fails when a stopped container still has crun state, a
// mounted overlay or a running-container record, or has no exited record.
func checkNothingLeft(t *testing.T, d *daemon.Daemon, id string) {
	t.Helper()
	if _, err := d.Runtime.State(context.Background(), id); err == nil {
		t.Errorf("%s: crun state left behind", id)
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mounts), filepath.Join(d.Base, "overlay", id)+"/") {
		t.Errorf("%s: overlay still mounted", id)
	}
	if _, err := os.Stat(filepath.Join(d.Base, "supervisor", "containers", id+".json")); !os.IsNotExist(err) {
		t.Errorf("%s: record of a running container left behind (%v)", id, err)
	}
	if _, err := os.Stat(filepath.Join(d.Base, "supervisor", "exited", id+".json")); err != nil {
		t.Errorf("%s: no exited record: %v", id, err)
	}
}

// nyxd cancels the context of its containers when it is told to stop, and
// then calls Shutdown.
func TestShutdownCleansUp(t *testing.T) {
	if !nsrun.Run(t) {
		return
	}
	d := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stubborn := spec(t, d, "stubborn", supervisor.RestartNever, "", "ignoreterm")
	stubborn.StopTimeout = 300 * time.Millisecond
	for _, sp := range []supervisor.ContainerSpec{
		spec(t, d, "plain", supervisor.RestartNever, "", "sleep", "300"),
		spec(t, d, "always", supervisor.RestartAlways, "", "sleep", "300"),
		spec(t, d, "backoff", supervisor.RestartAlways, "", "sh", "-c", "sleep 0.2; exit 1"),
		spec(t, d, "farewell", supervisor.RestartNever, "", "trapterm"),
		stubborn,
	} {
		if err := d.Sup.Start(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100 && !daemonLogHas(d, `"msg":"restarting"`); i++ {
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	begin := time.Now()
	d.Sup.Shutdown(context.Background())
	if took := time.Since(begin); took > 8*time.Second {
		t.Errorf("shutdown took %s", took)
	}
	if left := d.Sup.List(); len(left) != 0 {
		t.Errorf("still listed as running: %v", left)
	}
	for _, id := range []string{"plain", "always", "backoff", "farewell", "stubborn"} {
		checkNothingLeft(t, d, id)
	}
	if n := logCount(t, d, "farewell", "got TERM"); n != 1 {
		t.Errorf("last output of a stopping container logged %d times", n)
	}
}

func rules(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("nft", "list", "ruleset").CombinedOutput()
	if err != nil {
		t.Fatalf("nft: %v: %s", err, out)
	}
	return string(out)
}

// With its own network, a container's port rules, address and namespace go
// too, so the next container can publish the same port.
func TestShutdownReleasesPorts(t *testing.T) {
	if !nsrun.Run(t, "/run") {
		return
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not installed")
	}
	d := daemon.StartWith(t, daemon.Options{NetDriver: "native"})
	d.Image(t, "test/app:1", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sp := spec(t, d, "web", supervisor.RestartNever, "", "sleep", "300")
	sp.PortMappings = []network.PortMapping{{HostPort: 18080, ContainerPort: 80, Protocol: "tcp"}}
	if err := d.Sup.Start(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rules(t), "18080") {
		t.Fatal("no rule for the published port")
	}

	cancel()
	d.Sup.Shutdown(context.Background())
	if r := rules(t); strings.Contains(r, "18080") {
		t.Errorf("port rules left behind:\n%s", r)
	}
	if _, err := os.Stat("/run/nyxd/netns/web"); !os.IsNotExist(err) {
		t.Errorf("network namespace left behind (%v)", err)
	}
	checkNothingLeft(t, d, "web")
}

// A container that cannot be stopped must not keep nyxd from exiting.
func TestShutdownGivesUpAtDeadline(t *testing.T) {
	if !nsrun.Run(t) {
		return
	}
	d := setup(t)
	real, err := exec.LookPath("crun")
	if err != nil {
		t.Fatal(err)
	}
	// A crun that fails every command once the file broken exists.
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken")
	script := "#!/bin/sh\nif [ -e " + broken + " ]; then echo broken >&2; exit 1; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "crun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(filepath.Join(dir, "crun"), filepath.Join(d.Base, "run", "crun"))
	if err != nil {
		t.Fatal(err)
	}
	rt.SetCgroupManager("disabled")
	logged, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logged.Close()
	sup := supervisor.New(rt, d.Overlay, network.NewHostBackend(), d.Base, slog.New(slog.NewTextHandler(logged, nil)), d.Logs, d.Store, nil, "host", "auto", "")
	sup.SetRootless(true, false)
	if err := sup.Start(context.Background(), spec(t, d, "kept", supervisor.RestartNever, "", "sleep", "300")); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(broken)
		sup.Shutdown(context.Background())
	}()
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { sup.Shutdown(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not return after its deadline")
	}
	if out, _ := os.ReadFile(logged.Name()); !strings.Contains(string(out), "containers still running at the shutdown deadline") {
		t.Error("nothing logged about the container left running")
	}
}

// A container that stopped while nyxd was not running: the next start of nyxd
// removes its port rules and the rest.
func TestStartCleansUpStoppedContainers(t *testing.T) {
	if !nsrun.Run(t, "/run") {
		return
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not installed")
	}
	d := daemon.StartWith(t, daemon.Options{NetDriver: "native"})
	d.Image(t, "test/app:1", nil)
	ctx := context.Background()
	sp := spec(t, d, "web", supervisor.RestartNever, "", "sleep", "300")
	sp.PortMappings = []network.PortMapping{{HostPort: 18080, ContainerPort: 80, Protocol: "tcp"}}
	if err := d.Sup.Start(ctx, sp); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(d.Base, "supervisor", "containers", "web.json")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	before := rules(t)
	if err := d.Sup.Stop(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rules(t), "18080") {
		t.Fatal("port rules left after an ordinary stop")
	}
	// Put back what a killed nyxd leaves: the record and the rules.
	if err := os.WriteFile(record, data, 0o600); err != nil {
		t.Fatal(err)
	}
	restore := exec.Command("nft", "-f", "-")
	restore.Stdin = strings.NewReader("flush ruleset\n" + before)
	if out, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("nft: %v: %s", err, out)
	}
	if !strings.Contains(rules(t), "18080") {
		t.Fatal("rules not put back")
	}

	nm := native.NewManager(slog.New(slog.DiscardHandler))
	supervisor.New(d.Runtime, d.Overlay, nm, d.Base, slog.New(slog.DiscardHandler), d.Logs, d.Store, nil, "native", "off", "")
	if r := rules(t); strings.Contains(r, "18080") {
		t.Errorf("port rules left behind:\n%s", r)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Errorf("record left behind (%v)", err)
	}
}

// A stop or kill during the wait before a restart takes effect at once, and
// the container stays down.
func TestStopWhileWaitingToRestart(t *testing.T) {
	if !nsrun.Run(t) {
		return
	}
	d := setup(t)
	ctx := context.Background()
	for id, stop := range map[string]func(string) error{
		"stop": func(id string) error { return d.Sup.Stop(ctx, id) },
		"kill": func(id string) error { return d.Sup.Kill(ctx, id, "KILL") },
	} {
		sp := spec(t, d, id, supervisor.RestartAlways, "", "sh", "-c", "sleep 0.1; exit 1")
		if err := d.Sup.Start(ctx, sp); err != nil {
			t.Fatal(err)
		}
		// The third wait takes 0.9 s: long enough to stop in the middle of it.
		starts := func() int { return strings.Count(d.Log.String(), `"msg":"container started","id":"`+id+`"`) }
		waits := func() int { return strings.Count(d.Log.String(), `"msg":"restarting","id":"`+id+`"`) }
		daemon.WaitFor(t, 20*time.Second, "third restart", func() bool { return waits() >= 3 })
		before := starts()
		begin := time.Now()
		if err := stop(id); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		daemon.WaitFor(t, 2*time.Second, "container to be dropped", func() bool { return !listed(d, id) })
		if took := time.Since(begin); took > time.Second {
			t.Errorf("%s took %s", id, took)
		}
		time.Sleep(2 * time.Second) // longer than the wait it interrupted
		if n := starts(); n != before || listed(d, id) {
			t.Errorf("%s: started again (%d starts, then %d)", id, before, n)
		}
		checkNothingLeft(t, d, id)
	}
}
