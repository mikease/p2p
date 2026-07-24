package candidates

import (
	"net"
	"sort"

	"virtual-lan/control/protocol"
)

// Local returns usable interface addresses paired with the shared UDP port.
func Local(port int) ([]protocol.Candidate, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []protocol.Candidate
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err != nil || !usableIP(ip) {
				continue
			}
			value := (&net.UDPAddr{IP: ip, Port: port}).String()
			if !seen[value] {
				seen[value] = true
				out = append(out, protocol.Candidate{Type: "host", Addr: value})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addr < out[j].Addr })
	return out, nil
}

func usableIP(ip net.IP) bool {
	return ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast() && !ip.IsLinkLocalUnicast()
}
