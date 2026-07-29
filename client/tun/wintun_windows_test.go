//go:build windows

package tun

import (
	"reflect"
	"testing"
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
