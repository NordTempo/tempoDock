//go:build unix

package cli

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

func watchResize(fd int, send func(cols, rows uint16)) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ch:
				if cols, rows, err := term.GetSize(fd); err == nil {
					send(termDim(cols), termDim(rows))
				}
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

func termDim(n int) uint16 { return uint16(min(max(n, 0), 1<<16-1)) }
