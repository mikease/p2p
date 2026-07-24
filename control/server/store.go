package server

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"sync"
	"time"

	"virtual-lan/control/protocol"
)

var (
	ErrPublicKeyConflict    = errors.New("node ID is already using another public key")
	ErrAddressPoolExhausted = errors.New("virtual IP address pool exhausted")
)

type Store struct {
	mu        sync.Mutex
	rooms     map[string]map[string]protocol.Peer
	ttl       time.Duration
	now       func() time.Time
	prefix    netip.Prefix
	next      netip.Addr
	leases    map[string]netip.Addr
	leaseSeen map[string]time.Time
	leaseTTL  time.Duration
	free      []netip.Addr
}

func NewStore(ttl time.Duration) *Store {
	store, err := NewStoreWithPrefix(ttl, netip.MustParsePrefix("10.231.0.0/16"))
	if err != nil {
		panic(err)
	}
	return store
}

func NewStoreWithPrefix(ttl time.Duration, prefix netip.Prefix) (*Store, error) {
	prefix = prefix.Masked()
	if !prefix.Addr().Is4() || prefix.Bits() > 30 {
		return nil, fmt.Errorf("virtual IP pool must be an IPv4 prefix of /30 or larger")
	}
	return &Store{
		rooms: make(map[string]map[string]protocol.Peer), ttl: ttl, now: time.Now,
		prefix: prefix, next: prefix.Addr().Next(), leases: make(map[string]netip.Addr),
		leaseSeen: make(map[string]time.Time), leaseTTL: 24 * time.Hour,
	}, nil
}

func (s *Store) Heartbeat(req protocol.HeartbeatRequest) (protocol.HeartbeatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.reclaimLeases(now)
	room := s.rooms[req.Room]
	if room == nil {
		room = make(map[string]protocol.Peer)
		s.rooms[req.Room] = room
	}
	for id, peer := range room {
		if now.Sub(peer.UpdatedAt) > s.ttl {
			delete(room, id)
		}
	}
	if current, ok := room[req.NodeID]; ok && current.PublicKey != req.PublicKey {
		return protocol.HeartbeatResponse{}, ErrPublicKeyConflict
	}
	virtualIP, err := s.virtualIP(req.Room, req.NodeID, now)
	if err != nil {
		return protocol.HeartbeatResponse{}, err
	}
	room[req.NodeID] = protocol.Peer{
		NodeID: req.NodeID, Name: req.Name, PublicKey: req.PublicKey,
		VirtualIP: virtualIP.String(), Candidates: req.Candidates, UpdatedAt: now,
	}
	peers := make([]protocol.Peer, 0, len(room)-1)
	for id, peer := range room {
		if id != req.NodeID {
			peers = append(peers, peer)
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	return protocol.HeartbeatResponse{
		VirtualIP: virtualIP.String(), Network: s.prefix.String(), Peers: peers,
	}, nil
}

func (s *Store) virtualIP(room, nodeID string, now time.Time) (netip.Addr, error) {
	key := room + "\x00" + nodeID
	if ip, ok := s.leases[key]; ok {
		s.leaseSeen[key] = now
		return ip, nil
	}
	if len(s.free) > 0 {
		ip := s.free[len(s.free)-1]
		s.free = s.free[:len(s.free)-1]
		s.leases[key] = ip
		s.leaseSeen[key] = now
		return ip, nil
	}
	// The first and last IPv4 addresses in a prefix are not assigned so the
	// pool remains compatible with conventional subnet network/broadcast use.
	last := lastAddress(s.prefix)
	if !s.prefix.Contains(s.next) || s.next == last {
		return netip.Addr{}, ErrAddressPoolExhausted
	}
	ip := s.next
	s.next = s.next.Next()
	s.leases[key] = ip
	s.leaseSeen[key] = now
	return ip, nil
}

func (s *Store) reclaimLeases(now time.Time) {
	for key, seen := range s.leaseSeen {
		if now.Sub(seen) <= s.leaseTTL {
			continue
		}
		if ip, exists := s.leases[key]; exists {
			s.free = append(s.free, ip)
			delete(s.leases, key)
		}
		delete(s.leaseSeen, key)
	}
}

func lastAddress(prefix netip.Prefix) netip.Addr {
	base := prefix.Masked().Addr().As4()
	hostBits := 32 - prefix.Bits()
	value := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	value |= uint32(1<<hostBits) - 1
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}
