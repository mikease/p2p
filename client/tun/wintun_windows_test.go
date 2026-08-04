//go:build windows

package tun

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestAdapterOutputHasExactIPv4(t *testing.T) {
	output := []byte("IP Address: 10.231.0.10\r\nSubnet Prefix: 10.231.0.0/16\r\n")
	if adapterOutputHasIPv4(output, "10.231.0.1") {
		t.Fatal("shorter IPv4 address matched a different adapter address")
	}
	if !adapterOutputHasIPv4(output, "10.231.0.10") {
		t.Fatal("exact adapter IPv4 address was not detected")
	}
}

func TestMinecraftLANRouteUsesActiveWintunHostRoute(t *testing.T) {
	add := minecraftRouteArgs("add", "Virtual LAN Test")
	wantAdd := []string{
		"interface", "ipv4", "add", "route", "prefix=224.0.2.60/32",
		"interface=Virtual LAN Test", "nexthop=0.0.0.0", "metric=1", "store=active",
	}
	if !reflect.DeepEqual(add, wantAdd) {
		t.Fatalf("add args=%q want=%q", add, wantAdd)
	}
	remove := minecraftRouteArgs("delete", "Virtual LAN Test")
	wantRemove := []string{
		"interface", "ipv4", "delete", "route", "prefix=224.0.2.60/32",
		"interface=Virtual LAN Test", "store=active",
	}
	if !reflect.DeepEqual(remove, wantRemove) {
		t.Fatalf("delete args=%q want=%q", remove, wantRemove)
	}
}

func TestGameRouteValidationRejectsUnicastOrBroadPrefix(t *testing.T) {
	for _, prefix := range []string{"10.0.0.0/8", "203.0.113.7/32", "not-a-prefix"} {
		if err := validateGameRoute(prefix); err == nil {
			t.Fatalf("accepted unsafe route %q", prefix)
		}
	}
	for _, prefix := range []string{"224.0.2.60/32", "255.255.255.255/32"} {
		if err := validateGameRoute(prefix); err != nil {
			t.Fatalf("rejected safe route %q: %v", prefix, err)
		}
	}
}

func TestNewIPv4UnicastRowUsesExactAdapterIdentity(t *testing.T) {
	identity := wintunAdapterIdentity{luid: 0x1020304050607080, index: 77}
	address := netip.MustParseAddr("10.231.9.7")
	row := newIPv4UnicastRow(identity, address, 16)
	if row.InterfaceLuid != identity.luid || row.InterfaceIndex != identity.index {
		t.Fatalf("row identity=(%x,%d) want=(%x,%d)", row.InterfaceLuid, row.InterfaceIndex, identity.luid, identity.index)
	}
	if row.OnLinkPrefixLength != 16 || row.PrefixOrigin != windows.IpPrefixOriginManual || row.SuffixOrigin != windows.IpSuffixOriginManual {
		t.Fatalf("unexpected address metadata: %#v", row)
	}
	sockaddr := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.Address))
	if sockaddr.Family != windows.AF_INET || sockaddr.Addr != address.As4() {
		t.Fatalf("row address=(family=%d addr=%v) want=%s", sockaddr.Family, sockaddr.Addr, address)
	}
}

func TestWintunRequestedGUIDIsStable(t *testing.T) {
	want := windows.GUID{
		Data1: 0x6f0d7d03, Data2: 0xcdbf, Data3: 0x4f50,
		Data4: [8]byte{0xb5, 0xdf, 0xdf, 0xc3, 0x9e, 0x4d, 0x2f, 0xa3},
	}
	if wintunRequestedGUID != want {
		t.Fatalf("Wintun adapter GUID changed: got=%#v want=%#v", wintunRequestedGUID, want)
	}
	if !strings.EqualFold(wintunRequestedGUIDText, "{6F0D7D03-CDBF-4F50-B5DF-DFC39E4D2FA3}") {
		t.Fatalf("unexpected stable GUID text %q", wintunRequestedGUIDText)
	}
}

func TestWintunInterfacePolicyMatchesLANPlayProfile(t *testing.T) {
	row := windows.MibIpInterfaceRow{UseAutomaticMetric: 1, Metric: 88}
	applyWintunInterfacePolicy(&row, 1280)
	if row.NlMtu != 1280 || row.UseAutomaticMetric != 0 || row.Metric != 5 || row.DisableDefaultRoutes != 1 {
		t.Fatalf("unexpected Wintun interface policy: %#v", row)
	}
}

func TestOwnedWintunIdentityAcceptsActualWindowsDescription(t *testing.T) {
	identity := wintunAdapterIdentity{
		name: "VirtualLAN", description: "VirtualLAN Tunnel",
		adapterGUID: wintunRequestedGUIDText, luid: 42, index: 69,
	}
	if !isOwnedWintunIdentity(identity) {
		t.Fatal("actual VirtualLAN Wintun adapter was rejected")
	}
	identity.adapterGUID = "{AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE}"
	if !isOwnedWintunIdentity(identity) {
		t.Fatal("legacy VirtualLAN Tunnel description was rejected")
	}
	identity.description = "Intel Ethernet Adapter"
	if isOwnedWintunIdentity(identity) {
		t.Fatal("unrelated network adapter was accepted")
	}
}

func TestWintunDriverVersionFormatting(t *testing.T) {
	device := &Wintun{driverVersion: 0x000e0001, interfaceIndex: 77}
	if got := device.DriverVersion(); got != "14.1" {
		t.Fatalf("driver version=%q want=14.1", got)
	}
	if got := device.InterfaceIndex(); got != 77 {
		t.Fatalf("interface index=%d want=77", got)
	}
}

func TestWintunFullSendRingIsTransient(t *testing.T) {
	if err := normalizeWintunSendAllocationError(errorBufferOverflow); err != nil {
		t.Fatalf("full send ring should drop one packet, got %v", err)
	}
	if err := normalizeWintunSendAllocationError(windows.ERROR_INVALID_HANDLE); err == nil {
		t.Fatal("invalid session handle should remain fatal")
	}
}

func TestValidateIPv4ConfigurationRejectsUnsafeValues(t *testing.T) {
	validAddress := netip.MustParseAddr("10.231.0.4")
	validPrefix := netip.MustParsePrefix("10.231.0.0/16")
	if err := validateIPv4Configuration(validAddress, validPrefix, 1280); err != nil {
		t.Fatalf("valid configuration rejected: %v", err)
	}
	for _, test := range []struct {
		name    string
		address netip.Addr
		prefix  netip.Prefix
		mtu     int
	}{
		{name: "address outside prefix", address: netip.MustParseAddr("10.232.0.4"), prefix: validPrefix, mtu: 1280},
		{name: "IPv6", address: netip.MustParseAddr("fd00::4"), prefix: netip.MustParsePrefix("fd00::/64"), mtu: 1280},
		{name: "MTU too small", address: validAddress, prefix: validPrefix, mtu: 575},
		{name: "MTU too large", address: validAddress, prefix: validPrefix, mtu: 65536},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateIPv4Configuration(test.address, test.prefix, test.mtu); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}
