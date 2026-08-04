package pathmanager

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"sort"
	"sync"
	"time"
)

const selectionMargin = 10.0

// Path is one authenticated direct route in a peer's ICE-style checklist.
type Path struct {
	Addr          *net.UDPAddr
	CandidateType string
	LastProbe     time.Time
	LastSeen      time.Time
	RTT           time.Duration
	Jitter        time.Duration
	Loss          float64
	Score         float64
	IPv6          bool
	Selected      bool
	ProbesSent    uint64
	ProbesAcked   uint64
}

type pendingProbe struct {
	addr string
	sent time.Time
}

// Manager retains multiple authenticated paths per peer, scores them, and
// nominates one with hysteresis so normal jitter does not cause route flaps.
type Manager struct {
	mu       sync.RWMutex
	paths    map[string]map[string]Path
	selected map[string]string
	pending  map[string]map[string]pendingProbe
	ttl      time.Duration
	now      func() time.Time
}

func New(ttl time.Duration) *Manager {
	return &Manager{
		paths: make(map[string]map[string]Path), selected: make(map[string]string),
		pending: make(map[string]map[string]pendingProbe), ttl: ttl, now: time.Now,
	}
}

// BeginProbe registers a connectivity check and returns its unpredictable
// transaction token. An ACK from a different address cannot validate the path.
func (m *Manager) BeginProbe(peer string, addr *net.UDPAddr, candidateType string) string {
	tokenBytes := make([]byte, 12)
	if _, err := rand.Read(tokenBytes); err != nil {
		return ""
	}
	token := hex.EncodeToString(tokenBytes)
	now := m.now()
	key, copyAddr := addressKey(addr)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.paths[peer] == nil {
		m.paths[peer] = make(map[string]Path)
	}
	path := m.paths[peer][key]
	path.Addr = copyAddr
	path.CandidateType = normalizeType(candidateType)
	path.IPv6 = isIPv6(copyAddr)
	path.LastProbe = now
	path.ProbesSent++
	path.Loss = probeLoss(path.ProbesSent, path.ProbesAcked)
	path.Score = score(path)
	m.paths[peer][key] = path
	if m.pending[peer] == nil {
		m.pending[peer] = make(map[string]pendingProbe)
	}
	m.pending[peer][token] = pendingProbe{addr: key, sent: now}
	return token
}

// Acknowledge validates a transaction and updates RTT, jitter, loss and route
// nomination. It returns false for stale, duplicated or wrong-address ACKs.
func (m *Manager) Acknowledge(peer string, addr *net.UDPAddr, token string) (Path, bool) {
	key, _ := addressKey(addr)
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	probe, ok := m.pending[peer][token]
	if !ok || probe.addr != key {
		return Path{}, false
	}
	delete(m.pending[peer], token)
	path, ok := m.paths[peer][key]
	if !ok {
		return Path{}, false
	}
	sample := now.Sub(probe.sent)
	if sample < 0 {
		sample = 0
	}
	if path.RTT == 0 {
		path.RTT = sample
	} else {
		delta := absDuration(sample - path.RTT)
		path.Jitter = durationEWMA(path.Jitter, delta)
		path.RTT = durationEWMA(path.RTT, sample)
	}
	path.ProbesAcked++
	path.Loss = probeLoss(path.ProbesSent, path.ProbesAcked)
	path.LastSeen = now
	path.Score = score(path)
	m.paths[peer][key] = path
	m.nominateLocked(peer, now)
	return copyPath(m.paths[peer][key]), true
}

// ObserveCandidate records an authenticated packet. This provides consent
// freshness and learns peer-reflexive routes that were not signalled.
func (m *Manager) ObserveCandidate(peer string, addr *net.UDPAddr, candidateType string, rtt time.Duration) {
	key, copyAddr := addressKey(addr)
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.paths[peer] == nil {
		m.paths[peer] = make(map[string]Path)
	}
	path := m.paths[peer][key]
	path.Addr = copyAddr
	if path.CandidateType == "" || path.CandidateType == "prflx" {
		path.CandidateType = normalizeType(candidateType)
	}
	path.IPv6 = isIPv6(copyAddr)
	path.LastSeen = now
	if rtt > 0 {
		path.RTT = rtt
	}
	path.Score = score(path)
	m.paths[peer][key] = path
	m.nominateLocked(peer, now)
}

// Observe is retained for callers that already have an authenticated route.
func (m *Manager) Observe(peer string, addr *net.UDPAddr, rtt time.Duration) {
	m.ObserveCandidate(peer, addr, "prflx", rtt)
}

func (m *Manager) Direct(peer string) (*net.UDPAddr, bool) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nominateLocked(peer, now)
	key := m.selected[peer]
	path, ok := m.paths[peer][key]
	if !ok || now.Sub(path.LastSeen) > m.ttl {
		return nil, false
	}
	return cloneUDPAddr(path.Addr), true
}

// Snapshot returns only the nominated route for compatibility with existing
// status consumers.
func (m *Manager) Snapshot() map[string]Path {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]Path, len(m.selected))
	for peer, key := range m.selected {
		if path, ok := m.paths[peer][key]; ok {
			path.Selected = true
			out[peer] = copyPath(path)
		}
	}
	return out
}

// AllSnapshot returns every checklist entry, ordered by peer then score.
func (m *Manager) AllSnapshot() map[string][]Path {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string][]Path, len(m.paths))
	for peer, paths := range m.paths {
		values := make([]Path, 0, len(paths))
		for key, path := range paths {
			path.Selected = m.selected[peer] == key
			values = append(values, copyPath(path))
		}
		sort.Slice(values, func(i, j int) bool {
			if values[i].Selected != values[j].Selected {
				return values[i].Selected
			}
			return values[i].Score < values[j].Score
		})
		out[peer] = values
	}
	return out
}

func (m *Manager) Prune() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	removedPeers := make([]string, 0)
	for peer, paths := range m.paths {
		for key, path := range paths {
			expired := now.Sub(path.LastSeen) > m.ttl
			if path.LastSeen.IsZero() {
				expired = path.LastProbe.IsZero() || now.Sub(path.LastProbe) > m.ttl
			}
			if expired {
				delete(paths, key)
			}
		}
		for token, probe := range m.pending[peer] {
			if now.Sub(probe.sent) > m.ttl {
				delete(m.pending[peer], token)
			}
		}
		if len(paths) == 0 {
			delete(m.paths, peer)
			delete(m.selected, peer)
			delete(m.pending, peer)
			removedPeers = append(removedPeers, peer)
			continue
		}
		m.nominateLocked(peer, now)
	}
	sort.Strings(removedPeers)
	return removedPeers
}

func (m *Manager) RemoveExcept(live map[string]bool) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := make([]string, 0)
	for peer := range m.paths {
		if !live[peer] {
			delete(m.paths, peer)
			delete(m.selected, peer)
			delete(m.pending, peer)
			removed = append(removed, peer)
		}
	}
	sort.Strings(removed)
	return removed
}

func (m *Manager) Clear() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := make([]string, 0, len(m.paths))
	for peer := range m.paths {
		removed = append(removed, peer)
	}
	m.paths = make(map[string]map[string]Path)
	m.selected = make(map[string]string)
	m.pending = make(map[string]map[string]pendingProbe)
	sort.Strings(removed)
	return removed
}

func (m *Manager) nominateLocked(peer string, now time.Time) {
	paths := m.paths[peer]
	currentKey := m.selected[peer]
	current, currentOK := paths[currentKey]
	if currentOK && (current.LastSeen.IsZero() || now.Sub(current.LastSeen) > m.ttl) {
		currentOK = false
	}
	bestKey := ""
	var best Path
	for key, path := range paths {
		if path.LastSeen.IsZero() || now.Sub(path.LastSeen) > m.ttl {
			continue
		}
		path.Score = score(path)
		paths[key] = path
		if bestKey == "" || path.Score < best.Score {
			bestKey, best = key, path
		}
	}
	if bestKey == "" {
		delete(m.selected, peer)
		return
	}
	if currentOK && currentKey != bestKey {
		threshold := current.Score - max(selectionMargin, current.Score*0.15)
		if best.Score >= threshold {
			return
		}
	}
	m.selected[peer] = bestKey
}

func score(path Path) float64 {
	rtt := 250.0
	if path.RTT > 0 {
		rtt = float64(path.RTT.Microseconds()) / 1000
	}
	jitter := float64(path.Jitter.Microseconds()) / 1000
	familyPenalty := 20.0
	if path.IPv6 {
		familyPenalty = 0
	}
	typePenalty := map[string]float64{"host": 0, "prflx": 5, "mapped": 10, "srflx": 15}[normalizeType(path.CandidateType)]
	return rtt + jitter + path.Loss*500 + familyPenalty + typePenalty
}

func normalizeType(value string) string {
	switch value {
	case "host", "srflx", "mapped", "prflx":
		return value
	default:
		return "prflx"
	}
}

func probeLoss(sent, acked uint64) float64 {
	if sent == 0 || acked >= sent {
		return 0
	}
	return float64(sent-acked) / float64(sent)
}

func durationEWMA(old, sample time.Duration) time.Duration {
	if old == 0 {
		return sample
	}
	return time.Duration(float64(old)*0.75 + float64(sample)*0.25)
}

func absDuration(value time.Duration) time.Duration {
	if value < 0 {
		return -value
	}
	return value
}

func addressKey(addr *net.UDPAddr) (string, *net.UDPAddr) {
	copyAddr := cloneUDPAddr(addr)
	return copyAddr.String(), copyAddr
}

func cloneUDPAddr(addr *net.UDPAddr) *net.UDPAddr {
	if addr == nil {
		return &net.UDPAddr{}
	}
	return &net.UDPAddr{IP: append(net.IP(nil), addr.IP...), Port: addr.Port, Zone: addr.Zone}
}

func copyPath(path Path) Path {
	path.Addr = cloneUDPAddr(path.Addr)
	return path
}

func isIPv6(addr *net.UDPAddr) bool {
	return addr != nil && addr.IP.To4() == nil && addr.IP.To16() != nil
}
