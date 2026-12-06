//go:build !linux

package walarchive

func diskSpace(string) (size, free int64) { return 0, 0 }
