package logs

import (
	"io"
	"syscall"

	"golang.org/x/sys/unix"
)

// kernelPipeSize returns 0 when r is not a pipe.
func kernelPipeSize(r io.Reader) int {
	sc, ok := r.(syscall.Conn)
	if !ok {
		return 0
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return 0
	}
	size := 0
	_ = rc.Control(func(fd uintptr) {
		if n, err := unix.FcntlInt(fd, unix.F_GETPIPE_SZ, 0); err == nil {
			size = n
		}
	})
	return size
}
