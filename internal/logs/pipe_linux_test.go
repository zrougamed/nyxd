package logs

import (
	"bytes"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The kernel gives users with many open pipes pipes of one page.
func TestStreamKeepsUpWithSmallPipe(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	page := os.Getpagesize()
	if _, err := unix.FcntlInt(pw.Fd(), unix.F_SETPIPE_SZ, page); err != nil {
		t.Fatal(err)
	}
	if n := pipeSize(pr); n != page {
		t.Fatalf("pipe size %d, want %d", n, page)
	}
	in := numbered(50_000)
	got, took := stream(t, pr, in, func() {
		defer pw.Close()
		_, _ = io.Copy(pw, bytes.NewReader(in))
	})
	checkLines(t, got, in)
	// One page per maxPause would take more than 7 s.
	if took > 4*time.Second {
		t.Errorf("took %s", took)
	}
	t.Logf("%d bytes in %s", len(in), took)
}
