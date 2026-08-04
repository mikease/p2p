//go:build !windows

package tun

import (
	"context"
	"errors"
	"net/netip"
)

type Wintun struct{}

type WintunRepairReport struct {
	AdapterName    string `json:"adapter_name"`
	AdapterGUID    string `json:"adapter_guid"`
	InterfaceIndex uint32 `json:"interface_index"`
	DriverVersion  string `json:"driver_version"`
	RemovedIPv4    int    `json:"removed_ipv4"`
	StableIdentity bool   `json:"stable_identity"`
}

func OpenWintun(dllPath, adapterName string) (*Wintun, error) {
	return nil, errors.New("Wintun is only available on Windows")
}

func (*Wintun) ReadPacket(context.Context, []byte) (int, error) {
	return 0, errors.New("Wintun is only available on Windows")
}

func (*Wintun) WritePacket(context.Context, []byte) error {
	return errors.New("Wintun is only available on Windows")
}

func (*Wintun) Close() error { return nil }

func (*Wintun) InterfaceIndex() uint32 { return 0 }

func (*Wintun) DriverVersion() string { return "unknown" }

func RepairWintun(context.Context, string, string) (WintunRepairReport, error) {
	return WintunRepairReport{}, errors.New("Wintun is only available on Windows")
}

func (*Wintun) ConfigureIPv4(ctx context.Context, address netip.Addr, prefix netip.Prefix, mtu int) error {
	return errors.New("Wintun is only available on Windows")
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

func ConfigureGameRoutes(context.Context, string, []string) error {
	return errors.New("Wintun is only available on Windows")
}

func RemoveGameRoutes(context.Context, string, []string) error {
	return errors.New("Wintun is only available on Windows")
}
