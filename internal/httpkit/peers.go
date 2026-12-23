package httpkit

import (
	"net"
	"net/netip"
	"slices"
	"sync"
)

// PeerListener accepts only connections from addresses in From, at most
// Total at once and Each from one address, and closes the rest at once.
// For a listener that is reached without Caddy in front.
type PeerListener struct {
	net.Listener
	From        []netip.Prefix
	Total, Each int

	mu   sync.Mutex
	open map[netip.Addr]int
	all  int
}

// Accept waits for the next connection it lets in.
func (l *PeerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
		if peer := ap.Addr().Unmap(); err == nil && l.lets(peer) && l.enter(peer) {
			return &peerConn{Conn: c, leave: sync.OnceFunc(func() { l.leave(peer) })}, nil
		}
		_ = c.Close()
	}
}

func (l *PeerListener) lets(peer netip.Addr) bool {
	return slices.ContainsFunc(l.From, func(p netip.Prefix) bool { return p.Contains(peer) })
}

func (l *PeerListener) enter(peer netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all >= l.Total || l.open[peer] >= l.Each {
		return false
	}
	if l.open == nil {
		l.open = map[netip.Addr]int{}
	}
	l.open[peer]++
	l.all++
	return true
}

func (l *PeerListener) leave(peer netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all--
	if l.open[peer]--; l.open[peer] == 0 {
		delete(l.open, peer)
	}
}

type peerConn struct {
	net.Conn
	leave func()
}

func (c *peerConn) Close() error {
	defer c.leave()
	return c.Conn.Close()
}
