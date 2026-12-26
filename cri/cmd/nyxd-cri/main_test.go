package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	cri "k8s.io/cri-api/pkg/apis/runtime/v1"
)

func TestRunServesUntilCancelled(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "cri.sock")
	// A socket file nobody listens on is replaced.
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-listen", sock, "-nyxd", filepath.Join(dir, "none"), "-debug"}, &bytes.Buffer{})
	}()
	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cctx, ccancel := context.WithTimeout(ctx, 10*time.Second)
	defer ccancel()
	st, err := cri.NewRuntimeServiceClient(conn).Status(cctx, &cri.StatusRequest{}, grpc.WaitForReady(true))
	if err != nil || st.Status.Conditions[0].Reason != "NyxdUnreachable" {
		t.Fatalf("status: %v %v", st, err)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode: %v %v", fi, err)
	}
	if err := run(ctx, []string{"-listen", sock}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("second server: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(stopTimeout):
		t.Fatal("did not stop")
	}
}

func TestRunRefuses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for want, args := range map[string][]string{
		"not a socket":        {"-listen", file},
		"unexpected argument": {"serve"},
		"not defined":         {"-nope"},
		"no such file":        {"-listen", filepath.Join(file+"-dir", "s")},
	} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if b, _ := os.ReadFile(file); string(b) != "keep" {
		t.Error("file was replaced")
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"-version"}, &out); err != nil || out.String() != "dev\n" {
		t.Errorf("version: %q %v", out.String(), err)
	}
}
