//go:build !windows

package networkservice

import "os/exec"

func configureCommand(*exec.Cmd) {}
