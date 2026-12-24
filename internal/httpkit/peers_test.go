package httpkit

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

// Only peers in a range get in, up to the limit, and a closed connection
// makes room for the next.
func TestPeerListener(t *testing.T) {
	listen := func(from string) (*PeerListener, func() net.Conn) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		l := &PeerListener{Listener: ln, From: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix(from)}, Total: 10, Each: 2}
		t.Cleanup(func() { _ = l.Close() })
		return l, func() net.Conn {
			c, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
	}
	refused := func(c net.Conn) bool {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := c.Read(make([]byte, 1))
		return err != nil && !isTimeout(err)
	}

	l, dial := listen("127.0.0.0/8")
	in := make(chan net.Conn, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			in <- c
		}
	}()
	dial()
	dial()
	first := <-in
	<-in
	if !refused(dial()) {
		t.Fatal("a third connection got in")
	}
	_ = first.Close()
	_ = first.Close()
	dial()
	select {
	case <-in:
	case <-time.After(5 * time.Second):
		t.Fatal("a closed connection made no room")
	}
	if !refused(dial()) {
		t.Fatal("closing one connection twice made room for two")
	}

	other, dialOther := listen("10.213.0.0/16")
	go func() { _, _ = other.Accept() }()
	if !refused(dialOther()) {
		t.Fatal("a peer outside the ranges got in")
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
