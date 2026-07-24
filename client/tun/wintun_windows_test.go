//go:build windows

package tun

import "testing"

func TestAdapterOutputHasExactIPv4(t *testing.T) {
	output := []byte("IP Address: 10.231.0.10\r\nSubnet Prefix: 10.231.0.0/16\r\n")
	if adapterOutputHasIPv4(output, "10.231.0.1") {
		t.Fatal("shorter IPv4 address matched a different adapter address")
	}
	if !adapterOutputHasIPv4(output, "10.231.0.10") {
		t.Fatal("exact adapter IPv4 address was not detected")
	}
}
