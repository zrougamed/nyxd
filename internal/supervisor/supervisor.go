// Package supervisor manages container lifecycle: start, monitor, restart, stop.
// Implements restart policies: always, on-failure, unless-stopped, never.
//
// Networking is injected as [network.Backend] (native or CNI exec); see docs/networking.md.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zrougamed/nyxd/internal/bundle"
	"github.com/zrougamed/nyxd/internal/cgstats"
	"github.com/zrougamed/nyxd/internal/events"
	"github.com/zrougamed/nyxd/internal/health"
	"github.com/zrougamed/nyxd/internal/image"
	"github.com/zrougamed/nyxd/internal/logs"
	"github.com/zrougamed/nyxd/internal/netdns"
	"github.com/zrougamed/nyxd/internal/network"
	"github.com/zrougamed/nyxd/internal/overlay"
	"github.com/zrougamed/nyxd/internal/rootfs"
	"github.com/zrougamed/nyxd/internal/runtime"
	"github.com/zrougamed/nyxd/pkg/oci"
)

// defaultStopGrace is used when ContainerSpec.StopTimeout is zero (compose omitting
// stop_grace_period, or nyx run without an explicit stop budget). Matches Docker's
// default `docker stop` grace (~10s) instead of blocking ~90s on workloads that ignore SIGTERM.
const defaultStopGrace = 10 * time.Second

// RestartPolicy controls when a container is restarted after exit.
type RestartPolicy string

const (
	RestartAlways        RestartPolicy = "always"
	RestartOnFailure     RestartPolicy = "on-failure"
	RestartUnlessStopped RestartPolicy = "unless-stopped"
	RestartNever         RestartPolicy = "never"
)

// ContainerSpec fully describes a container to run.
type ContainerSpec struct {
	ID             string
	Image          string
	ImageConfig    *oci.ImageConfig
	ManifestLayers []oci.Descriptor // ordered lower→upper
	BlobPaths      []string

	Env          []string
	Args         []string
	WorkDir      string
	User         *bundle.User
	Resources    *bundle.Resources
	PortMappings []network.PortMapping
	ReadOnly     bool
	Hostname     string

	RestartPolicy RestartPolicy
	MaxRestarts   int // 0 = unlimited (for always/on-failure)
	StopTimeout   time.Duration

	Healthcheck *health.Config

	// ExtraMounts are OCI bind (or other) mounts merged into the bundle after defaults.
	ExtraMounts []bundle.Mount `json:"extra_mounts,omitempty"`
	// EmbedDNS marks compose services on CNI with -dns auto that use internal-only networks,
	// so the embedded resolver registers their hostnames. Ignored for native and for -dns embedded.
	EmbedDNS bool `json:"embed_dns,omitempty"`
	// DNS, when set, are IPv4 nameservers written into /etc/resolv.conf instead of
	// the bridge gateway. A volume mount at /etc/resolv.conf takes precedence.
	DNS []string `json:"dns,omitempty"`
	// HostAliases are names that resolve to the container on the host network
	// (where every container shares the loopback): a compose stack's service
	// names, so "db:5432" works as it does on a compose network.
	HostAliases []string `json:"host_aliases,omitempty"`
	// Labels are the container's labels (compose labels:, nyx run --label);
	// nyx.update opts it into automatic image updates.
	Labels map[string]string `json:"labels,omitempty"`
	// ComposeProject / ComposeService name the compose stack and service the
	// container belongs to (metrics labels); empty for nyx run.
	ComposeProject string `json:"compose_project,omitempty"`
	ComposeService string `json:"compose_service,omitempty"`
	// ComposeInternalNet is true when every compose network for the service has internal: true.
	// The native driver blocks IPv4 egress outside the bridge CIDR (nft forward).
	ComposeInternalNet bool `json:"compose_internal_net,omitempty"`
	// NetworkBridge / NetworkSubnet / NetworkGateway select a compose-owned
	// native bridge. Empty Bridge keeps the daemon default (nyxbr0).
	NetworkBridge  string `json:"network_bridge,omitempty"`
	NetworkSubnet  string `json:"network_subnet,omitempty"`
	NetworkGateway string `json:"network_gateway,omitempty"`

	Privileged      bool                    `json:"privileged,omitempty"`
	SeccompProfile  string                  `json:"seccomp_profile,omitempty"`
	ApparmorProfile string                  `json:"apparmor_profile,omitempty"`
	CapAdd          []string                `json:"cap_add,omitempty"`
	CapDrop         []string                `json:"cap_drop,omitempty"`
	NoNewPrivileges *bool                   `json:"no_new_privileges,omitempty"`
	Rlimits         []bundle.Rlimit         `json:"rlimits,omitempty"`
	UIDMappings     []bundle.LinuxIDMapping `json:"uid_mappings,omitempty"`
	GIDMappings     []bundle.LinuxIDMapping `json:"gid_mappings,omitempty"`

	// Terminal sets OCI process.terminal (docker run -t).
	Terminal bool `json:"terminal,omitempty"`
	// StdinOpen keeps container stdin open so interactive shells do not EOF-exit
	// (docker run -i). With a detached start the write end is held until cleanup.
	StdinOpen bool `json:"stdin_open,omitempty"`
	// AutoRemove deletes logs (and remaining state) when the container exits and
	// will not be restarted (docker run --rm).
	AutoRemove bool `json:"auto_remove,omitempty"`
	// HostNetwork shares the host's network namespace whatever the daemon's
	// driver (docker run --network host).
	HostNetwork bool `json:"host_network,omitempty"`
}

// containerEntry tracks runtime state for a supervised container.
type containerEntry struct {
	spec        ContainerSpec
	netNS       string
	ip          string
	bundleDir   string
	rootFS      string
	restarts    int
	stopped     bool          // intentionally stopped - don't restart
	restartWait chan struct{} // open while waiting to restart; closed by markStopped
	removed     bool          // being removed: leave no exited record
	logCancel   context.CancelFunc
	checker     *health.Checker
	cgroup      string // the container's cgroup while it runs (OOM detection)
	// runDone receives the result of the foreground `crun run` that owns the
	// workload. nil for containers re-adopted after a daemon restart.
	runDone <-chan error
	// exited is closed by supervise once the foreground run has returned.
	exited chan struct{}
	// stdinHold is the write end of a pipe kept open for StdinOpen without attach
	// (docker run -d -i). Closed on cleanup so the init process can see EOF.
	stdinHold *os.File
	// attachStdin/Stdout are set for RunAttached (foreground docker run -it).
	attachStdin  io.Reader
	attachStdout io.Writer
	attachSize   *runtime.TTYSize
	// finished is closed when supervise returns; see finishedChan.
	finished    chan struct{}
	monitorDone bool
	mu          sync.Mutex
}

// markStopped records that the container is meant to stay down and ends the
// wait before its next restart.
func (e *containerEntry) markStopped() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopped = true
	if e.restartWait != nil {
		close(e.restartWait)
		e.restartWait = nil
	}
}

func (e *containerEntry) isStopped() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopped
}

// waitRestart waits for d and reports whether the container is still to be
// restarted: false once it is stopped or ctx is done.
func (e *containerEntry) waitRestart(ctx context.Context, d time.Duration) bool {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return false
	}
	stop := make(chan struct{})
	e.restartWait = stop
	e.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-stop:
		return false
	case <-timer.C:
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.restartWait = nil
	return !e.stopped
}

// bumpRestarts counts one more restart and returns the new count. The
// counter is read under e.mu by inspect and metrics.
func (e *containerEntry) bumpRestarts() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.restarts++
	return e.restarts
}

// exitedChan returns the channel closed when the current foreground run ends,
// or nil when no foreground run is attached (re-adopted container).
func (e *containerEntry) exitedChan() chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exited
}

func waitClosed(ch <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

// Supervisor manages the full lifecycle of containers.
type Supervisor struct {
	rt       *runtime.Runtime
	ovl      *overlay.Manager
	net      network.Backend
	imgStore *image.Store // optional: re-adopt orphans via ResolvePulledImage
	logColl  *logs.Collector
	log      *slog.Logger
	baseDir  string // /var/lib/nyxd

	dns        netdns.Backend
	netDriver  string
	dnsMode    string
	dnsGateway string

	events *events.Bus // container events; nil publishes nothing

	// rootless: nyxd runs in its own user namespace. noCgroups: crun runs
	// with --cgroup-manager=disabled, so resource limits cannot be applied.
	rootless  bool
	noCgroups bool

	mu         sync.RWMutex
	containers map[string]*containerEntry
	wg         sync.WaitGroup
}

// New constructs a Supervisor. net must implement [network.Backend]
// (typically native in-process networking or the CNI exec [network.Manager]).
// logColl may be nil (stdio is discarded and no log files are written).
// imgStore may be nil; when set, the supervisor can re-adopt running crun containers
// after restart using bundle nyxd-meta.json when supervisor JSON is missing.
// dns selects optional embedded DNS; pass nil for [netdns.Noop]. netDriver and dnsMode
// mirror nyxd -net-driver and -dns (used for compose EmbedDNS and registration policy).
// dnsGateway is the IPv4 bridge address written into resolv.conf (e.g. 10.87.0.1).
func New(rt *runtime.Runtime, ovl *overlay.Manager, net network.Backend, baseDir string, log *slog.Logger, logColl *logs.Collector, imgStore *image.Store, dns netdns.Backend, netDriver, dnsMode, dnsGateway string) *Supervisor {
	if dns == nil {
		dns = netdns.Noop{}
	}
	s := &Supervisor{
		rt:         rt,
		ovl:        ovl,
		net:        net,
		imgStore:   imgStore,
		logColl:    logColl,
		log:        log,
		baseDir:    baseDir,
		dns:        dns,
		netDriver:  strings.ToLower(strings.TrimSpace(netDriver)),
		dnsMode:    strings.ToLower(strings.TrimSpace(dnsMode)),
		dnsGateway: strings.TrimSpace(dnsGateway),
		containers: make(map[string]*containerEntry),
	}
	s.reconcilePersisted()
	s.reconcileCrunOrphans()
	return s
}

// Start launches a container according to its spec and supervises it.
func (s *Supervisor) Start(ctx context.Context, spec ContainerSpec) error {
	if err := CheckContainerID(spec.ID); err != nil {
		return err
	}
	if spec.Healthcheck != nil {
		n := health.Normalize(*spec.Healthcheck)
		spec.Healthcheck = &n
	}
	s.mu.Lock()
	if _, exists := s.containers[spec.ID]; exists {
		s.mu.Unlock()
		return fmt.Errorf("container %s already running", spec.ID)
	}

	entry := &containerEntry{spec: spec}
	s.containers[spec.ID] = entry
	s.mu.Unlock()
	if _, existed := s.readExited(spec.ID); !existed {
		s.emit(events.Create, spec, nil)
	}

	fastExit, err := s.startOnce(ctx, entry)
	if err != nil {
		s.mu.Lock()
		delete(s.containers, spec.ID)
		s.mu.Unlock()
		removeBundle(filepath.Join(s.baseDir, "bundles", spec.ID))
		entry.markFinished()
		s.emitStartFailed(spec, err)
		return err
	}
	if fastExit {
		defer entry.markFinished()
		// Init exited with status 0 before we observed OCI "running" (e.g. default /bin/sh
		// with no stdin, or a very fast command). No supervisor loop; cleanup is done.
		s.emit(events.Start, spec, nil)
		s.emit(events.Die, spec, map[string]string{"exit_code": "0"})
		s.dropFinished(entry, 0)
		return nil
	}
	s.forgetExited(spec.ID) // running again: an older exited record is stale

	if spec.Healthcheck != nil {
		rctx, rcancel := readinessWaitContext(ctx, spec.Healthcheck)
		err := health.WaitReady(rctx, s.log, *spec.Healthcheck, spec.ID, s.rt.Binary(), s.rt.RootDir())
		rcancel()
		if err != nil {
			s.abortAfterFailedReadiness(entry)
			s.mu.Lock()
			delete(s.containers, spec.ID)
			s.mu.Unlock()
			s.removePersistedState(spec.ID)
			entry.markFinished()
			return fmt.Errorf("readiness: %w", err)
		}
	}

	s.startHealthMonitor(ctx, entry)

	s.wg.Add(1)
	go s.supervise(ctx, entry)

	return nil
}

// StartSequential calls [Supervisor.Start] for each spec in order.
// Callers should pass specs ordered by dependencies (e.g. [compose.TopologicalOrder] mapped to specs)
// so dependents start after dependencies complete startup (including readiness probes).
func (s *Supervisor) StartSequential(ctx context.Context, specs []ContainerSpec) error {
	for _, sp := range specs {
		if err := s.Start(ctx, sp); err != nil {
			return fmt.Errorf("start %s: %w", sp.ID, err)
		}
	}
	return nil
}

// RunAttached starts a container with stdio attached to the caller (docker run -it / -i).
// It blocks until the init process exits, then tears down state. Restart policy is ignored
// (the session ends when the client or init exits). AutoRemove deletes logs on exit.
func (s *Supervisor) RunAttached(ctx context.Context, spec ContainerSpec, stdin io.Reader, stdout io.Writer, sz *runtime.TTYSize) error {
	if err := CheckContainerID(spec.ID); err != nil {
		return err
	}
	if stdout == nil {
		stdout = io.Discard
	}
	s.mu.Lock()
	if _, exists := s.containers[spec.ID]; exists {
		s.mu.Unlock()
		return fmt.Errorf("container %s already running", spec.ID)
	}
	entry := &containerEntry{
		spec:         spec,
		attachStdin:  stdin,
		attachStdout: stdout,
		attachSize:   sz,
	}
	s.containers[spec.ID] = entry
	s.mu.Unlock()
	defer entry.markFinished() // no monitor goroutine: this call is the monitor

	fastExit, err := s.startOnce(ctx, entry)
	if err != nil {
		s.mu.Lock()
		delete(s.containers, spec.ID)
		s.mu.Unlock()
		removeBundle(filepath.Join(s.baseDir, "bundles", spec.ID))
		s.emitStartFailed(spec, err)
		return err
	}
	if fastExit {
		s.dropFinished(entry, 0)
		return nil
	}
	s.forgetExited(spec.ID)

	entry.mu.Lock()
	runDone := entry.runDone
	exited := entry.exited
	entry.mu.Unlock()
	var runErr error
	select {
	case <-ctx.Done():
		killCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = s.rt.Kill(killCtx, spec.ID, "KILL")
		cancel()
		if runDone != nil {
			select {
			case runErr = <-runDone:
			case <-time.After(30 * time.Second):
				runErr = ctx.Err()
			}
		} else {
			runErr = ctx.Err()
		}
	case runErr = <-runDone:
	}
	if exited != nil {
		select {
		case <-exited:
		default:
			close(exited)
		}
	}

	s.resetLogIO(entry)
	s.teardownNetwork(context.Background(), spec.ID)
	s.ovl.Remove(spec.ID) //nolint:errcheck
	_ = s.rt.Delete(context.Background(), spec.ID, true)
	s.finishExited(entry, runtime.ExitCode(runErr))
	return runErr
}

// waitStoppedOrForceDelete waits for crun to report stopped; if that times out or fails,
// runs `crun delete --force` so a wedged foreground `crun run` cannot block shutdown forever.
func (s *Supervisor) waitStoppedOrForceDelete(waitCtx context.Context, id, op string) error {
	if err := s.rt.WaitStopped(waitCtx, id); err != nil {
		s.log.Warn("wait for crun stopped failed or timed out", "id", id, "op", op, "err", err)
		delCtx, delCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer delCancel()
		if err2 := s.rt.Delete(delCtx, id, true); err2 != nil {
			return fmt.Errorf("wait container stopped: %w; force delete: %v", err, err2)
		}
		s.log.Info("crun delete --force after wait timeout", "id", id, "op", op)
		return nil
	}
	return nil
}

// Stop gracefully stops a container.
func (s *Supervisor) Stop(ctx context.Context, id string) error {
	return s.stop(ctx, id, 0)
}

// stop is Stop with a grace period that overrides the spec's when positive.
// It returns once the monitor has torn the container down, so the id is free
// for a new run and the container is listed as exited, not "absent".
func (s *Supervisor) stop(ctx context.Context, id string, grace time.Duration) error {
	s.mu.RLock()
	entry, ok := s.containers[id]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("container %s not found", id)
	}
	if err := s.stopProcess(ctx, entry, id, grace); err != nil {
		return err
	}
	if !waitClosed(entry.finishedChan(), waitFinishedTimeout) {
		s.log.Warn("container stopped but teardown still running", "id", id, "waited", waitFinishedTimeout)
	}
	return nil
}

// stopProcess signals the workload and waits for it to exit.
func (s *Supervisor) stopProcess(_ context.Context, entry *containerEntry, id string, grace time.Duration) error {

	entry.markStopped()

	waitBudget := entry.spec.StopTimeout
	if grace > 0 {
		waitBudget = grace
	}
	if waitBudget == 0 {
		waitBudget = defaultStopGrace
	}

	sig := "TERM"
	if cfg := entry.spec.ImageConfig; cfg != nil && cfg.Config.StopSignal != "" {
		sig = cfg.Config.StopSignal
	}

	s.log.Info("stopping container", "id", id, "signal", sig)

	killCtx, kcancel := context.WithTimeout(context.Background(), 20*time.Second)
	err := s.rt.Kill(killCtx, id, sig)
	kcancel()
	if err != nil {
		if runtime.CrunContainerAbsent(err) {
			s.log.Warn("crun stop: OCI state missing on disk", "id", id, "err", err)
		} else {
			s.log.Warn("graceful stop failed, forcing", "id", id, "err", err)
			killCtx2, kcancel2 := context.WithTimeout(context.Background(), 20*time.Second)
			err2 := s.rt.Kill(killCtx2, id, "KILL")
			kcancel2()
			if err2 != nil && !runtime.CrunContainerAbsent(err2) {
				entry.mu.Lock()
				entry.stopped = false
				entry.mu.Unlock()
				return fmt.Errorf("kill container: %w", err2)
			}
			if err2 != nil {
				s.log.Warn("crun KILL: OCI state missing on disk", "id", id, "err", err2)
			}
		}
	}

	// Containers started by this daemon: wait for the foreground `crun run` to
	// return (it carries the real exit status), SIGKILL after the grace period.
	if exited := entry.exitedChan(); exited != nil {
		if waitClosed(exited, waitBudget) {
			s.log.Info("container stopped", "id", id)
			return nil
		}
		s.log.Info("stop grace period expired, sending KILL", "id", id, "grace", waitBudget)
		killCtx, kcancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = s.rt.Kill(killCtx, id, "KILL")
		kcancel()
		if waitClosed(exited, 10*time.Second) {
			s.log.Info("container stopped", "id", id)
			return nil
		}
	}

	// Re-adopted containers (or a run that would not end): tear down the
	// foreground run and poll crun state, force-deleting on timeout.
	s.resetLogIO(entry)

	waitCtx, wcancel := context.WithTimeout(context.Background(), waitBudget)
	defer wcancel()
	if err := s.waitStoppedOrForceDelete(waitCtx, id, "stop"); err != nil {
		entry.mu.Lock()
		entry.stopped = false
		entry.mu.Unlock()
		return err
	}
	s.log.Info("container stopped", "id", id)
	return nil
}

// Kill sends a signal (default KILL) and waits for crun to report stopped.
// Sets stopped=true so restart policies do not respawn the container. A
// container that is still running 10s after a signal other than KILL handled
// it, and is left running.
func (s *Supervisor) Kill(_ context.Context, id string, signal string) error {
	if signal == "" {
		signal = "KILL"
	}
	s.mu.RLock()
	entry, ok := s.containers[id]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("container %s not found", id)
	}

	entry.markStopped()

	killCtx, kcancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer kcancel()
	s.log.Info("kill signal to container", "id", id, "signal", signal)
	err := s.rt.Kill(killCtx, id, signal)
	if err != nil {
		if !runtime.CrunContainerAbsent(err) {
			entry.mu.Lock()
			entry.stopped = false
			entry.mu.Unlock()
			return fmt.Errorf("kill container: %w", err)
		}
		s.log.Warn("crun kill: OCI state missing on disk; cancelling foreground run", "id", id, "err", err)
	}

	if exited := entry.exitedChan(); exited != nil {
		if waitClosed(exited, 10*time.Second) {
			s.log.Info("container stopped after kill", "id", id, "signal", signal)
			return nil
		}
		if signal != "KILL" && signal != "9" {
			// The workload handled the signal (e.g. HUP to reload) and keeps
			// running: delivered, and still subject to its restart policy.
			entry.mu.Lock()
			entry.stopped = false
			entry.mu.Unlock()
			s.log.Info("signal delivered, container still running", "id", id, "signal", signal)
			return nil
		}
	}

	// Unblock the supervisor's foreground `crun run` (CommandContext(logCtx)) so
	// runtime state can move to stopped and network teardown can proceed.
	s.resetLogIO(entry)

	waitCtx, wcancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer wcancel()
	if err := s.waitStoppedOrForceDelete(waitCtx, id, "kill"); err != nil {
		entry.mu.Lock()
		entry.stopped = false
		entry.mu.Unlock()
		return err
	}
	s.log.Info("container stopped after kill", "id", id, "signal", signal)
	return nil
}

// KillForRestart force-stops the workload without marking it intentionally stopped,
// so the supervisor loop can apply the restart policy after a health failure.
func (s *Supervisor) KillForRestart(ctx context.Context, id string) error {
	s.mu.RLock()
	entry, ok := s.containers[id]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("container %s not found", id)
	}

	killCtx, kcancel := context.WithTimeout(ctx, 20*time.Second)
	defer kcancel()
	s.log.Info("health restart: kill container", "id", id)
	err := s.rt.Kill(killCtx, id, "KILL")
	if err != nil && !runtime.CrunContainerAbsent(err) {
		return fmt.Errorf("kill container: %w", err)
	}
	if exited := entry.exitedChan(); exited != nil && waitClosed(exited, 10*time.Second) {
		s.log.Info("container stopped for health restart", "id", id)
		return nil
	}
	s.resetLogIO(entry)

	waitCtx, wcancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer wcancel()
	if err := s.waitStoppedOrForceDelete(waitCtx, id, "health_restart"); err != nil {
		return err
	}
	s.log.Info("container stopped for health restart", "id", id)
	return nil
}

// Remove stops and removes a container and all its resources.
func (s *Supervisor) Remove(ctx context.Context, id string) error {
	s.mu.RLock()
	entry, exists := s.containers[id]
	s.mu.RUnlock()
	if !exists {
		rec, ok := s.readExited(id)
		if !ok {
			return fmt.Errorf("container %s not found", id)
		}
		s.forgetExited(id)
		if s.logColl != nil {
			s.logColl.Remove(id)
		}
		s.emit(events.Remove, rec.Spec, nil)
		return nil
	}
	entry.mu.Lock()
	entry.removed = true
	spec := entry.spec
	entry.mu.Unlock()
	defer s.forgetExited(id)
	defer s.emit(events.Remove, spec, nil)

	if err := s.Stop(ctx, id); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		s.log.Warn("stop before remove", "id", id, "err", err)
	}

	s.rt.Delete(ctx, id, true) //nolint:errcheck

	s.mu.Lock()
	cur, still := s.containers[id]
	if still {
		delete(s.containers, id)
	}
	s.mu.Unlock()

	if still {
		s.cleanup(cur)
		return nil
	}
	// The monitor saw the stop first: it already tore down the network and
	// overlay (doing that again could release an address now in use) and
	// dropped the entry. What is left is the container's files.
	if s.logColl != nil {
		s.logColl.Remove(id)
	}
	removeBundle(entry.bundleDir)
	s.removePersistedState(id)
	return nil
}

// IsBindSourceInUse reports whether any supervised container has an extra mount whose
// Source is dir or a path under dir (e.g. a named volume directory still referenced).
func (s *Supervisor) IsBindSourceInUse(dir string) bool {
	dir = filepath.Clean(dir)
	if dir == "" || dir == "." {
		return false
	}
	sep := string(filepath.Separator)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.containers {
		for _, m := range e.spec.ExtraMounts {
			src := filepath.Clean(m.Source)
			if src == dir || strings.HasPrefix(src, dir+sep) {
				return true
			}
		}
	}
	return false
}

// List returns IDs of all supervised containers.
func (s *Supervisor) List() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.containers))
	for id := range s.containers {
		ids = append(ids, id)
	}
	return ids
}

// ContainerInfo is a stable JSON shape for list/ps APIs.
type ContainerInfo struct {
	ID          string `json:"id"`
	ShortID     string `json:"short_id"`
	Image       string `json:"image"`
	IP          string `json:"ip,omitempty"`
	Ports       string `json:"ports,omitempty"`
	Status      string `json:"status"`
	ExitCode    *int   `json:"exit_code,omitempty"` // exited containers only
	HostNetwork bool   `json:"host_network,omitempty"`
}

func formatPortMappings(pm []network.PortMapping) string {
	if len(pm) == 0 {
		return ""
	}
	var b strings.Builder
	for i, p := range pm {
		if i > 0 {
			b.WriteString(", ")
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		hostIP := p.HostIP
		if hostIP == "" {
			hostIP = "0.0.0.0"
		}
		fmt.Fprintf(&b, "%s:%d->%d/%s", hostIP, p.HostPort, p.ContainerPort, proto)
	}
	return b.String()
}

// ListInfo returns supervised containers with runtime status and network IP.
// Host-network containers have no bridge IP and no DNAT mappings; HostNetwork
// is set so CLIs can show "host" instead of blank columns.
func (s *Supervisor) ListInfo(_ context.Context) []ContainerInfo {
	s.mu.RLock()
	type snap struct {
		id, img, ip, ports string
		hostNet            bool
	}
	var snaps []snap
	for id, e := range s.containers {
		e.mu.Lock()
		snaps = append(snaps, snap{
			id:      id,
			img:     e.spec.Image,
			ip:      e.ip,
			ports:   formatPortMappings(e.spec.PortMappings),
			hostNet: s.onHostNetwork(e.spec),
		})
		e.mu.Unlock()
	}
	s.mu.RUnlock()

	sort.Slice(snaps, func(i, j int) bool { return snaps[i].id < snaps[j].id })

	// Do not use the HTTP request context for crun: if the client disconnects,
	// we still want accurate status instead of "unknown" from a cancelled state call.
	stateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out := make([]ContainerInfo, 0, len(snaps))
	for _, sn := range snaps {
		info := ContainerInfo{
			ID:          sn.id,
			ShortID:     DisplayID(sn.id),
			Image:       sn.img,
			IP:          sn.ip,
			Ports:       sn.ports,
			Status:      "unknown",
			HostNetwork: sn.hostNet,
		}
		if st, err := s.rt.State(stateCtx, sn.id); err == nil && st != nil {
			info.Status = st.Status
		} else if err != nil && runtime.CrunContainerAbsent(err) {
			info.Status = "absent"
		}
		out = append(out, info)
	}
	return out
}

// BaseDir returns the daemon data directory (e.g. /var/lib/nyxd).
func (s *Supervisor) BaseDir() string { return s.baseDir }

// ImageRefsInUse returns image references held by supervised containers (exact ContainerSpec.Image strings).
func (s *Supervisor) ImageRefsInUse() map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]struct{})
	for _, e := range s.containers {
		if r := strings.TrimSpace(e.spec.Image); r != "" {
			out[r] = struct{}{}
		}
	}
	// Exited containers keep their image until they are removed, so nyx
	// start still finds it after an image prune.
	for _, id := range s.ExitedIDs() {
		if rec, ok := s.readExited(id); ok {
			if r := strings.TrimSpace(rec.Spec.Image); r != "" {
				out[r] = struct{}{}
			}
		}
	}
	return out
}

// Shutdown stops all containers gracefully and returns once they are cleaned
// up, or when ctx is done.
func (s *Supervisor) Shutdown(ctx context.Context) {
	s.mu.RLock()
	ids := make([]string, 0, len(s.containers))
	for id := range s.containers {
		ids = append(ids, id)
	}
	s.mu.RUnlock()

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			stopCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			s.Stop(stopCtx, id) //nolint:errcheck
		}(id)
	}
	wg.Wait()
	monitors := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(monitors)
	}()
	select {
	case <-monitors:
	case <-ctx.Done():
		// A container that could not be stopped keeps its monitor.
		s.log.Warn("containers still running at the shutdown deadline", "ids", s.List())
	}
	s.dns.Shutdown()
}

func readinessWaitContext(parent context.Context, cfg *health.Config) (context.Context, context.CancelFunc) {
	if cfg == nil {
		return parent, func() {}
	}
	tick := 500 * time.Millisecond
	attempts := cfg.Retries + 8
	if attempts < 10 {
		attempts = 10
	}
	budget := cfg.StartPeriod + time.Duration(attempts)*(cfg.Timeout+tick)
	if budget < 45*time.Second {
		budget = 45 * time.Second
	}
	if budget > 15*time.Minute {
		budget = 15 * time.Minute
	}
	return context.WithTimeout(parent, budget)
}

func (s *Supervisor) abortAfterFailedReadiness(e *containerEntry) {
	id := e.spec.ID
	log := s.log.With("id", id)
	log.Warn("tearing down container after readiness failure")
	s.resetLogIO(e)
	// Not the caller's context: readiness may have failed because it expired,
	// and the teardown must still happen.
	ctx := context.Background()
	killCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.rt.Kill(killCtx, id, "KILL"); err != nil && !runtime.CrunContainerAbsent(err) {
		log.Warn("readiness abort kill", "err", err)
	}
	waitCtx, wcancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer wcancel()
	if err := s.waitStoppedOrForceDelete(waitCtx, id, "readiness_abort"); err != nil {
		log.Warn("readiness abort wait", "err", err)
	}
	s.teardownNetwork(ctx, id)
	s.ovl.Remove(id) //nolint:errcheck
	_ = s.rt.Delete(ctx, id, true)
}

func (s *Supervisor) startHealthMonitor(parent context.Context, e *containerEntry) {
	if e.spec.Healthcheck == nil {
		return
	}
	hc := *e.spec.Healthcheck
	if hc.Type == health.TypeNone || hc.Type == "" {
		return
	}
	onUnhealthy := func(id string) {
		tmp := &containerEntry{spec: e.spec}
		if !s.shouldRestart(tmp, 1) {
			s.log.Info("healthcheck unhealthy; restart policy does not restart", "id", id, "policy", e.spec.RestartPolicy)
			return
		}
		go func(id string) {
			killCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := s.KillForRestart(killCtx, id); err != nil {
				s.log.Warn("health-driven restart failed", "id", id, "err", err)
			}
		}(id)
	}
	chk := health.New(e.spec.ID, hc, s.rt.Binary(), s.rt.RootDir(), s.log, onUnhealthy)
	spec := e.spec
	chk.OnStatusChange(func(st health.Status) {
		s.emit(events.HealthStatus, spec, map[string]string{"status": string(st)})
	})
	e.mu.Lock()
	e.checker = chk
	e.mu.Unlock()
	chk.Start(parent)
}

func (e *containerEntry) stopHealth() {
	e.mu.Lock()
	c := e.checker
	e.checker = nil
	e.mu.Unlock()
	if c != nil {
		c.Stop()
	}
}

// SetRootless records that nyxd runs in its own user namespace and whether
// cgroup resource limits are available to containers.
func (s *Supervisor) SetRootless(rootless, cgroups bool) {
	s.rootless = rootless
	s.noCgroups = !cgroups
}

func (s *Supervisor) hostNetwork() bool { return s.netDriver == "host" }

// onHostNetwork reports whether spec runs in the host's network namespace.
func (s *Supervisor) onHostNetwork(spec ContainerSpec) bool {
	return s.hostNetwork() || spec.HostNetwork
}

// ─── Internal ──────────────────────────────────────────────────────────────────

// startOnce performs a single container start: overlay → network → bundle → crun.
// If the init process exits with code 0 before the supervisor observes OCI status "running",
// fastExit is true and runtime/network/overlay are already torn down; the caller must not
// start supervise (Start) or must treat the restart as an immediate exit (supervise).
func (s *Supervisor) startOnce(ctx context.Context, e *containerEntry) (fastExit bool, err error) {
	spec := e.spec
	log := s.log.With("id", spec.ID)

	if err := s.checkHostPorts(spec); err != nil {
		return false, err
	}

	// 1. Overlay: mount rootfs.
	rootFS, err := s.ovl.Prepare(spec.ID, spec.BlobPaths, spec.ImageConfig)
	if err != nil {
		return false, fmt.Errorf("overlay prepare: %w", err)
	}
	e.rootFS = rootFS

	// The image's USER applies unless the caller chose a user explicitly.
	user := spec.User
	if user == nil && spec.ImageConfig != nil && strings.TrimSpace(spec.ImageConfig.Config.User) != "" {
		u, err := rootfs.ResolveUser(rootFS, spec.ImageConfig.Config.User)
		if err != nil {
			s.ovl.Remove(spec.ID) //nolint:errcheck
			return false, fmt.Errorf("image user: %w", err)
		}
		user = &u
	}

	// 2. Network namespace + host networking (native or CNI plugins).
	// The host driver shares the host network: no namespace to create.
	var nsPath string
	if !s.onHostNetwork(spec) {
		nsPath, err = network.CreateNetNS(spec.ID)
		if err != nil {
			s.ovl.Remove(spec.ID) //nolint:errcheck
			return false, fmt.Errorf("netns: %w", err)
		}
	}
	e.netNS = nsPath

	var netOpts *network.SetupOptions
	if spec.ComposeInternalNet || strings.TrimSpace(spec.NetworkBridge) != "" {
		netOpts = &network.SetupOptions{
			Internal: spec.ComposeInternalNet,
			Bridge:   strings.TrimSpace(spec.NetworkBridge),
			Subnet:   strings.TrimSpace(spec.NetworkSubnet),
			Gateway:  strings.TrimSpace(spec.NetworkGateway),
		}
	}
	var ip string
	if spec.HostNetwork && !s.hostNetwork() {
		// Nothing to set up: no namespace, and the API refuses published ports.
		log.Info("network: host")
	} else {
		ip, err = s.net.Setup(ctx, spec.ID, nsPath, spec.PortMappings, netOpts)
		if err != nil {
			network.DeleteNetNS(spec.ID) //nolint:errcheck
			s.ovl.Remove(spec.ID)        //nolint:errcheck
			return false, fmt.Errorf("network setup: %w", err)
		}
		log.Info("network assigned", "ip", ip)
	}
	e.ip = ip
	if fw := s.hostForwards(spec.ID); len(fw) > 0 {
		log.Info("host network: forwarding published ports", "forward", fw)
	}

	// 3. Generate OCI bundle.
	bundleDir := fmt.Sprintf("%s/bundles/%s", s.baseDir, spec.ID)
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		s.teardownNetwork(ctx, spec.ID)
		s.ovl.Remove(spec.ID) //nolint:errcheck
		return false, fmt.Errorf("bundle dir: %w", err)
	}
	resolvPath, err := s.writeBundleResolv(bundleDir, spec)
	if err != nil {
		s.teardownNetwork(ctx, spec.ID)
		s.ovl.Remove(spec.ID) //nolint:errcheck
		return false, fmt.Errorf("bundle resolv: %w", err)
	}
	extraMounts := spec.ExtraMounts
	if hostsPath, err := s.writeBundleHosts(bundleDir, spec); err != nil {
		log.Warn("bundle hosts", "err", err)
	} else if hostsPath != "" {
		extraMounts = append([]bundle.Mount{{
			Type: "bind", Source: hostsPath, Destination: "/etc/hosts",
			Options: []string{"rbind", "ro", "nosuid", "nodev"},
		}}, extraMounts...)
	}
	resources := spec.Resources
	if resources != nil && s.noCgroups {
		log.Warn("cgroups unavailable (rootless without delegation): resource limits are not applied")
		resources = nil
	}
	aaProfile := resolveApparmorProfile(spec.ApparmorProfile, log)
	_, err = bundle.Generate(bundleDir, bundle.Options{
		ContainerID:     spec.ID,
		RootFS:          rootFS,
		NetNS:           nsPath,
		ImageConfig:     spec.ImageConfig,
		Env:             spec.Env,
		Args:            spec.Args,
		WorkDir:         spec.WorkDir,
		User:            user,
		Resources:       resources,
		ReadOnly:        spec.ReadOnly,
		Hostname:        spec.Hostname,
		ExtraMounts:     extraMounts,
		ResolvConfPath:  resolvPath,
		SeccompProfile:  spec.SeccompProfile,
		ApparmorProfile: aaProfile,
		CapAdd:          spec.CapAdd,
		CapDrop:         spec.CapDrop,
		Privileged:      spec.Privileged,
		NoNewPrivileges: spec.NoNewPrivileges,
		Rlimits:         spec.Rlimits,
		UIDMappings:     spec.UIDMappings,
		GIDMappings:     spec.GIDMappings,
		HostNetwork:     s.onHostNetwork(spec),
		Rootless:        s.rootless,
		Terminal:        spec.Terminal,
	})
	if err != nil {
		s.teardownNetwork(ctx, spec.ID)
		s.ovl.Remove(spec.ID) //nolint:errcheck
		return false, fmt.Errorf("bundle: %w", err)
	}
	e.bundleDir = bundleDir

	meta := bundleRunMeta{
		Image:    spec.Image,
		IP:       ip,
		Env:      spec.Env,
		Args:     spec.Args,
		Hostname: spec.Hostname,
		Restart:  string(spec.RestartPolicy),
		Publish:  portMappingsToPublishStrings(spec.PortMappings),
	}
	if err := writeBundleRunMeta(bundleDir, meta); err != nil {
		log.Warn("write bundle meta", "err", err)
	}

	s.ensureCrunIDFreeForFreshStart(ctx, spec.ID, log)

	// 4. crun run (foreground): stdio piped to log collector JSONL files.
	e.mu.Lock()
	if e.logCancel != nil {
		e.logCancel()
		e.logCancel = nil
	}
	// Not cancelled with ctx: when nyxd stops, crun and the log readers stay
	// until Shutdown has stopped the container, so its last output and its
	// exit status are not lost.
	logCtx, logCancel := context.WithCancel(context.WithoutCancel(ctx))
	e.logCancel = logCancel
	e.mu.Unlock()

	soR, soW, err := os.Pipe()
	if err != nil {
		logCancel()
		s.teardownNetwork(ctx, spec.ID)
		s.ovl.Remove(spec.ID) //nolint:errcheck
		return false, fmt.Errorf("stdio pipe: %w", err)
	}
	seR, seW, err := os.Pipe()
	if err != nil {
		_ = soR.Close()
		_ = soW.Close()
		logCancel()
		s.teardownNetwork(ctx, spec.ID)
		s.ovl.Remove(spec.ID) //nolint:errcheck
		return false, fmt.Errorf("stdio pipe: %w", err)
	}

	var stdin io.Reader
	switch {
	case e.attachStdin != nil || e.attachStdout != nil:
		stdin = e.attachStdin
	case spec.StdinOpen:
		pr, pw, err := os.Pipe()
		if err != nil {
			_ = soR.Close()
			_ = soW.Close()
			_ = seR.Close()
			_ = seW.Close()
			logCancel()
			s.teardownNetwork(ctx, spec.ID)
			s.ovl.Remove(spec.ID) //nolint:errcheck
			return false, fmt.Errorf("stdin pipe: %w", err)
		}
		stdin = pr
		e.mu.Lock()
		e.stdinHold = pw
		e.mu.Unlock()
	}

	if s.logColl != nil {
		go func() {
			defer soR.Close()
			s.logColl.Stream(logCtx, spec.ID, "stdout", soR)
		}()
		go func() {
			defer seR.Close()
			s.logColl.Stream(logCtx, spec.ID, "stderr", seR)
		}()
	} else {
		go func() {
			defer soR.Close()
			_, _ = io.Copy(io.Discard, soR)
		}()
		go func() {
			defer seR.Close()
			_, _ = io.Copy(io.Discard, seR)
		}()
	}

	outW := io.Writer(soW)
	errW := io.Writer(seW)
	tty := spec.Terminal
	var sz *runtime.TTYSize
	if e.attachStdout != nil {
		outW = io.MultiWriter(e.attachStdout, soW)
		if tty {
			// A PTY is one stream. Distinct MultiWriters that both wrap attachStdout
			// make runForegroundTTY (which merges stdout+stderr) echo every byte twice
			// to the client (doubled prompts and typed characters).
			errW = outW
		} else {
			errW = io.MultiWriter(e.attachStdout, seW)
		}
		sz = e.attachSize
	}

	runErr := make(chan error, 1)
	go func() {
		defer soW.Close()
		defer seW.Close()
		if rc, ok := stdin.(*os.File); ok && e.attachStdin == nil {
			defer rc.Close()
		}
		runErr <- s.rt.RunForeground(logCtx, spec.ID, bundleDir, stdin, outW, errW, tty, sz)
	}()

	startDeadline := time.NewTimer(30 * time.Second)
	defer startDeadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case err := <-runErr:
			if err != nil {
				logCancel()
				s.teardownNetwork(ctx, spec.ID)
				s.ovl.Remove(spec.ID) //nolint:errcheck
				return false, fmt.Errorf("container exited while starting (%w)", err)
			}
			// Foreground crun returned while we never ticked "running": init exited with 0
			// (short-lived workload or shell with no stdin). Same teardown as a normal exit.
			s.finishForegroundFastExit(ctx, e)
			return true, nil
		case <-ctx.Done():
			_ = s.rt.Delete(context.WithoutCancel(ctx), spec.ID, true)
			logCancel()
			s.teardownNetwork(ctx, spec.ID)
			s.ovl.Remove(spec.ID) //nolint:errcheck
			return false, fmt.Errorf("start interrupted: %w", ctx.Err())
		case <-tick.C:
			st, err2 := s.rt.State(ctx, spec.ID)
			if err2 == nil && st != nil && st.Status == "running" {
				e.mu.Lock()
				e.runDone = runErr
				e.exited = make(chan struct{})
				e.cgroup = cgstats.CgroupPath(st.Pid)
				e.mu.Unlock()
				log.Info("container started", "image", spec.Image, "ip", ip)
				s.emit(events.Start, spec, nil)
				s.registerEmbeddedDNS(spec, ip)
				if err := s.persistContainerEntry(e); err != nil {
					log.Warn("persist supervisor state", "err", err)
				}
				return false, nil
			}
		case <-startDeadline.C:
			logCancel()
			s.teardownNetwork(ctx, spec.ID)
			s.ovl.Remove(spec.ID) //nolint:errcheck
			return false, fmt.Errorf("crun run: timeout waiting for running state")
		}
	}
}

// ensureCrunIDFreeForFreshStart removes OCI state for id if crun still has it.
// After an unclean shutdown the supervisor may have no record while crun does,
// which makes `crun run` fail with "already exists" and leaves `nyx ps` empty.
func (s *Supervisor) ensureCrunIDFreeForFreshStart(ctx context.Context, id string, log *slog.Logger) {
	_, err := s.rt.State(ctx, id)
	if err != nil {
		if runtime.CrunContainerAbsent(err) {
			return
		}
		log.Debug("crun state probe before run", "id", id, "err", err)
		return
	}
	log.Warn("crun id already in runtime; deleting stale state before run", "id", id)
	if err := s.rt.Delete(ctx, id, true); err != nil && !runtime.CrunContainerAbsent(err) {
		log.Warn("stale crun delete before run", "id", id, "err", err)
	}
}

// finishForegroundFastExit tears down after crun's foreground `run` returns with exit
// status 0 before we observed OCI "running" (race with the status ticker).
func (s *Supervisor) finishForegroundFastExit(ctx context.Context, e *containerEntry) {
	s.resetLogIO(e)
	s.closeStdinHold(e)
	s.teardownNetwork(ctx, e.spec.ID)
	s.ovl.Remove(e.spec.ID)                                   //nolint:errcheck
	s.rt.Delete(context.WithoutCancel(ctx), e.spec.ID, false) //nolint:errcheck
}

// supervise watches a container and applies restart policy. A cancelled ctx
// (nyxd is stopping) ends the restarts, not the watching: Shutdown stops the
// container, and its network, overlay and crun state are cleaned up here.
func (s *Supervisor) supervise(ctx context.Context, e *containerEntry) {
	defer s.wg.Done()
	defer e.markFinished()

	log := s.log.With("id", e.spec.ID)
	cleanCtx := context.WithoutCancel(ctx)

	for {
		// Wait for container exit: the exit status of the foreground `crun run`
		// we started (crun removes its state on exit, so polling cannot see the
		// code), or crun state polling for re-adopted containers.
		e.mu.Lock()
		runDone := e.runDone
		exited := e.exited
		e.runDone = nil
		e.mu.Unlock()
		var exitCode int
		if runDone != nil {
			exitCode = runtime.ExitCode(<-runDone)
			close(exited)
		} else {
			var err error
			exitCode, err = s.rt.WaitForExit(cleanCtx, e.spec.ID)
			if err != nil {
				log.Warn("wait error", "err", err)
			}
		}

		e.stopHealth()

		e.mu.Lock()
		intentionallyStopped := e.stopped
		e.mu.Unlock()

		log.Info("container exited", "exitCode", exitCode, "intentional", intentionallyStopped)
		s.emitDie(e, exitCode, intentionallyStopped)

		s.resetLogIO(e)

		// Cleanup network + overlay.
		s.teardownNetwork(ctx, e.spec.ID)
		s.ovl.Remove(e.spec.ID) //nolint:errcheck

		if intentionallyStopped {
			s.rt.Delete(cleanCtx, e.spec.ID, false) //nolint:errcheck
			s.finishExited(e, exitCode)
			return
		}

		// Apply restart policy.
		if !s.shouldRestart(e, exitCode) {
			log.Info("not restarting", "policy", e.spec.RestartPolicy, "restarts", e.restarts)
			s.rt.Delete(cleanCtx, e.spec.ID, false) //nolint:errcheck
			s.finishExited(e, exitCode)
			return
		}

		attempt := e.bumpRestarts()
		delay := backoff(attempt)
		log.Info("restarting", "attempt", attempt, "delay", delay)
		s.emit(events.Restart, e.spec, map[string]string{"attempt": strconv.Itoa(attempt)})

		if !e.waitRestart(ctx, delay) {
			s.rt.Delete(cleanCtx, e.spec.ID, false) //nolint:errcheck
			s.finishExited(e, exitCode)
			return
		}

	outer:
		for {
			fastExit, err := s.startOnce(ctx, e)
			if err != nil {
				if ctx.Err() != nil {
					s.finishExited(e, exitCode)
					return
				}
				log.Error("restart failed", "err", err)
				if !e.waitRestart(ctx, 5*time.Second) {
					s.finishExited(e, exitCode)
					return
				}
				continue outer
			}
			if !fastExit {
				// Running again: health checks resume (they stop on every
				// exit), then wait for it to exit.
				s.startHealthMonitor(ctx, e)
				if e.isStopped() {
					// Stopped while it was starting: the stop found nothing to signal.
					if err := s.rt.Kill(cleanCtx, e.spec.ID, "KILL"); err != nil {
						log.Warn("kill container stopped during its restart", "err", err)
					}
				}
				break outer
			}
			// Init exited with 0 before "running" again; cleanup already done in startOnce.
			exitCode := 0
			e.mu.Lock()
			intentionallyStopped := e.stopped
			e.mu.Unlock()
			log.Info("container exited", "exitCode", exitCode, "intentional", intentionallyStopped)
			s.emitDie(e, exitCode, intentionallyStopped)
			if intentionallyStopped {
				s.dropFinished(e, exitCode)
				return
			}
			if !s.shouldRestart(e, exitCode) {
				log.Info("not restarting", "policy", e.spec.RestartPolicy, "restarts", e.restarts)
				s.dropFinished(e, exitCode)
				return
			}
			attempt := e.bumpRestarts()
			delay := backoff(attempt)
			log.Info("restarting", "attempt", attempt, "delay", delay)
			s.emit(events.Restart, e.spec, map[string]string{"attempt": strconv.Itoa(attempt)})
			if !e.waitRestart(ctx, delay) {
				s.dropFinished(e, exitCode)
				return
			}
		}
	}
}

func (s *Supervisor) shouldRestart(e *containerEntry, exitCode int) bool {
	spec := e.spec

	if spec.MaxRestarts > 0 && e.restarts >= spec.MaxRestarts {
		return false
	}

	switch spec.RestartPolicy {
	case RestartAlways:
		return true
	case RestartOnFailure:
		return exitCode != 0
	case RestartUnlessStopped:
		return true
	case RestartNever, "":
		return false
	default:
		return false
	}
}

func (s *Supervisor) teardownNetwork(ctx context.Context, id string) {
	// The clean-up has to run when nyxd is stopping, too.
	ctx = context.WithoutCancel(ctx)
	if s.hostNetwork() {
		// No namespace; stops the published-port forwarders.
		if err := s.net.Teardown(ctx, id, ""); err != nil {
			s.log.Warn("network teardown", "id", id, "err", err)
		}
		return
	}
	nsPath := fmt.Sprintf("/run/nyxd/netns/%s", id)
	s.mu.RLock()
	entry, ok := s.containers[id]
	s.mu.RUnlock()
	if ok && entry.spec.HostNetwork {
		return // never had a namespace or driver setup
	}
	if ok {
		s.dnsDeregisterForSpec(entry.spec)
	}
	if err := s.net.Teardown(ctx, id, nsPath); err != nil {
		s.log.Warn("network teardown", "id", id, "err", err)
	}
	if err := network.DeleteNetNS(id); err != nil {
		s.log.Warn("netns delete", "id", id, "err", err)
	}
}

func (s *Supervisor) cleanup(e *containerEntry) {
	e.stopHealth()
	s.resetLogIO(e)
	s.closeStdinHold(e)
	if s.logColl != nil {
		s.logColl.Remove(e.spec.ID)
	}
	if e.netNS != "" {
		s.dnsDeregisterForSpec(e.spec)
		s.net.Teardown(context.Background(), e.spec.ID, e.netNS) //nolint:errcheck
		network.DeleteNetNS(e.spec.ID)                           //nolint:errcheck
	}
	s.ovl.Remove(e.spec.ID) //nolint:errcheck
	removeBundle(e.bundleDir)
	s.removePersistedState(e.spec.ID)
}

// finishExited drops supervisor state after a final exit (no restart).
func (s *Supervisor) finishExited(e *containerEntry, exitCode int) {
	s.closeStdinHold(e)
	s.dropFinished(e, exitCode)
}

// dropFinished records the exited container (so nyx start can bring it back)
// and drops its running state. The record is written before the entry leaves
// the map: once a container no longer shows as running, its record exists.
// With AutoRemove, logs are deleted instead (docker run --rm).
func (s *Supervisor) dropFinished(e *containerEntry, exitCode int) {
	e.mu.Lock()
	removed := e.removed
	e.mu.Unlock()
	if !removed {
		s.recordExited(e.spec, exitCode)
	}
	s.mu.Lock()
	if cur, ok := s.containers[e.spec.ID]; ok && cur == e {
		delete(s.containers, e.spec.ID)
	}
	s.mu.Unlock()
	s.removePersistedState(e.spec.ID)
	removeBundle(e.bundleDir)
	if e.spec.AutoRemove && s.logColl != nil {
		s.logColl.Remove(e.spec.ID)
	}
}

func (s *Supervisor) closeStdinHold(e *containerEntry) {
	e.mu.Lock()
	h := e.stdinHold
	e.stdinHold = nil
	e.mu.Unlock()
	if h != nil {
		_ = h.Close()
	}
}

func (s *Supervisor) resetLogIO(e *containerEntry) {
	e.mu.Lock()
	c := e.logCancel
	e.logCancel = nil
	e.mu.Unlock()
	if c != nil {
		c()
	}
}

// backoff returns an exponential backoff delay capped at 30s, with small jitter.
func backoff(attempt int) time.Duration {
	d := time.Duration(attempt) * time.Duration(attempt) * 100 * time.Millisecond
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(d/10 + 1))) // up to ~10% extra
	return d + jitter
}
