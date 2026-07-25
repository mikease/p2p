//go:build !windows

package main

import "context"

func startTray(context.Context, func()) {}
func stopTray()                         {}
