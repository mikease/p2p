package candidates

import (
	"net"
	"testing"
)

func TestUsableIPFiltersUnroutableInterfaceAddresses(t *testing.T) {
	tests := []struct {
		address string
		want    bool
	}{
		{"192.168.1.20", true},
		{"2001:db8::20", true},
		{"127.0.0.1", false},
		{"169.254.10.20", false},
		{"fe80::20", false},
		{"ff02::1", false},
	}
	for _, test := range tests {
		if got := usableIP(net.ParseIP(test.address)); got != test.want {
			t.Errorf("usableIP(%s)=%v; want %v", test.address, got, test.want)
		}
	}
}
