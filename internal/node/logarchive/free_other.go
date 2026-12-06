//go:build !linux

package logarchive

func diskFree(string) (free, total uint64, ok bool) { return 0, 0, false }
