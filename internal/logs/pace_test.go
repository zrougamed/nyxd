package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// simulate runs a pacer on a pipe that a container fills at rate bytes per
// second, in writes of chunk bytes, for one second. It returns the reads
// after the first 100 ms, the bytes that got through, and how long the container waited for a full pipe.
func simulate(size, chunk int, rate float64) (reads, bytes int, blocked time.Duration) {
	const step = 5 * time.Microsecond
	const readCost = 20 * time.Microsecond
	begin := time.Unix(1000, 0)
	p := newPacer(size)
	p.read(begin, 0)
	next := begin // when the pacer reads
	pending, inPipe := 0.0, 0
	for now := begin; now.Before(begin.Add(time.Second)); now = now.Add(step) {
		// What is not written yet waits in the container, one chunk at most.
		pending = min(pending+rate*step.Seconds(), float64(chunk))
		if pending >= float64(chunk) {
			if inPipe+chunk <= size {
				inPipe += chunk
				pending = 0
			} else {
				blocked += step
			}
		}
		if now.Before(next) || inPipe == 0 {
			continue
		}
		p.read(now, inPipe)
		bytes += inPipe
		inPipe = 0
		if now.Sub(begin) > 100*time.Millisecond {
			reads++
		}
		next = now.Add(max(readCost, p.delay(now)))
	}
	return reads, bytes, blocked
}

func TestPacerFollowsOutput(t *testing.T) {
	const mb = 1e6
	for _, tc := range []struct {
		name        string
		size, chunk int
		rate        float64
		maxReads    int
	}{
		{"web server log", 64 << 10, 100, 1.6 * mb, 200},
		{"busy web server log", 64 << 10, 100, 5 * mb, 400},
		{"10 MB/s", 64 << 10, 4096, 10 * mb, 700},
		{"30 MB/s in small writes", 64 << 10, 1000, 30 * mb, 1e6},
		{"100 MB/s", 64 << 10, 4096, 100 * mb, 1e6},
		{"100 MB/s in large writes", 64 << 10, 32 << 10, 100 * mb, 1e6},
		{"one-page pipe", 4096, 100, 1 * mb, 1e6},
		{"one-page pipe, 10 MB/s", 4096, 100, 10 * mb, 1e6},
	} {
		reads, bytes, blocked := simulate(tc.size, tc.chunk, tc.rate)
		t.Logf("%s: %d reads, %.1f MB, blocked %s", tc.name, reads, float64(bytes)/mb, blocked)
		if float64(bytes) < 0.9*tc.rate {
			t.Errorf("%s: %.1f MB in 1 s, want %.1f", tc.name, float64(bytes)/mb, tc.rate/mb)
		}
		if blocked > 50*time.Millisecond {
			t.Errorf("%s: the container waited %s of 1 s", tc.name, blocked)
		}
		if reads > tc.maxReads {
			t.Errorf("%s: %d reads in 0.9 s, want at most %d", tc.name, reads, tc.maxReads)
		}
	}
}

func TestPacerReadsQuietOutputAtOnce(t *testing.T) {
	now := time.Unix(1000, 0)
	p := newPacer(defaultPipeSize)
	read := func(count int, gap time.Duration) {
		for range count {
			now = now.Add(gap)
			p.read(now, 100)
		}
	}
	read(100, 30*time.Millisecond) // a line now and then
	if d := p.delay(now); d != 0 {
		t.Errorf("waits %s between single lines", d)
	}
	read(20, 100*time.Microsecond) // a short burst
	if d := p.delay(now); d != 0 {
		t.Errorf("waits %s after a short burst", d)
	}
	read(1000, time.Millisecond)
	if d := p.delay(now); d != maxPause {
		t.Errorf("waits %s while the stream is busy, want %s", d, maxPause)
	}
	read(1, time.Second)
	if d := p.delay(now); d != 0 {
		t.Errorf("waits %s after a quiet second", d)
	}
}

func TestPacerStopsWaitingWithContext(t *testing.T) {
	p := &pacer{size: 1, pause: time.Minute, last: time.Now()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	begin := time.Now()
	p.wait(ctx)
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("waited %s with a cancelled context", took)
	}
}

func TestPipeSize(t *testing.T) {
	if n := pipeSize(strings.NewReader("x")); n != defaultPipeSize {
		t.Errorf("not a pipe: %d, want %d", n, defaultPipeSize)
	}
	f, err := os.Create(t.TempDir() + "/f")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if n := pipeSize(f); n != defaultPipeSize {
		t.Errorf("regular file: %d, want %d", n, defaultPipeSize)
	}
}

// numbered returns count numbered lines, each of them different.
func numbered(count int) []byte {
	var b bytes.Buffer
	for i := range count {
		fmt.Fprintf(&b, "%08d 10.88.0.1 \"GET / HTTP/1.1\" 200 896 \"-\" \"é\"\n", i)
	}
	return b.Bytes()
}

// stream copies in through a pipe into a new container log, calling write to
// fill the pipe, and returns the entries and how long it took.
func stream(t *testing.T, pr *os.File, in []byte, write func()) ([]Entry, time.Duration) {
	t.Helper()
	c, err := NewCollector(t.TempDir(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	c.SetRotation(0, 1)
	begin := time.Now()
	go write()
	c.Stream(context.Background(), "c", "stdout", pr)
	took := time.Since(begin)
	data, err := os.ReadFile(c.Path("c"))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]Entry, 0, bytes.Count(in, []byte("\n")))
	for line := range bytes.Lines(data) {
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("entry %d: %v", len(got), err)
		}
		got = append(got, e)
	}
	return got, took
}

func checkLines(t *testing.T, got []Entry, in []byte) {
	t.Helper()
	want := strings.Split(strings.TrimSuffix(string(in), "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("%d entries, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i].Log != want[i] {
			t.Fatalf("entry %d = %q, want %q", i, got[i].Log, want[i])
		}
		if i > 0 && got[i].Time.Before(got[i-1].Time) {
			t.Fatalf("entry %d is older than the one before", i)
		}
	}
}

// A container that writes as fast as it can is not slowed down by the pauses.
func TestStreamKeepsUpWithFastOutput(t *testing.T) {
	in := numbered(100_000)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	got, took := stream(t, pr, in, func() {
		defer pw.Close()
		_, _ = io.Copy(pw, bytes.NewReader(in))
	})
	checkLines(t, got, in)
	if took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	t.Logf("%d bytes in %s", len(in), took)
}

// Lines written one at a time arrive complete and in order.
func TestStreamSustainedLines(t *testing.T) {
	in := numbered(3000)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	got, _ := stream(t, pr, in, func() {
		defer pw.Close()
		for line := range bytes.Lines(in) {
			_, _ = pw.Write(line)
			time.Sleep(50 * time.Microsecond)
		}
	})
	checkLines(t, got, in)
}

// Rotation keeps the size limit when many lines are written together.
func TestRotationWithinOneWrite(t *testing.T) {
	const limit = 2000
	dir := t.TempDir()
	c, err := NewCollector(dir, quiet)
	if err != nil {
		t.Fatal(err)
	}
	c.SetRotation(limit, 1000)
	in := numbered(500)
	c.Stream(context.Background(), "r", "stdout", bytes.NewReader(in))
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		st, err := f.Info()
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > limit {
			t.Errorf("%s has %d bytes, limit %d", f.Name(), st.Size(), limit)
		}
	}
	if len(files) < 10 {
		t.Errorf("%d files: not rotated", len(files))
	}
	got, err := c.Tail("r", 501)
	if err != nil {
		t.Fatal(err)
	}
	checkLines(t, got, in)
}
