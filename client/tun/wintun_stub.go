//go:build !windows

package tun

import (
	"context"
	"errors"
	"net/netip"

	"virtual-lan/tunnel"
)

func OpenWintun(dllPath, adapterName string) (tunnel.Device, error) {
	return nil, errors.New("Wintun is only available on Windows")
}

func ConfigureIPv4(ctx context.Context, adapterName string, address netip.Addr, prefix netip.Prefix, mtu int) error {
	return errors.New("Wintun is only available on Windows")
}

func ConfigureMinecraftLANRoute(ctx context.Context, adapterName string) error {
	return errors.New("Wintun is only available on Windows")
}

func RemoveMinecraftLANRoute(ctx context.Context, adapterName string) error {
	return errors.New("Wintun is only available on Windows")
}
