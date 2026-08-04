//go:build !windows

package main

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
)

func elevateIfNeeded() (bool, error) { return false, nil }

func isAdministrator() bool { return false }

func stopWhenParentExits(context.Context, int, context.CancelFunc) {}

func configureChildProcess(command *exec.Cmd) {}

func openBrowser(target string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", target).Start()
	}
	return exec.Command("xdg-open", target).Start()
}

func chooseSourceFile() (string, error) {
	return "", errors.New("native file selection is only implemented on Windows")
}

func chooseDestinationFile(string) (string, error) {
	return "", errors.New("native file selection is only implemented on Windows")
}

func platformFirewall(context.Context, string, bool) (FirewallReport, error) {
	return FirewallReport{Supported: false, Error: "firewall management is only implemented on Windows"}, nil
}

func verifyUpdateInstaller(context.Context, string) error {
	return errors.New("update installation is only implemented on Windows")
}

func launchUpdateInstaller(string) error {
	return errors.New("update installation is only implemented on Windows")
}
