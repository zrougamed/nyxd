//go:build linux

// Command load sends HTTP GET requests over keep-alive connections, at a fixed
// total rate or, with rate 0, as fast as the server answers:
//
//	load ADDR RATE CONNECTIONS WARMUP-SECONDS SECONDS CPU[,CPU...]
//
// It runs one busy-polling thread on each of the CPUs, so its own wake-ups do
// not count as latency. At a fixed rate, latency counts from the time a request
// was due, not from when it was sent: a stall of the server counts for every
// request it delays (no coordinated omission).
package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type conn struct {
	fd   int
	next time.Duration // scheduled time of the next request
	sent time.Duration // scheduled time of the one in flight
	busy bool
	got  int
}

func main() {
	a := os.Args
	if len(a) != 7 {
		fmt.Fprintln(os.Stderr, "usage: load ADDR RATE CONNECTIONS WARMUP-SECONDS SECONDS CPU[,CPU...]")
		os.Exit(2)
	}
	addr, err := net.ResolveTCPAddr("tcp4", a[1])
	must(err)
	rate, _ := strconv.Atoi(a[2])
	conns, _ := strconv.Atoi(a[3])
	warm, _ := strconv.ParseFloat(a[4], 64)
	secs, _ := strconv.ParseFloat(a[5], 64)
	cpus := strings.Split(a[6], ",")
	debug.SetGCPercent(-1)
	req := []byte("GET / HTTP/1.1\r\nHost: b\r\n\r\n")
	c, err := net.DialTCP("tcp4", nil, addr)
	must(err)
	c.Write(req)
	buf := make([]byte, 1<<16)
	n, size := 0, 0
	for size == 0 || n < size {
		k, err := c.Read(buf[n:])
		must(err)
		n += k
		if i := bytes.Index(buf[:n], []byte("\r\n\r\n")); i > 0 {
			h := strings.ToLower(string(buf[:i]))
			l := strings.Index(h, "content-length: ")
			v, _ := strconv.Atoi(strings.Fields(h[l+16:])[0])
			size = i + 4 + v
		}
	}
	if !bytes.HasPrefix(buf, []byte("HTTP/1.1 200")) {
		panic("not 200")
	}
	c.Close()
	wt, end := time.Duration(warm*1e9), time.Duration((warm+secs)*1e9)
	var mu sync.Mutex
	var all []float64
	reconns := 0
	var wg sync.WaitGroup
	start := time.Now()
	per := conns / len(cpus)
	for t, cs := range cpus {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			cpu, _ := strconv.Atoi(cs)
			mask := uint64(1) << cpu
			if _, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, 8, uintptr(unsafe.Pointer(&mask))); e != 0 {
				panic(e)
			}
			ep, err := syscall.EpollCreate1(0)
			must(err)
			gap := time.Duration(0)
			if rate > 0 {
				gap = time.Duration(float64(conns) / float64(rate) * 1e9)
			}
			dial := func(i int) int {
				fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
				must(err)
				sa := &syscall.SockaddrInet4{Port: addr.Port}
				copy(sa.Addr[:], addr.IP.To4())
				must(syscall.Connect(fd, sa))
				syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1)
				must(syscall.SetNonblock(fd, true))
				must(syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(i)}))
				return fd
			}
			cn := make([]conn, per)
			for i := range cn {
				fd := dial(i)
				cn[i] = conn{fd: fd, next: time.Since(start) + gap*time.Duration(i*len(cpus)+t)/time.Duration(conns)}
			}
			lat, reconn := make([]float64, 0, 1<<20), 0
			b := make([]byte, 1<<16)
			evs := make([]syscall.EpollEvent, 64)
			for {
				now := time.Since(start)
				if now > end {
					break
				}
				for i := range cn {
					k := &cn[i]
					if !k.busy && now >= k.next {
						if gap == 0 {
							k.next = now
						}
						k.sent, k.busy, k.got = k.next, true, 0
						k.next += gap
						if _, err := syscall.Write(k.fd, req); err != nil {
							panic(err)
						}
					}
				}
				ne, _ := syscall.EpollWait(ep, evs, 0)
				for _, e := range evs[:max(ne, 0)] {
					k := &cn[e.Fd]
					r, err := syscall.Read(k.fd, b)
					if err == syscall.EAGAIN {
						continue
					}
					// nginx closes a connection after 1000 requests; its last response has
					// "Connection: close", which is 5 bytes shorter than "keep-alive".
					closed := err != nil || r == 0
					if closed {
						syscall.Close(k.fd)
						k.fd = dial(int(e.Fd))
						reconn++
						if k.busy && k.got == 0 { // sent while nginx was closing: send again
							if _, err := syscall.Write(k.fd, req); err != nil {
								panic(err)
							}
							continue
						}
						if !k.busy {
							continue
						}
						if k.got != size-5 {
							panic(fmt.Sprint("cut response ", k.got))
						}
					}
					if k.got += max(r, 0); k.got >= size || closed {
						k.busy = false
						if k.sent > wt {
							lat = append(lat, float64(time.Since(start)-k.sent)/1e6)
						}
					}
				}
			}
			// Requests still waiting are the slowest ones: count them too.
			for i := range cn {
				if k := &cn[i]; k.busy && k.sent > wt {
					lat = append(lat, float64(time.Since(start)-k.sent)/1e6)
				}
			}
			mu.Lock()
			reconns += reconn
			all = append(all, lat...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Float64s(all)
	q := func(p float64) float64 { return all[int(p*float64(len(all)-1))] }
	fmt.Printf("rps=%.0f p50=%.3f p90=%.3f p99=%.3f p999=%.3f max=%.2f reconnects=%d\n", float64(len(all))/secs, q(.5), q(.9), q(.99), q(.999), q(1), reconns)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
