//go:build !unix

package build

import "os"

func ownedByUs(os.FileInfo) bool { return true }
