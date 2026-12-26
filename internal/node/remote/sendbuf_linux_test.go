package remote

import (
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestBulkWaitsOutsideTheKernel: with the network full, a bulk transfer's
// next bytes wait in HTTP/2, where a small call can pass them.
func TestBulkWaitsOutsideTheKernel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	peer, err := ln.Accept() // never reads
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()

	newOpaqueConn(tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13}))
	_ = raw.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, linkUnsent)
	for err == nil {
		_, err = raw.Write(buf)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}

	sc, err := raw.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var unsent int
	var ioctlErr error
	if err := sc.Control(func(fd uintptr) { unsent, ioctlErr = unix.IoctlGetInt(int(fd), unix.SIOCOUTQNSD) }); err != nil {
		t.Fatal(err)
	}
	if ioctlErr != nil {
		t.Fatal(ioctlErr)
	}
	if limit := 8 * linkUnsent; unsent > limit {
		t.Fatalf("%d bytes wait in the kernel, want at most %d", unsent, limit)
	}
	t.Logf("%d bytes wait in the kernel", unsent)
}

// TestBothEndsLimitUnsent: the hub's and the node's link sockets both have
// the limit.
func TestBothEndsLimitUnsent(t *testing.T) {
	h := newHarness(t)
	h.proxy.mu.Lock()
	link := h.proxy.pipes[len(h.proxy.pipes)-1]
	h.proxy.mu.Unlock()
	nodeAddr, hubPeer := link.a.RemoteAddr().String(), link.b.LocalAddr().String()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range fds {
		fd, err := strconv.Atoi(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		local, _ := unix.Getsockname(fd)
		peer, err := unix.Getpeername(fd)
		if err != nil {
			continue // no connected socket
		}
		var end string
		switch {
		case loopbackAddr(peer) == hubPeer:
			end = "hub"
		case loopbackAddr(local) == nodeAddr:
			end = "node"
		default:
			continue
		}
		n, err := unix.GetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT)
		if err != nil || n != linkUnsent {
			t.Errorf("the %s's link socket keeps %d unsent bytes (%v), want %d", end, n, err, linkUnsent)
		}
		found[end] = true
	}
	if !found["hub"] || !found["node"] {
		t.Fatalf("link sockets found: %v, want the hub's and the node's", found)
	}
}

func loopbackAddr(sa unix.Sockaddr) string {
	v4, ok := sa.(*unix.SockaddrInet4)
	if !ok {
		return ""
	}
	return netip.AddrPortFrom(netip.AddrFrom4(v4.Addr), uint16(v4.Port)).String()
}
