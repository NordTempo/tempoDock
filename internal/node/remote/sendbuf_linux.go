package remote

import (
	"net"

	"golang.org/x/sys/unix"
)

// limitUnsent keeps at most about n bytes the network hasn't taken yet in
// c's kernel send buffer. Best effort: without it the link only answers
// later while a bulk transfer runs.
func limitUnsent(c net.Conn, n int) {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, n)
	})
}
