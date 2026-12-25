//go:build unix

package rootfs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// An image can carry a FIFO as /etc/passwd: resolving its user must not
// wait forever for a writer.
func TestResolveUserFIFO(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "etc", "passwd"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ResolveUser(root, "app")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a user was found in a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ResolveUser blocks on a FIFO")
	}
}
