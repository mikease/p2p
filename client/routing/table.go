// Package routing maps virtual IPv4 packets to room peers.
package routing

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"sync"

	"virtual-lan/control/protocol"
)

var ErrInvalidIPv4Packet = errors.New("invalid IPv4 packet")

type Table struct {
	mu        sync.RWMutex
	self      netip.Addr
	network   netip.Prefix
	byIP      map[netip.Addr]string
	byPeer    map[string]netip.Addr
	broadcast netip.Addr
}

func New() *Table {
	return &Table{byIP: make(map[netip.Addr]string), byPeer: make(map[string]netip.Addr)}
}

// Update replaces the current room route snapshot.
func (t *Table) Update(selfIP, network string, peers []protocol.Peer) error {
	self, err := netip.ParseAddr(selfIP)
	if err != nil || !self.Is4() {
		return fmt.Errorf("invalid local virtual IPv4 address %q", selfIP)
	}
	prefix, err := netip.ParsePrefix(network)
	if err != nil || !prefix.Addr().Is4() || !prefix.Contains(self) {
		return fmt.Errorf("invalid virtual IPv4 network %q", network)
	}
	byIP := make(map[netip.Addr]string, len(peers))
	byPeer := make(map[string]netip.Addr, len(peers))
	for _, peer := range peers {
		ip, err := netip.ParseAddr(peer.VirtualIP)
		if err != nil || !ip.Is4() || !prefix.Contains(ip) || peer.NodeID == "" {
			return fmt.Errorf("invalid virtual IP %q for peer %q", peer.VirtualIP, peer.NodeID)
		}
		if existing, exists := byIP[ip]; exists && existing != peer.NodeID {
			return fmt.Errorf("duplicate virtual IP %s", ip)
		}
		byIP[ip] = peer.NodeID
		byPeer[peer.NodeID] = ip
	}
	t.mu.Lock()
	t.self = self
	t.network = prefix.Masked()
	t.byIP = byIP
	t.byPeer = byPeer
	t.broadcast = broadcastAddress(prefix)
	t.mu.Unlock()
	return nil
}

// Targets returns the peer IDs that should receive an outbound IPv4 packet.
// Subnet broadcast and IPv4 multicast packets are replicated to every peer.
func (t *Table) Targets(packet []byte) ([]string, error) {
	targets, _, err := t.FanoutTargets(packet)
	return targets, err
}

// FanoutTargets returns the destinations and reports whether the packet is a
// subnet broadcast or IPv4 multicast packet that must be replicated.
func (t *Table) FanoutTargets(packet []byte) ([]string, bool, error) {
	_, destination, err := ipv4Endpoints(packet)
	if err != nil {
		return nil, false, err
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if destination == t.broadcast || destination.IsMulticast() {
		peers := make([]string, 0, len(t.byPeer))
		for peerID := range t.byPeer {
			peers = append(peers, peerID)
		}
		sort.Strings(peers)
		return peers, true, nil
	}
	peerID, ok := t.byIP[destination]
	if !ok {
		return nil, false, nil
	}
	return []string{peerID}, false, nil
}

// ValidateSource prevents an authenticated peer from spoofing another peer's
// virtual address inside the encrypted packet.
func (t *Table) ValidateSource(peerID string, packet []byte) bool {
	source, _, err := ipv4Endpoints(packet)
	if err != nil {
		return false
	}
	t.mu.RLock()
	want, ok := t.byPeer[peerID]
	t.mu.RUnlock()
	return ok && source == want
}

func (t *Table) Local() (netip.Addr, netip.Prefix, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.self, t.network, t.self.IsValid() && t.network.IsValid()
}

func ipv4Endpoints(packet []byte) (netip.Addr, netip.Addr, error) {
	if len(packet) < 20 || packet[0]>>4 != 4 {
		return netip.Addr{}, netip.Addr{}, ErrInvalidIPv4Packet
	}
	headerLength := int(packet[0]&0x0f) * 4
	totalLength := int(packet[2])<<8 | int(packet[3])
	if headerLength < 20 || totalLength < headerLength || totalLength > len(packet) {
		return netip.Addr{}, netip.Addr{}, ErrInvalidIPv4Packet
	}
	source := netip.AddrFrom4([4]byte{packet[12], packet[13], packet[14], packet[15]})
	destination := netip.AddrFrom4([4]byte{packet[16], packet[17], packet[18], packet[19]})
	return source, destination, nil
}

func broadcastAddress(prefix netip.Prefix) netip.Addr {
	prefix = prefix.Masked()
	base := prefix.Addr().As4()
	hostBits := 32 - prefix.Bits()
	value := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	value |= uint32(1<<hostBits) - 1
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}
