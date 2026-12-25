//go:build unix

package build

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A build context can hold FIFOs: neither the Dockerfile nor an ADD source
// may be opened as one, which would block the build forever.
func TestBuildDoesNotOpenFIFOs(t *testing.T) {
	ctx := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(ctx, "Dockerfile"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if isArchive(filepath.Join(ctx, "Dockerfile")) {
			t.Error("a FIFO is an archive")
		}
		if _, err := (&Builder{}).Build(context.Background(), Options{ContextDir: ctx, Out: discard{}}); err == nil {
			t.Error("a FIFO is a Dockerfile")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
