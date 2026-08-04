//go:build windows

package main

import (
	"context"
	"os/exec"
)

func systemPing(ctx context.Context, address string) error {
	return exec.CommandContext(ctx, "ping.exe", "-n", "1", "-w", "1500", address).Run()
}
