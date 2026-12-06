//go:build !linux

package store

func diskBytes(string) int64 { return 0 }
