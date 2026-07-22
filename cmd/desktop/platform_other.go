//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

func elevateIfNeeded() (bool, error) { return false, nil }

func configureChildProcess(command *exec.Cmd) {}

func openBrowser(target string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", target).Start()
	}
	return exec.Command("xdg-open", target).Start()
}
