//go:build windows

package main

import (
	"context"
	"testing"
	"time"
)

func TestMissingParentCancelsDesktopService(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopWhenParentExits(ctx, int(^uint32(0)>>1), cancel)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("desktop service did not stop after its parent was missing")
	}
}
