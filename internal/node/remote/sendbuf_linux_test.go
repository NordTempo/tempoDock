package remote

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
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
