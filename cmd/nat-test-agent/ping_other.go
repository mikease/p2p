//go:build !windows

package main

import (
	"context"
	"os/exec"
)

func systemPing(ctx context.Context, address string) error {
	return exec.CommandContext(ctx, "ping", "-c", "1", "-W", "2", address).Run()
}
