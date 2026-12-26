// Package control exposes a minimal HTTP API over a Unix domain socket for nyxd.
// The companion CLI is cmd/nyx (binary: nyx). API contract: docs/openapi.yaml.
package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zrougamed/nyxd/internal/events"
	"github.com/zrougamed/nyxd/internal/update"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zrougamed/nyxd/internal/build"
	"github.com/zrougamed/nyxd/internal/bundle"
	"github.com/zrougamed/nyxd/internal/compose"
	"github.com/zrougamed/nyxd/internal/health"
	"github.com/zrougamed/nyxd/internal/image"
	"github.com/zrougamed/nyxd/internal/logs"
	"github.com/zrougamed/nyxd/internal/network"
	"github.com/zrougamed/nyxd/internal/runtime"
	"github.com/zrougamed/nyxd/internal/supervisor"
)

// mimeExecStreamV1 request body: one JSON line {"argv":[...],"tty":true}\n then bytes streamed to
// crun exec stdin until the client closes the body (nyx exec -i).
const mimeExecStreamV1 = "application/x-nyxd-exec+v1"

// mimeRunStreamV1: one JSON line (runRequest) then optional stdin bytes (nyx run -i / -it).
const mimeRunStreamV1 = "application/x-nyxd-run+v1"

// Lister optionally lists supervised container IDs.
type Lister interface {
	List() []string
}

// writeTimeout bounds how long a response may take; long-running handlers
// lift it with noWriteDeadline. A variable so tests can shorten it.
var writeTimeout = 15 * time.Minute

// Server serves HTTP on a Unix socket (e.g. /run/nyxd/nyxd.sock).
type Server struct {
	log         *slog.Logger
	rt          *runtime.Runtime
	store       *image.Store
	lister      Lister
	sup         *supervisor.Supervisor
	dataDir     string // e.g. /var/lib/nyxd (for container log files)
	baseCtx     context.Context
	version     string
	gitCommit   string
	buildDate   string
	logDir      string // container logs; empty means dataDir/logs
	secretsDir  string // tmpfs root for compose secret copies
	info        DaemonInfo
	events      *events.Bus
	updater     *update.Updater
	started     time.Time
	socket      string
	socketGroup string // optional: chgrp socket for non-root nyx clients (0660)

	netDriver string
	dnsMode   string

	builder *build.Builder // optional: POST /v1/build

	srv    *http.Server
	ln     net.Listener
	execMu sync.Mutex
}

// New constructs a control server. sup may be nil (run returns 503). store may be nil (pull 503).
// baseCtx should be the daemon lifetime context (e.g. signal-notify ctx) for supervisor.Start.
// lister is used for GET /v1/containers; if nil but sup non-nil, sup is used as Lister.
// dataDir is the daemon base directory (logs live under dataDir/logs).
// socketGroup is optional (e.g. "nyxd"); when set, the socket is chown root:group and mode 0660
// so members of that POSIX group can connect without sudo.
// netDriver and dnsMode mirror nyxd -net-driver and -dns for compose stack DNS policy.
func New(log *slog.Logger, rt *runtime.Runtime, store *image.Store, sup *supervisor.Supervisor, baseCtx context.Context, lister Lister, version, commit, date, dataDir, socket, socketGroup, netDriver, dnsMode string) *Server {
	l := lister
	if l == nil && sup != nil {
		l = sup
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &Server{
		log: log, rt: rt, store: store, lister: l, sup: sup, dataDir: dataDir, baseCtx: baseCtx,
		version: version, gitCommit: commit, buildDate: date, started: time.Now(),
		socket:      socket,
		socketGroup: strings.TrimSpace(socketGroup),
		netDriver:   strings.TrimSpace(netDriver),
		dnsMode:     strings.TrimSpace(dnsMode),
	}
}

// Start binds the Unix socket and serves HTTP until Shutdown is called.
func (s *Server) Start() error {
	if s.socket == "" {
		s.log.Info("control API disabled", "reason", "empty -socket path")
		return nil
	}
	dir := filepath.Dir(s.socket)
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return fmt.Errorf("control socket dir: %w", err)
	}
	_ = os.Remove(s.socket)
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		return fmt.Errorf("control listen %s: %w", s.socket, err)
	}
	if err := os.Chmod(s.socket, 0o660); err != nil {
		_ = ln.Close()
		return fmt.Errorf("control socket chmod: %w", err)
	}
	if s.socketGroup != "" {
		grp, err := user.LookupGroup(s.socketGroup)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("control socket group %q: %w", s.socketGroup, err)
		}
		gid, err := strconv.Atoi(grp.Gid)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("control socket group gid: %w", err)
		}
		if err := os.Chown(s.socket, 0, gid); err != nil {
			_ = ln.Close()
			return fmt.Errorf("control socket chown: %w", err)
		}
		s.log.Info("control API socket group", "group", s.socketGroup, "gid", gid)
	}
	s.ln = ln

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", s.handlePing)
	mux.HandleFunc("GET /v1/version", s.handleVersion)
	mux.HandleFunc("GET /v1/info", s.handleInfo)
	mux.HandleFunc("GET /v1/events", s.handleEvents)
	mux.HandleFunc("GET /v1/updates", s.handleUpdates)
	mux.HandleFunc("POST /v1/updates", s.handleUpdates)
	mux.HandleFunc("GET /v1/system/df", s.handleSystemDF)
	mux.HandleFunc("POST /v1/system/prune", s.handleSystemPrune)
	mux.HandleFunc("GET /v1/metrics", s.handleMetrics)
	mux.HandleFunc("GET /v1/network", s.handleNetwork)
	mux.HandleFunc("GET /v1/containers", s.handleContainers)
	mux.HandleFunc("GET /v1/containers/stats", s.handleContainerStats)
	mux.HandleFunc("GET /v1/containers/{id}/inspect", s.handleContainerInspect)
	mux.HandleFunc("POST /v1/containers/{id}/exec", s.handleExec)
	mux.HandleFunc("POST /v1/containers/{id}/stop", s.handleContainerStop)
	mux.HandleFunc("POST /v1/containers/{id}/start", s.handleContainerStart)
	mux.HandleFunc("POST /v1/containers/{id}/restart", s.handleContainerRestart)
	mux.HandleFunc("POST /v1/containers/{id}/remove", s.handleContainerRemove)
	mux.HandleFunc("POST /v1/containers/{id}/kill", s.handleContainerKill)
	mux.HandleFunc("GET /v1/containers/{id}/logs", s.handleContainerLogs)
	mux.HandleFunc("GET /v1/containers/{id}/archive", s.handleArchiveGet)
	mux.HandleFunc("PUT /v1/containers/{id}/archive", s.handleArchivePut)
	mux.HandleFunc("POST /v1/containers/run", s.handleContainerRun)
	mux.HandleFunc("POST /v1/compose/up", s.handleComposeUp)
	mux.HandleFunc("POST /v1/compose/stop", s.handleComposeStop)
	mux.HandleFunc("POST /v1/compose/start", s.handleComposeStart)
	mux.HandleFunc("POST /v1/compose/restart", s.handleComposeRestart)
	mux.HandleFunc("POST /v1/compose/down", s.handleComposeDown)
	mux.HandleFunc("POST /v1/images/pull", s.handleImagePull)
	mux.HandleFunc("GET /v1/images", s.handleImagesList)
	mux.HandleFunc("GET /v1/images/inspect", s.handleImageInspect)
	mux.HandleFunc("POST /v1/images/remove", s.handleImagesRemove)
	mux.HandleFunc("POST /v1/images/prune", s.handleImagesPrune)
	mux.HandleFunc("POST /v1/build", s.handleBuild)
	mux.HandleFunc("POST /v1/images/tag", s.handleImageTag)
	mux.HandleFunc("POST /v1/images/push", s.handleImagePush)
	mux.HandleFunc("GET /v1/images/save", s.handleImageSave)
	mux.HandleFunc("POST /v1/images/load", s.handleImageLoad)

	// ReadHeaderTimeout caps slow clients parsing headers; ReadTimeout must stay 0 so
	// POST bodies can stream indefinitely (e.g. nyx exec -i stdin). A positive ReadTimeout
	// applies to the whole request from readRequest start and cancels r.Context mid-exec.
	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      writeTimeout,
	}
	go func() {
		s.log.Info("control API listening", "socket", s.socket)
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Error("control server", "err", err)
		}
	}()
	return nil
}

// Shutdown stops the HTTP server and removes the socket path.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	err := s.srv.Shutdown(ctx)
	if s.ln != nil {
		_ = s.ln.Close()
	}
	if s.socket != "" {
		_ = os.Remove(s.socket)
	}
	return err
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"daemon":    "nyxd",
		"version":   s.version,
		"commit":    s.gitCommit,
		"buildDate": s.buildDate,
	})
}

func (s *Server) handleNetwork(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(network.ActiveIdentity(s.netDriver))
}

func (s *Server) handleContainers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	detail := r.URL.Query().Get("detail") == "1" || r.URL.Query().Get("detail") == "true"

	var ids []string
	if s.lister != nil {
		ids = s.lister.List()
	}

	if detail && s.sup != nil {
		items := s.sup.ListInfo(r.Context())
		if a := r.URL.Query().Get("all"); a == "1" || a == "true" {
			items = append(items, s.sup.ExitedInfo()...)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"containers": ids,
			"items":      items,
		})
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{"containers": ids})
}

type execRequest struct {
	Argv []string `json:"argv"`
	TTY  bool     `json:"tty,omitempty"`
	Rows uint16   `json:"rows,omitempty"`
	Cols uint16   `json:"cols,omitempty"`
}

// execTTYWinSize returns the initial PTY dimensions for crun exec --tty.
// When tty is false, returns nil. When rows/cols are omitted or zero, returns nil
// so the runtime applies a non-zero default (see [runtime.Runtime.execTTY]).
func execTTYWinSize(body execRequest) *runtime.TTYSize {
	if !body.TTY {
		return nil
	}
	if body.Rows == 0 && body.Cols == 0 {
		return nil
	}
	w := &runtime.TTYSize{Rows: 24, Cols: 80}
	if body.Rows > 0 {
		w.Rows = body.Rows
	}
	if body.Cols > 0 {
		w.Cols = body.Cols
	}
	return w
}

type flushWriter struct{ http.ResponseWriter }

func (fw *flushWriter) Write(p []byte) (int, error) {
	n, err := fw.ResponseWriter.Write(p)
	if f, ok := fw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	return n, err
}

func readExecJSONLine(br *bufio.Reader, max int) ([]byte, error) {
	line, err := br.ReadBytes('\n')
	if len(line) > max {
		return nil, fmt.Errorf("exec header line exceeds %d bytes", max)
	}
	s := bytes.TrimSpace(line)
	if len(s) == 0 {
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return nil, fmt.Errorf("empty exec header line")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return s, nil
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	canon, err := s.resolveContainerID(id)
	if err != nil {
		writeResolveError(w, err)
		return
	}
	id = canon

	var body execRequest
	var stdin io.Reader

	ct := strings.TrimSpace(strings.ToLower(r.Header.Get("Content-Type")))
	switch {
	case ct == mimeExecStreamV1:
		br := bufio.NewReader(r.Body)
		hdr, err := readExecJSONLine(br, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(hdr, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stdin = br
	default:
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(body.Argv) == 0 {
		http.Error(w, "empty argv", http.StatusBadRequest)
		return
	}

	s.execMu.Lock()
	defer s.execMu.Unlock()
	noWriteDeadline(w) // interactive sessions run as long as the client keeps them open

	// HTTP/1.x: by default the server drains the request body before/during response
	// writes. Exec streams stdin from the remainder of r.Body while writing crun
	// stdout — without full duplex that races and yields http.ErrBodyReadAfterClose.
	if ct == mimeExecStreamV1 {
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			http.Error(w, "exec stream: full duplex not supported: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	fw := &flushWriter{ResponseWriter: w}
	// Do not tie crun to r.Context(): net/http cancels that on assorted connection events
	// (write errors, etc.) while the handler is still running, which surfaces as
	// "context canceled" from exec.CommandContext. Stdin is still r.Body, so closing the
	// client connection stops the byte stream. Use the daemon lifetime ctx for shutdown.
	if err := s.rt.Exec(s.baseCtx, id, body.Argv, stdin, fw, fw, body.TTY, execTTYWinSize(body)); err != nil {
		s.log.Warn("control exec", "id", id, "err", err)
		// Headers are already 200 — still surface the failure on the exec byte stream so
		// the client is not left with a silent empty body (common when crun fails or the
		// binary is missing in the container image, e.g. bash on minimal nginx).
		_, werr := fmt.Fprintf(fw, "\nnyxd: exec: %v\n", err)
		if werr != nil {
			s.log.Warn("control exec error write", "id", id, "err", werr)
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (s *Server) handleContainerStop(w http.ResponseWriter, r *http.Request) {
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	canon, err := s.resolveContainerID(id)
	if err != nil {
		writeResolveError(w, err)
		return
	}
	id = canon
	if err := s.sup.Stop(r.Context(), id); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "not found") {
			http.Error(w, msg, http.StatusNotFound)
			return
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
}

func (s *Server) handleContainerRemove(w http.ResponseWriter, r *http.Request) {
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	canon, err := s.resolveContainerID(id)
	if err != nil {
		// An exited container leaves only its logs: removing it deletes them.
		if errors.Is(err, errNoSuchContainerID) && safeLogContainerID(id) &&
			logs.Remove(s.containerLogDir(), id) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
			return
		}
		writeResolveError(w, err)
		return
	}
	id = canon
	if err := s.sup.Remove(r.Context(), id); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "not found") {
			http.Error(w, msg, http.StatusNotFound)
			return
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	s.removeSecrets(id)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
}

// maxPullBody leaves room for registry tokens, which can be several KiB each.
const maxPullBody = 64 << 10

type pullRequest struct {
	Ref      string `json:"ref"`
	Stream   bool   `json:"stream,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	// RegistryAuth carries the client's logins for registry mirror hosts.
	RegistryAuth image.AuthMap `json:"registry_auth,omitempty"`
}

func (s *Server) handleImagePull(w http.ResponseWriter, r *http.Request) {
	noWriteDeadline(w) // large pulls on slow links outlast WriteTimeout
	if s.store == nil {
		http.Error(w, "image store not configured", http.StatusServiceUnavailable)
		return
	}
	var body pullRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxPullBody)).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Ref) == "" {
		http.Error(w, "missing ref", http.StatusBadRequest)
		return
	}

	if !body.Stream {
		cfg, err := s.store.PullWithProgress(image.WithMirrorAuth(r.Context(), body.RegistryAuth), body.Ref, pullAuthFromPullBody(&body), nil)
		if err != nil {
			s.log.Warn("pull failed", "ref", body.Ref, "err", err)
			http.Error(w, image.HumanizePullError(err), http.StatusBadGateway)
			return
		}
		s.imageEvent(events.ImagePull, body.Ref)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":  true,
			"ref": body.Ref,
			"config": map[string]any{
				"os":           cfg.OS,
				"architecture": cfg.Architecture,
				"entrypoint":   cfg.Config.Entrypoint,
				"cmd":          cfg.Config.Cmd,
				"working_dir":  cfg.Config.WorkingDir,
				"env_len":      len(cfg.Config.Env),
			},
		})
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fl, ok := w.(http.Flusher)
	enc := json.NewEncoder(w)
	emit := func(ev image.PullEvent) {
		if err := enc.Encode(ev); err != nil {
			s.log.Warn("pull stream encode", "err", err)
			return
		}
		if ok {
			fl.Flush()
		}
	}

	cfg, err := s.store.PullWithProgress(image.WithMirrorAuth(r.Context(), body.RegistryAuth), body.Ref, pullAuthFromPullBody(&body), emit)
	if err != nil {
		s.log.Warn("pull stream failed", "ref", body.Ref, "err", err)
		_ = enc.Encode(image.PullEvent{Phase: "error", Message: image.HumanizePullError(err)})
		if ok {
			fl.Flush()
		}
		return
	}

	s.imageEvent(events.ImagePull, body.Ref)
	_ = enc.Encode(image.PullEvent{
		Phase:  "done",
		OK:     true,
		RefOut: body.Ref,
		Config: image.SummaryFromConfig(cfg),
	})
	if ok {
		fl.Flush()
	}
}

type composeProjectRequest struct {
	File          string `json:"file,omitempty"`
	Yaml          string `json:"yaml,omitempty"`
	ContextDir    string `json:"context_dir,omitempty"`
	Project       string `json:"project,omitempty"`
	RemoveVolumes bool   `json:"remove_volumes,omitempty"`
	// Services limits compose start / restart to these services.
	Services []string `json:"services,omitempty"`
	// RegistryAuth is credentials by registry host for the pulls of compose up
	// (nyx fills it from its login files); per-service registry_username wins.
	RegistryAuth image.AuthMap `json:"registry_auth,omitempty"`
	// WaitTimeout bounds the depends_on condition waits of compose up
	// (Go duration, e.g. "2m"); empty means the daemon default (5m).
	WaitTimeout string `json:"wait_timeout,omitempty"`
	// Recreate is compose up's policy for running containers: "" recreates
	// those whose service changed, "force" all of them, "never" none.
	Recreate string `json:"recreate,omitempty"`
}

// loadComposeProject parses the compose document from body (file path or inline yaml)
// and returns the stack, compose directory for volume resolution, and project name.
func (s *Server) loadComposeProject(body composeProjectRequest) (*compose.Stack, string, string, error) {
	filePath := strings.TrimSpace(body.File)
	yamlBody := strings.TrimSpace(body.Yaml)
	if (filePath == "") == (yamlBody == "") {
		return nil, "", "", fmt.Errorf("exactly one of file or yaml is required")
	}
	var (
		st         *compose.Stack
		composeDir string
		err        error
	)
	if filePath != "" {
		abs, errAbs := filepath.Abs(filePath)
		if errAbs != nil {
			return nil, "", "", errAbs
		}
		st, err = compose.ParseFile(abs)
		if err != nil {
			return nil, "", "", err
		}
		composeDir = filepath.Dir(abs)
		if strings.TrimSpace(body.Project) == "" {
			body.Project = compose.ProjectName(st, abs)
		}
	} else {
		composeDir = strings.TrimSpace(body.ContextDir)
		if composeDir == "" {
			return nil, "", "", fmt.Errorf("context_dir is required with yaml body")
		}
		ad, errAbs := filepath.Abs(composeDir)
		if errAbs != nil {
			return nil, "", "", errAbs
		}
		composeDir = ad
		st, err = compose.ParseInterpolated([]byte(yamlBody), composeDir)
		if err != nil {
			return nil, "", "", err
		}
		if strings.TrimSpace(body.Project) == "" {
			body.Project = st.Name
		}
		if strings.TrimSpace(body.Project) == "" {
			body.Project = filepath.Base(composeDir)
		}
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		project = "compose"
	}
	st.SetBuildImages(project)
	st.Name = project
	return st, composeDir, project, nil
}

func (s *Server) handleComposeUp(w http.ResponseWriter, r *http.Request) {
	noWriteDeadline(w) // may pull images first
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	if s.store == nil {
		http.Error(w, "image store not available", http.StatusServiceUnavailable)
		return
	}
	baseCtx := s.baseCtx
	var body composeProjectRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, image.TrimUserMessage(err), http.StatusBadRequest)
		return
	}
	switch body.Recreate {
	case supervisor.RecreateChanged, supervisor.RecreateForce, supervisor.RecreateNever:
	default:
		http.Error(w, fmt.Sprintf("invalid recreate %q (want force or never)", body.Recreate), http.StatusBadRequest)
		return
	}
	var waitTimeout time.Duration
	if v := strings.TrimSpace(body.WaitTimeout); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			http.Error(w, fmt.Sprintf("invalid wait_timeout %q: want a positive duration such as 2m", v), http.StatusBadRequest)
			return
		}
		waitTimeout = d
	}
	st, composeDir, project, err := s.loadComposeProject(body)
	if err != nil {
		http.Error(w, image.HumanizeComposeBuildError(err), http.StatusBadRequest)
		return
	}
	specs, err := compose.BuildContainerSpecs(image.WithMirrorAuth(baseCtx, body.RegistryAuth), st, compose.UpMeta{
		ComposeDir: composeDir,
		Project:    project,
		DataDir:    s.dataDir,
		Auth:       body.RegistryAuth,
		SecretsDir: s.secretsDir,
	}, s.store, s.netDriver, s.dnsMode)
	if err != nil {
		http.Error(w, image.HumanizeComposeBuildError(err), http.StatusBadRequest)
		return
	}
	var warnings []string
	if strings.EqualFold(s.netDriver, "host") || compose.StackUsesHostNetwork(st) {
		warnings = compose.HostNetworkWarnings(st)
		for _, wmsg := range warnings {
			s.log.Warn("compose up: host network", "project", project, "warning", wmsg)
		}
	}
	for _, wmsg := range compose.SecretsWarnings(st) {
		s.log.Warn("compose up: secrets", "project", project, "warning", wmsg)
		warnings = append(warnings, wmsg)
	}
	for _, wmsg := range compose.DependsOnWarnings(st) {
		s.log.Warn("compose up: depends_on", "project", project, "warning", wmsg)
		warnings = append(warnings, wmsg)
	}
	results, err := s.sup.StartComposeUpWith(baseCtx, specs, supervisor.ComposeUpOptions{
		Deps:        compose.DependencyWaits(st, project),
		WaitTimeout: waitTimeout,
		Recreate:    body.Recreate,
	})
	if err != nil {
		s.log.Warn("compose up", "err", err)
		msg := image.TrimUserMessage(err)
		for _, wmsg := range warnings {
			msg += "\nwarning: " + wmsg
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	ids := make([]string, len(specs))
	for i := range specs {
		ids[i] = specs[i].ID
	}
	resp := map[string]any{"ok": true, "ids": ids, "services": results}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleComposeStop(w http.ResponseWriter, r *http.Request) {
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	baseCtx := s.baseCtx
	var body composeProjectRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, image.TrimUserMessage(err), http.StatusBadRequest)
		return
	}
	st, _, project, err := s.loadComposeProject(body)
	if err != nil {
		http.Error(w, image.HumanizeComposeBuildError(err), http.StatusBadRequest)
		return
	}
	ids := compose.ReverseOrderedContainerIDs(st, project)
	for _, id := range ids {
		if err := s.sup.Stop(baseCtx, id); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "not found") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "stopped": ids})
}

func (s *Server) handleComposeDown(w http.ResponseWriter, r *http.Request) {
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	baseCtx := s.baseCtx
	var body composeProjectRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, image.TrimUserMessage(err), http.StatusBadRequest)
		return
	}
	st, _, project, err := s.loadComposeProject(body)
	if err != nil {
		http.Error(w, image.HumanizeComposeBuildError(err), http.StatusBadRequest)
		return
	}
	ids := compose.ReverseOrderedContainerIDs(st, project)
	for _, id := range ids {
		if err := s.sup.Remove(baseCtx, id); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "not found") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		s.removeSecrets(id)
	}
	removedVolDirs := []string(nil)
	if body.RemoveVolumes && len(st.Volumes) > 0 {
		names := make([]string, 0, len(st.Volumes))
		for n := range st.Volumes {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, volName := range names {
			p := compose.NamedVolumeHostPath(s.dataDir, project, volName)
			if s.sup.IsBindSourceInUse(p) {
				s.log.Warn("compose down: volume path still referenced, skipping delete", "path", p)
				continue
			}
			if err := os.RemoveAll(p); err != nil {
				s.log.Warn("compose down: remove volume dir", "path", p, "err", err)
				continue
			}
			removedVolDirs = append(removedVolDirs, p)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"ok": true, "removed": ids}
	if len(removedVolDirs) > 0 {
		out["removed_volume_paths"] = removedVolDirs
	}
	_ = json.NewEncoder(w).Encode(out)
}

type runHealthJSON struct {
	Type        string   `json:"type"`
	Command     []string `json:"command,omitempty"`
	URL         string   `json:"url,omitempty"`
	Address     string   `json:"address,omitempty"`
	Interval    string   `json:"interval,omitempty"`
	Timeout     string   `json:"timeout,omitempty"`
	Retries     int      `json:"retries,omitempty"`
	StartPeriod string   `json:"start_period,omitempty"`
}

type runRequest struct {
	ID       string   `json:"id,omitempty"`
	Image    string   `json:"image"`
	Args     []string `json:"args,omitempty"`
	Env      []string `json:"env,omitempty"`
	Hostname string   `json:"hostname,omitempty"`
	Restart  string   `json:"restart,omitempty"`
	Publish  []string `json:"publish,omitempty"`
	// Stream requests application/x-ndjson: same PullEvent lines as /v1/images/pull when an
	// image pull is required, then a pull "done" summary when a pull occurred, then a
	// terminal {"phase":"run",...} line with container_id.
	Stream bool `json:"stream,omitempty"`
	Ports  []struct {
		HostPort      int    `json:"hostPort"`
		ContainerPort int    `json:"containerPort"`
		Protocol      string `json:"protocol,omitempty"`
	} `json:"ports,omitempty"`
	// Healthcheck optional readiness + ongoing checks (exec/http/tcp).
	Healthcheck *runHealthJSON `json:"healthcheck,omitempty"`
	// Optional registry credentials when this run triggers an image pull.
	RegistryUsername string `json:"registry_username,omitempty"`
	RegistryPassword string `json:"registry_password,omitempty"`
	// RegistryAuth carries the client's logins for registry mirror hosts.
	RegistryAuth image.AuthMap `json:"registry_auth,omitempty"`
	// TTY allocates a PTY for the container init (docker run -t).
	TTY bool `json:"tty,omitempty"`
	// Stdin keeps init stdin open; with application/x-nyxd-run+v1 the body after the
	// JSON header is streamed to stdin (docker run -i).
	Stdin bool `json:"stdin,omitempty"`
	// AutoRemove deletes container logs when the workload exits for good (docker run --rm).
	AutoRemove bool `json:"auto_remove,omitempty"`
	// Volumes are bind mounts, SRC:DST[:ro|rw] with SRC an absolute host path (docker run -v).
	Volumes []string `json:"volumes,omitempty"`
	// Network "host" shares the host's network namespace; "", "bridge" or
	// "default" use the daemon's driver (docker run --network).
	Network string `json:"network,omitempty"`
	Rows    uint16 `json:"rows,omitempty"`
	Cols    uint16 `json:"cols,omitempty"`
	// Resource limits (docker run --memory, --cpus, --pids-limit, ...).
	compose.RunLimits
	// ReadOnly mounts the root filesystem read-only (docker run --read-only).
	ReadOnly bool `json:"read_only,omitempty"`
	// Labels (docker run --label).
	Labels map[string]string `json:"labels,omitempty"`
	// Tmpfs mounts, PATH[:OPTIONS] each (docker run --tmpfs).
	Tmpfs []string `json:"tmpfs,omitempty"`
}

func runTTYWinSize(body runRequest) *runtime.TTYSize {
	if !body.TTY {
		return nil
	}
	if body.Rows == 0 && body.Cols == 0 {
		return nil
	}
	w := &runtime.TTYSize{Rows: 24, Cols: 80}
	if body.Rows > 0 {
		w.Rows = body.Rows
	}
	if body.Cols > 0 {
		w.Cols = body.Cols
	}
	return w
}

func (s *Server) handleContainerRun(w http.ResponseWriter, r *http.Request) {
	noWriteDeadline(w) // may pull the image first; attach sessions are long-lived

	var body runRequest
	var attachStdin io.Reader
	ct := strings.TrimSpace(strings.ToLower(r.Header.Get("Content-Type")))
	attach := ct == mimeRunStreamV1
	if attach {
		br := bufio.NewReader(r.Body)
		hdr, err := readExecJSONLine(br, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(hdr, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Stdin {
			attachStdin = br
		}
	} else if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	imgRef := strings.TrimSpace(body.Image)
	if imgRef == "" {
		http.Error(w, "missing image", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		id = generateContainerID(imgRef)
	} else if !safeLogContainerID(id) {
		// Same charset as log/bundle paths: reject ".." and path separators so a
		// socket client cannot escape baseDir/bundles or netns dirs.
		http.Error(w, "invalid container id: use letters, digits, '-' or '_' only (max 256)", http.StatusBadRequest)
		return
	} else if err := supervisor.CheckContainerID(id); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.sup == nil {
		http.Error(w, "supervisor not available", http.StatusServiceUnavailable)
		return
	}
	if s.store == nil {
		http.Error(w, "image store not available", http.StatusServiceUnavailable)
		return
	}
	policy := parseRestartPolicy(body.Restart)
	if body.AutoRemove && (policy == supervisor.RestartAlways || policy == supervisor.RestartUnlessStopped) {
		http.Error(w, "auto_remove cannot be used with restart always or unless-stopped", http.StatusBadRequest)
		return
	}
	baseCtx := s.baseCtx

	// Attached interactive run: pull without NDJSON (client waits), then stream stdio.
	stream := body.Stream && !attach
	var streamEnc *json.Encoder
	var streamFlush http.Flusher
	streamStarted := false
	writeStream := func(ev image.PullEvent) { // only called when stream is set
		if !streamStarted {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			streamEnc = json.NewEncoder(w)
			if fl, ok := w.(http.Flusher); ok {
				streamFlush = fl
			}
			streamStarted = true
		}
		_ = streamEnc.Encode(ev)
		if streamFlush != nil {
			streamFlush.Flush()
		}
	}
	writeStreamErr := func(msg string) { writeStream(image.PullEvent{Phase: "error", Message: msg}) }

	var portMaps []network.PortMapping
	for _, pub := range body.Publish {
		p, err := network.ParseDockerPublish(pub)
		if err != nil {
			http.Error(w, "publish: "+err.Error(), http.StatusBadRequest)
			return
		}
		portMaps = append(portMaps, p)
	}
	for _, p := range body.Ports {
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		if proto != "tcp" && proto != "udp" {
			http.Error(w, "ports: invalid protocol "+proto, http.StatusBadRequest)
			return
		}
		if p.HostPort < 1 || p.HostPort > 65535 || p.ContainerPort < 1 || p.ContainerPort > 65535 {
			http.Error(w, "ports: invalid port range", http.StatusBadRequest)
			return
		}
		portMaps = append(portMaps, network.PortMapping{
			HostPort:      p.HostPort,
			ContainerPort: p.ContainerPort,
			Protocol:      proto,
		})
	}

	var hostNet bool
	switch strings.ToLower(strings.TrimSpace(body.Network)) {
	case "", "bridge", "default":
	case "host":
		hostNet = true
	default:
		http.Error(w, fmt.Sprintf("network %q: use host, or leave it unset for the default", body.Network), http.StatusBadRequest)
		return
	}
	if hostNet && len(portMaps) > 0 {
		http.Error(w, "published ports cannot be used with network host: the container binds host ports itself", http.StatusBadRequest)
		return
	}
	var mounts []bundle.Mount
	for _, v := range body.Volumes {
		m, err := compose.BindMount(v)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, err := os.Stat(m.Source); err != nil {
			http.Error(w, fmt.Sprintf("volume %q: %s does not exist on the nyxd host", v, m.Source), http.StatusBadRequest)
			return
		}
		mounts = append(mounts, m)
	}
	tmpfs, err := compose.TmpfsMounts(body.Tmpfs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	mounts = append(mounts, tmpfs...)
	resources, err := compose.BundleResourcesFromRun(body.RunLimits)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	m, cfg, paths, err := s.store.ResolvePulledImage(imgRef)
	if err != nil {
		s.log.Info("pulling image for run", "ref", imgRef, "err", err)
		var pullCb func(image.PullEvent)
		if stream {
			pullCb = func(ev image.PullEvent) { writeStream(ev) }
		}
		if _, errP := s.store.PullWithProgress(image.WithMirrorAuth(baseCtx, body.RegistryAuth), imgRef, pullAuthFromRunBody(&body), pullCb); errP != nil {
			s.log.Warn("run: pull failed", "ref", imgRef, "err", errP)
			msg := image.HumanizePullError(errP)
			if stream {
				writeStreamErr(msg)
				return
			}
			http.Error(w, msg, http.StatusBadGateway)
			return
		}
		m, cfg, paths, err = s.store.ResolvePulledImage(imgRef)
		if err != nil {
			s.log.Warn("run: resolve after pull failed", "ref", imgRef, "err", err)
			msg := image.HumanizePullError(err)
			if stream {
				writeStreamErr(msg)
				return
			}
			http.Error(w, msg, http.StatusBadGateway)
			return
		}
		if stream {
			writeStream(image.PullEvent{
				Phase:  "done",
				OK:     true,
				RefOut: imgRef,
				Config: image.SummaryFromConfig(cfg),
			})
		}
	}

	if warning, err := s.store.CheckRunPolicy(imgRef); err != nil {
		if stream {
			writeStreamErr(err.Error())
			return
		}
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	} else if warning != "" {
		s.log.Warn("image policy", "warning", warning)
	}

	spec := supervisor.ContainerSpec{
		ID:             id,
		Image:          imgRef,
		ImageConfig:    cfg,
		ManifestLayers: m.Layers,
		BlobPaths:      paths,
		Env:            body.Env,
		Args:           body.Args,
		Hostname:       body.Hostname,
		RestartPolicy:  policy,
		ReadOnly:       body.ReadOnly,
		Labels:         body.Labels,
		Resources:      resources,
		PortMappings:   portMaps,
		Terminal:       body.TTY,
		StdinOpen:      body.Stdin,
		AutoRemove:     body.AutoRemove,
		ExtraMounts:    mounts,
		HostNetwork:    hostNet,
	}
	if hc, err := parseRunHealthcheck(body.Healthcheck); err != nil {
		http.Error(w, "healthcheck: "+err.Error(), http.StatusBadRequest)
		return
	} else {
		spec.Healthcheck = hc
	}

	// A run stream gets the container's output even without -i/-t: nyx run --rm
	// must not race a separate log stream against the removal of the logs.
	if attach {
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			http.Error(w, "run stream: full duplex not supported: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Nyxd-Container-Id", id)
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		fw := &flushWriter{ResponseWriter: w}
		if err := s.sup.RunAttached(baseCtx, spec, attachStdin, fw, runTTYWinSize(body)); err != nil {
			s.log.Warn("run: attach failed", "id", id, "image", imgRef, "err", err)
			_, _ = fmt.Fprintf(fw, "\nnyxd: run: %v\n", err)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		return
	}

	if err := s.sup.Start(baseCtx, spec); err != nil {
		s.log.Warn("run: start failed", "id", id, "image", imgRef, "err", err)
		msg := image.TrimUserMessage(err)
		if stream {
			writeStreamErr(msg)
			return
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	if stream {
		writeStream(image.PullEvent{Phase: "run", OK: true, ContainerID: id, Ref: imgRef})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    true,
		"id":    id,
		"image": imgRef,
	})
}

func parseRestartPolicy(s string) supervisor.RestartPolicy {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "unless-stopped", "unless_stopped":
		return supervisor.RestartUnlessStopped
	case "always":
		return supervisor.RestartAlways
	case "on-failure", "on_failure":
		return supervisor.RestartOnFailure
	case "", "no", "never":
		return supervisor.RestartNever
	default:
		return supervisor.RestartNever
	}
}

func parseRunHealthcheck(j *runHealthJSON) (*health.Config, error) {
	if j == nil {
		return nil, nil
	}
	typ := health.Type(strings.ToLower(strings.TrimSpace(j.Type)))
	if typ == "" {
		return nil, fmt.Errorf("missing type")
	}
	cfg := &health.Config{
		Type:    typ,
		Command: append([]string(nil), j.Command...),
		URL:     strings.TrimSpace(j.URL),
		Address: strings.TrimSpace(j.Address),
		Retries: j.Retries,
	}
	var err error
	if j.Interval != "" {
		cfg.Interval, err = time.ParseDuration(j.Interval)
		if err != nil {
			return nil, fmt.Errorf("interval: %w", err)
		}
	}
	if j.Timeout != "" {
		cfg.Timeout, err = time.ParseDuration(j.Timeout)
		if err != nil {
			return nil, fmt.Errorf("timeout: %w", err)
		}
	}
	if j.StartPeriod != "" {
		cfg.StartPeriod, err = time.ParseDuration(j.StartPeriod)
		if err != nil {
			return nil, fmt.Errorf("start_period: %w", err)
		}
	}
	switch typ {
	case health.TypeExec:
		if len(cfg.Command) == 0 {
			return nil, fmt.Errorf("exec requires command")
		}
	case health.TypeHTTP:
		if cfg.URL == "" {
			return nil, fmt.Errorf("http requires url")
		}
	case health.TypeTCP:
		if cfg.Address == "" {
			return nil, fmt.Errorf("tcp requires address")
		}
	case health.TypeNone:
		return cfg, nil
	default:
		return nil, fmt.Errorf("unknown type %q", j.Type)
	}
	return cfg, nil
}

func pullAuthFromPullBody(b *pullRequest) *image.RegistryAuth {
	if strings.TrimSpace(b.Username) == "" {
		return nil
	}
	return &image.RegistryAuth{Username: strings.TrimSpace(b.Username), Password: b.Password}
}

func pullAuthFromRunBody(b *runRequest) *image.RegistryAuth {
	if strings.TrimSpace(b.RegistryUsername) == "" {
		return nil
	}
	return &image.RegistryAuth{Username: strings.TrimSpace(b.RegistryUsername), Password: b.RegistryPassword}
}

func generateContainerID(image string) string {
	var b strings.Builder
	for _, r := range image {
		switch r {
		case '/', ':', '@', '.':
			b.WriteByte('-')
		default:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				b.WriteRune(r)
			} else {
				b.WriteByte('-')
			}
		}
	}
	base := strings.Trim(b.String(), "-")
	if len(base) > 48 {
		base = base[:48]
	}
	if base == "" {
		base = "c"
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UnixNano()%1e9)
}
