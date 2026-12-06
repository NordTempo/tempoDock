//go:build !unix

package cli

func watchResize(int, func(cols, rows uint16)) (stop func()) { return func() {} }
