// Package server implements the Kubernetes Container Runtime Interface
// (runtime.v1) on top of nyxd's control API.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cri "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/zrougamed/nyxd/cri/internal/nyxd"
)

// maxMessage is the message size the kubelet's own client uses.
const maxMessage = 16 << 20

// Daemon is what the server needs from nyxd.
type Daemon interface {
	Info(ctx context.Context) (nyxd.Info, error)
	Images(ctx context.Context) ([]nyxd.Image, error)
	ImageID(ctx context.Context, ref string) (string, error)
	Pull(ctx context.Context, ref, username, password string) error
	RemoveImage(ctx context.Context, ref string) error
	ImageBytes(ctx context.Context) (uint64, error)
}

// Server answers CRI calls. Calls it does not implement return
// codes.Unimplemented.
type Server struct {
	cri.UnimplementedRuntimeServiceServer
	cri.UnimplementedImageServiceServer

	daemon Daemon
	log    *slog.Logger
	now    func() time.Time

	fsBusy   chan struct{} // held while measuring
	fsMu     sync.Mutex    // guards the fields below; never held across a call
	fsUsage  *cri.FilesystemUsage
	fsChange int // counts pulls and removals, to drop measurements they outdate
}

// New returns a Server for daemon.
func New(daemon Daemon, log *slog.Logger) *Server {
	return &Server{daemon: daemon, log: log, now: time.Now, fsBusy: make(chan struct{}, 1)}
}

// GRPC returns a gRPC server with both CRI services registered.
func (s *Server) GRPC() *grpc.Server {
	g := grpc.NewServer(grpc.MaxRecvMsgSize(maxMessage), grpc.MaxSendMsgSize(maxMessage),
		grpc.UnaryInterceptor(s.logCall))
	cri.RegisterRuntimeServiceServer(g, s)
	cri.RegisterImageServiceServer(g, s)
	return g
}

// logCall logs the method and result only: requests carry registry
// credentials.
func (s *Server) logCall(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	start := time.Now()
	resp, err := next(ctx, req)
	level := slog.LevelDebug
	if err != nil && status.Code(err) != codes.Unimplemented {
		level = slog.LevelWarn
	}
	s.log.Log(ctx, level, "cri call", "method", info.FullMethod, "took", time.Since(start), "err", err)
	return resp, err
}

// Version identifies the runtime.
func (s *Server) Version(ctx context.Context, _ *cri.VersionRequest) (*cri.VersionResponse, error) {
	info, err := s.daemon.Info(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	// 0.1.0 is the kubelet's own API version, the one value it accepts.
	return &cri.VersionResponse{Version: "0.1.0", RuntimeName: "nyxd",
		RuntimeVersion: info.ServerVersion, RuntimeApiVersion: "v1"}, nil
}

// Status reports whether the node can run pods. An unreachable daemon is a
// condition, not an error.
func (s *Server) Status(ctx context.Context, _ *cri.StatusRequest) (*cri.StatusResponse, error) {
	ready := &cri.RuntimeCondition{Type: cri.RuntimeReady, Status: true}
	info, err := s.daemon.Info(ctx)
	switch {
	case err != nil:
		ready.Status, ready.Reason, ready.Message = false, "NyxdUnreachable", err.Error()
	case info.Mode == "rootless":
		ready.Status, ready.Reason, ready.Message = false, "NyxdRootless", "nyxd runs rootless; the kubelet needs a rootful daemon"
	case !info.CgroupV2:
		ready.Status, ready.Reason, ready.Message = false, "CgroupV2Missing", "nyxd needs the unified cgroup v2 hierarchy"
	}
	return &cri.StatusResponse{Status: &cri.RuntimeStatus{Conditions: []*cri.RuntimeCondition{
		ready,
		// Keeps the node NotReady, so nothing is scheduled on it.
		{Type: cri.NetworkReady, Reason: "PodSandboxesUnsupported", Message: "nyxd-cri does not implement pod sandboxes"},
	}}}, nil
}

// toStatus maps a daemon error to a gRPC status.
func toStatus(err error) error {
	var de *nyxd.Error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	case !errors.As(err, &de):
		return status.Error(codes.Unavailable, err.Error())
	case de.Code == http.StatusNotFound:
		return status.Error(codes.NotFound, de.Message)
	case de.Code == http.StatusBadRequest:
		return status.Error(codes.InvalidArgument, de.Message)
	}
	return status.Error(codes.Unknown, de.Message)
}
