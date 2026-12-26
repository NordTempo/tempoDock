//go:build !linux

package remote

import "net"

func limitUnsent(net.Conn, int) {}
