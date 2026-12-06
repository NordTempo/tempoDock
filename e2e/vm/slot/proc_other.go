//go:build !linux

package main

import "os/exec"

// stopWithParent does nothing off Linux, where slots don't run.
func stopWithParent(*exec.Cmd) {}
