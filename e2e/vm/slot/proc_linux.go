package main

import (
	"os/exec"
	"syscall"
)

// stopWithParent has the kernel stop cmd when this process dies, however it
// dies, so a script never runs on without the slot's lock.
func stopWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
