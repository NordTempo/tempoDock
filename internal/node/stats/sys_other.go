//go:build !linux

package stats

import (
	"errors"
	"syscall"

	"github.com/NordTempo/tempoDock/internal/node"
)

func open(path []byte) (int, syscall.Errno) {
	fd, err := syscall.Open(string(path[:len(path)-1]), syscall.O_RDONLY, 0)
	if errno := syscall.Errno(0); errors.As(err, &errno) {
		return fd, errno
	}
	return fd, 0
}

func disks([]string) []node.Disk { return nil }

func (r *Reader) eachDir(string, func([]byte)) error { return errors.ErrUnsupported }
