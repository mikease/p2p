package pathmanager

import (
	"net"
	"sort"
	"sync"
	"time"
)

type Path struct {
	Addr     *net.UDPAddr
	LastSeen time.Time
	RTT      time.Duration
}

// Manager remembers recently validated direct paths for peers.
type Manager struct {
	mu    sync.RWMutex
	paths map[string]Path
	ttl   time.Duration
}

func New(ttl time.Duration) *Manager {
	return &Manager{paths: make(map[string]Path), ttl: ttl}
}

func (m *Manager) Observe(peer string, addr *net.UDPAddr, rtt time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	copyAddr := *addr
	m.paths[peer] = Path{Addr: &copyAddr, LastSeen: time.Now(), RTT: rtt}
}

func (m *Manager) Direct(peer string) (*net.UDPAddr, bool) {
	m.mu.RLock()
	path, ok := m.paths[peer]
	m.mu.RUnlock()
	if !ok || time.Since(path.LastSeen) > m.ttl {
		return nil, false
	}
	copyAddr := *path.Addr
	return &copyAddr, true
}

func (m *Manager) Snapshot() map[string]Path {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]Path, len(m.paths))
	for id, path := range m.paths {
		out[id] = path
	}
	return out
}

// Prune removes expired direct paths and returns their peer IDs. Callers can
// use the result to update connection state and report relay fallback.
func (m *Manager) Prune() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	removed := make([]string, 0)
	for peer, path := range m.paths {
		if now.Sub(path.LastSeen) > m.ttl {
			delete(m.paths, peer)
			removed = append(removed, peer)
		}
	}
	sort.Strings(removed)
	return removed
}

// RemoveExcept forgets paths for peers that are no longer present in the
// coordinator snapshot and returns the removed peer IDs.
func (m *Manager) RemoveExcept(live map[string]bool) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := make([]string, 0)
	for peer := range m.paths {
		if !live[peer] {
			delete(m.paths, peer)
			removed = append(removed, peer)
		}
	}
	sort.Strings(removed)
	return removed
}

// Clear forgets every direct path after the local interface or NAT mapping
// changes. The caller can immediately restart encrypted hole punching using
// the refreshed candidate set.
func (m *Manager) Clear() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := make([]string, 0, len(m.paths))
	for peer := range m.paths {
		removed = append(removed, peer)
	}
	m.paths = make(map[string]Path)
	sort.Strings(removed)
	return removed
}
