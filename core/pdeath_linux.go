//go:build linux || android

package main

import (
	"os/exec"
	"syscall"
)

// attachParentDeathSignal asks the Linux/Android kernel to terminate libkot.so
// automatically whenever libkotctl.so exits (even on SIGKILL or app upgrade).
func attachParentDeathSignal(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
}
