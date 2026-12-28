//go:build linux

package native

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/zrougamed/nyxd/internal/network"
	"golang.org/x/sys/unix"
)

const hostLAN, peerLAN = "192.0.2.1", "192.0.2.2"

func lanPeer(t *testing.T) string {
	t.Helper()
	ns := newNetNS(t)
	if err := createVethPair("lan0", "lan1", quiet); err != nil {
		t.Fatal(err)
	}
	_, sn, _ := net.ParseCIDR("192.0.2.0/24")
	fd, _ := unixSocket()
	defer unix.Close(fd)
	if err := addAddr(fd, "lan0", net.ParseIP(hostLAN), sn); err != nil {
		t.Fatal(err)
	}
	if err := linkSetUp(fd, "lan0"); err != nil {
		t.Fatal(err)
	}
	if err := moveVethToNetNS("lan1", ns, peerLAN, hostLAN, "192.0.2.0/24", quiet); err != nil {
		t.Fatal(err)
	}
	if err := setLoUp(ns); err != nil {
		t.Fatal(err)
	}
	return ns
}

func serve(t *testing.T, ns, addr, banner string) {
	t.Helper()
	var ln net.Listener
	f := func() (err error) { ln, err = net.Listen("tcp4", addr); return }
	var err error
	if ns == "" {
		err = f()
	} else {
		err = inNetNS(ns, f)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fmt.Fprint(c, banner)
			c.Close()
		}
	}()
}

func dial(ns, addr string) string {
	res := ""
	f := func() error {
		c, err := net.DialTimeout("tcp4", addr, 2*time.Second)
		if err != nil {
			res = "ERR"
			return nil
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 64)
		n, _ := c.Read(b)
		res = string(b[:n])
		return nil
	}
	if ns == "" {
		_ = f()
	} else if err := inNetNS(ns, f); err != nil {
		return "NSERR"
	}
	return res
}

func setup(t *testing.T) *Manager {
	m := NewManager(quiet)
	if err := m.EnsureNetwork(); err != nil {
		t.Fatal(err)
	}
	return m
}

func eq(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %q, want %q", label, got, want)
	}
}

// Published DNAT is constrained to the host's own addresses: traffic merely
// passing through the host toward port N elsewhere is not hijacked.
func TestHardeningDNATNotHijacked(t *testing.T) {
	if !inNS(t) {
		return
	}
	peer := lanPeer(t)
	m := setup(t)
	web, other := newNetNS(t), newNetNS(t)
	serve(t, peer, peerLAN+":443", "REAL-REMOTE")
	if _, err := m.Setup(context.Background(), "other", other, nil, nil); err != nil {
		t.Fatal(err)
	}
	pm, _ := network.ParseDockerPublish("443:443")
	if _, err := m.Setup(context.Background(), "web", web, []network.PortMapping{pm}, nil); err != nil {
		t.Fatal(err)
	}
	serve(t, web, ":443", "CONTAINER-WEB")
	eq(t, "host->remote:443 (not local)", dial("", peerLAN+":443"), "REAL-REMOTE")
	eq(t, "other container->remote:443 (transit)", dial(other, peerLAN+":443"), "REAL-REMOTE")
	// Published port still works from the host and from the LAN.
	eq(t, "host->127.0.0.1:443 (published)", dial("", "127.0.0.1:443"), "CONTAINER-WEB")
	eq(t, "LAN->host:443 (published)", dial(peer, hostLAN+":443"), "CONTAINER-WEB")
}

// A loopback bind is reachable from the host only, not from the LAN.
func TestHardeningLoopbackBind(t *testing.T) {
	if !inNS(t) {
		return
	}
	peer := lanPeer(t)
	m := setup(t)
	db := newNetNS(t)
	pm, err := network.ParseDockerPublish("127.0.0.1:15432:5432")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Setup(context.Background(), "db", db, []network.PortMapping{pm}, nil); err != nil {
		t.Fatal(err)
	}
	serve(t, db, ":5432", "DB")
	eq(t, "host->127.0.0.1:15432", dial("", "127.0.0.1:15432"), "DB")
	eq(t, "LAN->host:15432 (loopback bind)", dial(peer, hostLAN+":15432"), "ERR")
}

// Unpublished container ports are not reachable from an off-bridge host.
func TestHardeningNoUnpublishedFromLAN(t *testing.T) {
	if !inNS(t) {
		return
	}
	peer := lanPeer(t)
	m := setup(t)
	db := newNetNS(t)
	ip, err := m.Setup(context.Background(), "db", db, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, db, ":5432", "DB")
	eq(t, "LAN->container:5432 (unpublished)", dial(peer, ip+":5432"), "ERR")
	// The host itself still reaches the container directly (healthchecks, DNS).
	eq(t, "host->container:5432", dial("", ip+":5432"), "DB")
}

func csum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

func udpFrame(dstMAC, srcMAC net.HardwareAddr, src, dst string, sp, dp uint16, data string) []byte {
	f := append(append(append([]byte{}, dstMAC...), srcMAC...), 8, 0)
	ip := make([]byte, 20)
	ip[0], ip[8], ip[9] = 0x45, 64, 17
	binary.BigEndian.PutUint16(ip[2:], uint16(28+len(data)))
	copy(ip[12:], net.ParseIP(src).To4())
	copy(ip[16:], net.ParseIP(dst).To4())
	binary.BigEndian.PutUint16(ip[10:], csum(ip))
	u := make([]byte, 8)
	binary.BigEndian.PutUint16(u, sp)
	binary.BigEndian.PutUint16(u[2:], dp)
	binary.BigEndian.PutUint16(u[4:], uint16(8+len(data)))
	return append(append(append(f, ip...), u...), data...)
}

func rawSend(t *testing.T, ns, src, dst string, dp uint16, data string) (reply string) {
	br, _ := net.InterfaceByName(BridgeName)
	err := inNetNS(ns, func() error {
		ifc, err := net.InterfaceByName("eth0")
		if err != nil {
			return err
		}
		const all = 0x0300
		fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, all)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		sa := &unix.SockaddrLinklayer{Protocol: all, Ifindex: ifc.Index}
		if err := unix.Bind(fd, sa); err != nil {
			return err
		}
		tv := unix.Timeval{Usec: 300000}
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
		if err := unix.Sendto(fd, udpFrame(br.HardwareAddr, ifc.HardwareAddr, src, dst, 4444, dp, data), 0, sa); err != nil {
			return err
		}
		end := time.Now().Add(1 * time.Second)
		b := make([]byte, 2000)
		for time.Now().Before(end) {
			n, _, err := unix.Recvfrom(fd, b, 0)
			if err == nil && n > 42 && b[23] == 17 && binary.BigEndian.Uint16(b[34:]) == dp {
				reply = string(b[42:n])
				return nil
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func udpEcho(t *testing.T, ns, addr string, got chan string) {
	var pc net.PacketConn
	f := func() (err error) { pc, err = net.ListenPacket("udp4", addr); return }
	var err error
	if ns == "" {
		err = f()
	} else {
		err = inNetNS(ns, f)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 1500)
		for {
			n, a, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			got <- string(b[:n])
			pc.WriteTo([]byte("ok"), a)
		}
	}()
}

func recv(c chan string) string {
	select {
	case s := <-c:
		return s
	case <-time.After(1 * time.Second):
		return ""
	}
}

// A container cannot reach a host service bound to loopback, even with a
// hand-crafted packet (CAP_NET_RAW).
func TestHardeningNoHostLoopback(t *testing.T) {
	if !inNS(t) {
		return
	}
	m := setup(t)
	c := newNetNS(t)
	ip, err := m.Setup(context.Background(), "c", c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	udpEcho(t, "", "127.0.0.1:9998", got)
	rawSend(t, c, ip, "127.0.0.1", 9998, "hi")
	eq(t, "host loopback service reached from container", recv(got), "")
}

// A container cannot forge another source address to escape the internal
// network egress filter.
func TestHardeningInternalNoSpoof(t *testing.T) {
	if !inNS(t) {
		return
	}
	peer := lanPeer(t)
	m := setup(t)
	c := newNetNS(t)
	ip, err := m.Setup(context.Background(), "c", c, nil, &network.SetupOptions{Internal: true})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	udpEcho(t, peer, peerLAN+":9997", got)
	rawSend(t, c, ip, peerLAN, 9997, "own")
	eq(t, "internal egress with own source", recv(got), "")
	rawSend(t, c, "10.87.77.77", peerLAN, 9997, "spoof")
	eq(t, "internal egress with spoofed source", recv(got), "")

}
