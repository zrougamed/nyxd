// Command nyxd-cri serves the Kubernetes Container Runtime Interface on a Unix
// socket and carries it out through nyxd's control API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zrougamed/nyxd/cri/internal/nyxd"
	"github.com/zrougamed/nyxd/cri/internal/server"
)

var version = "dev"

// stopTimeout bounds how long running calls may finish after a signal.
const stopTimeout = 10 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "nyxd-cri:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	fl := flag.NewFlagSet("nyxd-cri", flag.ContinueOnError)
	fl.SetOutput(stderr)
	listen := fl.String("listen", "/run/nyxd/cri.sock", "Unix socket to serve the CRI on")
	daemon := fl.String("nyxd", "/run/nyxd/nyxd.sock", "nyxd control socket")
	debug := fl.Bool("debug", false, "log every call")
	showVersion := fl.Bool("version", false, "print the version and exit")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fl.Arg(0))
	}
	if *showVersion {
		_, err := fmt.Fprintln(stderr, version)
		return err
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	l, err := listenUnix(*listen)
	if err != nil {
		return err
	}
	g := server.New(nyxd.New(*daemon), log).GRPC()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
			return
		}
		t := time.AfterFunc(stopTimeout, g.Stop)
		defer t.Stop()
		g.GracefulStop()
	}()
	log.Info("serving CRI", "socket", *listen, "nyxd", *daemon, "version", version)
	return g.Serve(l)
}

// listenUnix listens on path for the owner only: the socket gives control of
// the node's containers. A socket left by a dead process is replaced; one in
// use, or any other file, is not.
func listenUnix(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			_ = c.Close()
			return nil, fmt.Errorf("%s is in use by another process", path)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("check existing socket: %w", err)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.Listen("unix", path)
}
