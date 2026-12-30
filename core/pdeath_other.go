//go:build !linux && !android

package main

import "os/exec"

func attachParentDeathSignal(_ *exec.Cmd) {}
