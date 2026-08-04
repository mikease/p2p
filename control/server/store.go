package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	leasePath string
}

type leaseState struct {
	Prefix string        `json:"prefix"`
	Leases []leaseRecord `json:"leases"`
}

type leaseRecord struct {
	Scope    string    `json:"scope"`
	NodeID   string    `json:"node_id"`
	Address  string    `json:"address"`
	LastSeen time.Time `json:"last_seen"`
}

func NewStore(ttl time.Duration) *Store {
	store, err := NewStoreWithPrefix(ttl, netip.MustParsePrefix("10.231.0.0/16"))
	if err != nil {
		panic(err)
	}
	return store
}

func NewStoreWithPrefix(ttl time.Duration, prefix netip.Prefix) (*Store, error) {
	return NewStoreWithPersistentLeases(ttl, prefix, "")
}

// NewStoreWithPersistentLeases restores virtual IP allocations from disk.
// Global mesh leases are never reclaimed, so a device keeps its address across
// coordinator restarts and ordinary periods offline.
func NewStoreWithPersistentLeases(ttl time.Duration, prefix netip.Prefix, leasePath string) (*Store, error) {
	prefix = prefix.Masked()
	if !prefix.Addr().Is4() || prefix.Bits() > 30 {
		return nil, fmt.Errorf("virtual IP pool must be an IPv4 prefix of /30 or larger")
	}
	store := &Store{
		rooms: make(map[string]map[string]protocol.Peer), ttl: ttl, now: time.Now,
		prefix: prefix, next: prefix.Addr().Next(), leases: make(map[string]netip.Addr),
		leaseSeen: make(map[string]time.Time), leaseTTL: 24 * time.Hour, leasePath: strings.TrimSpace(leasePath),
	}
	if err := store.loadLeases(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) Heartbeat(req protocol.HeartbeatRequest) (protocol.HeartbeatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if err := s.reclaimLeases(now); err != nil {
		return protocol.HeartbeatResponse{}, err
	}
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
		ICEOffers: cloneICEOffers(req.ICEOffers),
	}
	peers := make([]protocol.Peer, 0, len(room)-1)
	for id, peer := range room {
		if id != req.NodeID {
			if offer, ok := peer.ICEOffers[req.NodeID]; ok {
				copyOffer := cloneICESession(offer)
				peer.ICE = &copyOffer
			}
			peer.ICEOffers = nil
			peers = append(peers, peer)
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	return protocol.HeartbeatResponse{
		VirtualIP: virtualIP.String(), Network: s.prefix.String(), Peers: peers,
	}, nil
}

func cloneICEOffers(values map[string]protocol.ICESession) map[string]protocol.ICESession {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]protocol.ICESession, len(values))
	for target, offer := range values {
		result[target] = cloneICESession(offer)
	}
	return result
}

func cloneICESession(value protocol.ICESession) protocol.ICESession {
	value.Candidates = append([]string(nil), value.Candidates...)
	return value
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
		if err := s.saveLeasesLocked(); err != nil {
			delete(s.leases, key)
			delete(s.leaseSeen, key)
			s.free = append(s.free, ip)
			return netip.Addr{}, err
		}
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
	if err := s.saveLeasesLocked(); err != nil {
		delete(s.leases, key)
		delete(s.leaseSeen, key)
		s.next = ip
		return netip.Addr{}, err
	}
	return ip, nil
}

// LeaseAddress returns an already allocated virtual address without creating a
// new lease. It is used to include authorized but currently offline devices in
// a global-mesh status snapshot.
func (s *Store) LeaseAddress(scope, nodeID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ip, ok := s.leases[scope+"\x00"+nodeID]
	if !ok {
		return "", false
	}
	return ip.String(), true
}

func (s *Store) reclaimLeases(now time.Time) error {
	changed := false
	for key, seen := range s.leaseSeen {
		if strings.HasPrefix(key, protocol.GlobalNetworkID+"\x00") {
			continue
		}
		if now.Sub(seen) <= s.leaseTTL {
			continue
		}
		if ip, exists := s.leases[key]; exists {
			s.free = append(s.free, ip)
			delete(s.leases, key)
			changed = true
		}
		delete(s.leaseSeen, key)
	}
	if changed {
		return s.saveLeasesLocked()
	}
	return nil
}

func (s *Store) loadLeases() error {
	if s.leasePath == "" {
		return nil
	}
	encoded, err := os.ReadFile(s.leasePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read virtual IP leases: %w", err)
	}
	var state leaseState
	if err := json.Unmarshal(encoded, &state); err != nil {
		return fmt.Errorf("decode virtual IP leases: %w", err)
	}
	if state.Prefix != "" && state.Prefix != s.prefix.String() {
		return fmt.Errorf("virtual IP lease prefix %s does not match configured pool %s", state.Prefix, s.prefix)
	}
	used := make(map[netip.Addr]struct{}, len(state.Leases))
	first, last := s.prefix.Addr(), lastAddress(s.prefix)
	for _, record := range state.Leases {
		ip, parseErr := netip.ParseAddr(record.Address)
		if parseErr != nil || !ip.Is4() || !s.prefix.Contains(ip) || ip == first || ip == last || record.Scope == "" || record.NodeID == "" {
			return fmt.Errorf("invalid persisted virtual IP lease for %q", record.NodeID)
		}
		if _, duplicate := used[ip]; duplicate {
			return fmt.Errorf("duplicate persisted virtual IP lease %s", ip)
		}
		key := record.Scope + "\x00" + record.NodeID
		if _, duplicate := s.leases[key]; duplicate {
			return fmt.Errorf("duplicate persisted virtual IP device %q", record.NodeID)
		}
		used[ip] = struct{}{}
		s.leases[key] = ip
		s.leaseSeen[key] = record.LastSeen
	}
	for s.prefix.Contains(s.next) && s.next != last {
		if _, exists := used[s.next]; !exists {
			break
		}
		s.next = s.next.Next()
	}
	return nil
}

func (s *Store) saveLeasesLocked() error {
	if s.leasePath == "" {
		return nil
	}
	records := make([]leaseRecord, 0, len(s.leases))
	for key, ip := range s.leases {
		scope, nodeID, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		records = append(records, leaseRecord{Scope: scope, NodeID: nodeID, Address: ip.String(), LastSeen: s.leaseSeen[key]})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Scope == records[j].Scope {
			return records[i].NodeID < records[j].NodeID
		}
		return records[i].Scope < records[j].Scope
	})
	encoded, err := json.MarshalIndent(leaseState{Prefix: s.prefix.String(), Leases: records}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode virtual IP leases: %w", err)
	}
	directory := filepath.Dir(s.leasePath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create virtual IP lease directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".virtual-ip-leases-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, s.leasePath); err != nil {
		return fmt.Errorf("replace virtual IP leases: %w", err)
	}
	return nil
}

func lastAddress(prefix netip.Prefix) netip.Addr {
	base := prefix.Masked().Addr().As4()
	hostBits := 32 - prefix.Bits()
	value := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	value |= uint32(1<<hostBits) - 1
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)})
}
