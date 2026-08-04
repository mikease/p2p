// Package gameprofile defines the bounded broadcast, multicast and port rules
// needed by supported LAN games. Profiles never execute commands and never
// open public firewall ports; matching discovery packets still travel through
// the authenticated, encrypted Virtual LAN tunnel.
package gameprofile

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

type Port struct {
	Protocol string
	From     uint16
	To       uint16
	Purpose  string
}

type discoveryRule struct {
	destination netip.Addr
	broadcast   bool
	ports       map[uint16]struct{}
}

type Profile struct {
	ID          string
	Name        string
	Description string
	Routes      []netip.Prefix
	Ports       []Port
	discovery   []discoveryRule
}

var builtins = map[string]Profile{
	"minecraft-java": {
		ID: "minecraft-java", Name: "Minecraft Java", Description: "开放到局域网的组播发现；实际 TCP 端口由游戏动态选择",
		Routes:    []netip.Prefix{netip.MustParsePrefix("224.0.2.60/32")},
		Ports:     []Port{{Protocol: "udp", From: 4445, To: 4445, Purpose: "LAN 组播发现"}},
		discovery: []discoveryRule{{destination: netip.MustParseAddr("224.0.2.60"), ports: portSet(4445)}},
	},
	"minecraft-bedrock": {
		ID: "minecraft-bedrock", Name: "Minecraft Bedrock", Description: "基岩版局域网服务器发现与默认 IPv4/IPv6 游戏端口",
		Routes: []netip.Prefix{netip.MustParsePrefix("255.255.255.255/32")},
		Ports: []Port{
			{Protocol: "udp", From: 19132, To: 19132, Purpose: "IPv4 游戏与 LAN 发现"},
			{Protocol: "udp", From: 19133, To: 19133, Purpose: "IPv6 游戏与 LAN 发现"},
		},
		discovery: []discoveryRule{{broadcast: true, ports: portSet(19132, 19133)}},
	},
	"factorio": {
		ID: "factorio", Name: "Factorio", Description: "局域网服务器发现与 UDP 游戏流量",
		Routes:    []netip.Prefix{netip.MustParsePrefix("255.255.255.255/32")},
		Ports:     []Port{{Protocol: "udp", From: 34197, To: 34197, Purpose: "游戏与 LAN 发现"}},
		discovery: []discoveryRule{{broadcast: true, ports: portSet(34197)}},
	},
	"source": {
		ID: "source", Name: "Source 引擎", Description: "局域网服务器查询；服务器也可在游戏内改用其他端口",
		Routes:    []netip.Prefix{netip.MustParsePrefix("255.255.255.255/32")},
		Ports:     []Port{{Protocol: "udp", From: 27015, To: 27015, Purpose: "游戏、查询与 LAN 发现"}},
		discovery: []discoveryRule{{broadcast: true, ports: portSet(27015)}},
	},
	"terraria": {
		ID: "terraria", Name: "Terraria", Description: "使用虚拟 IP 直接连接，不需要广播转发",
		Ports: []Port{{Protocol: "tcp", From: 7777, To: 7777, Purpose: "默认游戏端口"}},
	},
}

func Parse(value string) ([]Profile, error) {
	if strings.TrimSpace(value) == "" {
		return nil, errors.New("at least one game profile is required")
	}
	seen := make(map[string]bool)
	profiles := make([]Profile, 0)
	for _, raw := range strings.Split(value, ",") {
		id := strings.ToLower(strings.TrimSpace(raw))
		profile, ok := builtins[id]
		if !ok {
			return nil, fmt.Errorf("unknown game profile %q (supported: %s)", raw, strings.Join(IDs(), ","))
		}
		if !seen[id] {
			profiles = append(profiles, profile)
			seen[id] = true
		}
	}
	return profiles, nil
}

func IDs() []string {
	ids := make([]string, 0, len(builtins))
	for id := range builtins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func Routes(profiles []Profile) []string {
	set := make(map[string]bool)
	for _, profile := range profiles {
		for _, route := range profile.Routes {
			set[route.String()] = true
		}
	}
	routes := make([]string, 0, len(set))
	for route := range set {
		routes = append(routes, route)
	}
	sort.Strings(routes)
	return routes
}

// MatchDiscovery accepts only unfragmented IPv4 UDP discovery packets declared
// by an enabled profile. The caller must first establish that the destination
// is its virtual subnet broadcast address or IPv4 multicast.
func MatchDiscovery(profiles []Profile, packet []byte) (string, bool) {
	if len(packet) < 28 || packet[0]>>4 != 4 || packet[9] != 17 {
		return "", false
	}
	headerLength := int(packet[0]&0x0f) * 4
	totalLength := int(packet[2])<<8 | int(packet[3])
	fragment := uint16(packet[6])<<8 | uint16(packet[7])
	if headerLength < 20 || totalLength < headerLength+8 || totalLength > len(packet) || fragment&0x3fff != 0 {
		return "", false
	}
	destination := netip.AddrFrom4([4]byte{packet[16], packet[17], packet[18], packet[19]})
	port := uint16(packet[headerLength+2])<<8 | uint16(packet[headerLength+3])
	udpLength := int(packet[headerLength+4])<<8 | int(packet[headerLength+5])
	if udpLength < 8 || headerLength+udpLength > totalLength {
		return "", false
	}
	for _, profile := range profiles {
		for _, rule := range profile.discovery {
			_, allowedPort := rule.ports[port]
			if !allowedPort {
				continue
			}
			if (rule.broadcast && !destination.IsMulticast()) || (rule.destination.IsValid() && destination == rule.destination) {
				return profile.ID, true
			}
		}
	}
	return "", false
}

func portSet(values ...uint16) map[uint16]struct{} {
	result := make(map[uint16]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}
