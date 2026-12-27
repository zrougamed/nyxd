package logs

import (
	"context"
	"io"
	"time"
)

const (
	// maxPause is the longest time a busy stream is left unread.
	maxPause = 10 * time.Millisecond
	minPause = time.Millisecond
	// busyReads is how many reads in a row, none of them more than rateWindow
	// after the one before, make a stream busy.
	busyReads = 32
	// rateWindow is how long the output is measured to choose the pause.
	rateWindow = 2 * maxPause
	// defaultPipeSize is the size of a new pipe on Linux.
	defaultPipeSize = 64 * 1024
)

// pacer spaces out the reads of a busy stream. Every read wakes nyxd, and each
// wake-up takes the CPU from the container that is writing: a web server under
// load would lose it for every request it logs. Output that is not sustained is
// read at once.
//
// A container that writes to a full pipe has to wait for nyxd. The pause is
// therefore the time in which the output fills 3/8 of the pipe, and output
// that would do so within minPause is read without one.
type pacer struct {
	size  int // of the pipe
	pause time.Duration
	last  time.Time // of the last read
	busy  int       // reads in a row that came close together
	start time.Time // of the current rateWindow
	bytes int       // read since start
}

func newPacer(size int) *pacer { return &pacer{size: size} }

// delay is how long to wait at now before the next read.
func (p *pacer) delay(now time.Time) time.Duration {
	return max(p.pause-now.Sub(p.last), 0)
}

// wait returns when the stream should be read next, or when ctx is done.
func (p *pacer) wait(ctx context.Context) {
	if p.pause == 0 {
		return
	}
	d := p.delay(time.Now())
	if d == 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// read records a read of n bytes that returned at now.
func (p *pacer) read(now time.Time, n int) {
	gap := now.Sub(p.last)
	p.last = now
	if gap > rateWindow {
		p.busy, p.pause, p.start, p.bytes = 0, 0, now, 0
		return
	}
	p.busy++
	p.bytes += n
	if p.pause > 0 && n >= p.size*7/16 {
		// Full, as far as can be told (its pages can be half empty): the
		// container may have been waiting, so its rate is not known. Measure
		// it without a pause.
		p.pause, p.start, p.bytes = 0, now, 0
		return
	}
	elapsed := now.Sub(p.start)
	if elapsed < rateWindow || p.busy < busyReads {
		return
	}
	p.pause = min(elapsed*time.Duration(p.size*3/8)/time.Duration(max(p.bytes, 1)), maxPause)
	if p.pause < minPause {
		p.pause = 0
	}
	p.start, p.bytes = now, 0
}

// pipeSize is the number of bytes the pipe r holds. It can be a single page:
// the kernel gives users with many pipes smaller ones.
func pipeSize(r io.Reader) int {
	if n := kernelPipeSize(r); n > 0 {
		return min(n, maxLine)
	}
	return defaultPipeSize
}
