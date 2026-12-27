//go:build !linux

package logs

import "io"

func kernelPipeSize(io.Reader) int { return 0 }
