//go:build !windows

package main

import "os/exec"

func configureSidecar(_ *exec.Cmd) {}
