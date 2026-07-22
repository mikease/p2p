// Package relay contains the authenticated UDP relay registry. It is kept
// separate from the command so registration, expiry, and forwarding rules can
// be tested without starting a process.
package relay

import (
	"crypto/subtle"
	"net"
	"sort"
	"sync"
	"time"

	"virtual-lan/transport/packet"
)

type registration struct {
	addr     *net.UDPAddr
	lastSeen time.Time
}

type Forward struct {
	Payload []byte
	Target  *net.UDPAddr
}

type Registry struct {
	mu        sync.Mutex
	authorize func(room, source, credential string) bool
	ttl       time.Duration
	now       func() time.Time
	nodes     map[string]registration
}

func NewRegistry(token string, ttl time.Duration) *Registry {
	return NewAuthorizedRegistry(func(_, _, credential string) bool {
		if token == "" {
			return true
		}
		return subtle.ConstantTimeCompare([]byte(credential), []byte(token)) == 1
	}, ttl)
}

func NewAuthorizedRegistry(authorize func(room, source, credential string) bool, ttl time.Duration) *Registry {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Registry{authorize: authorize, ttl: ttl, now: time.Now, nodes: make(map[string]registration)}
}

// Handle consumes one outer relay datagram. Registration packets update the
// source endpoint and return no forward. Relay data is accepted only from the
// endpoint most recently registered for that room and source.
func (r *Registry) Handle(datagram []byte, remote *net.UDPAddr) (Forward, bool) {
	if remote == nil {
		return Forward{}, false
	}
	p, err := packet.Decode(datagram)
	if err != nil {
		return Forward{}, false
	}
	now := r.now()
	key := nodeKey(p.Room, p.Source)

	if p.Type == packet.TypeRelayRegister {
		if r.authorize == nil || !r.authorize(p.Room, p.Source, p.Token) {
			r.mu.Lock()
			delete(r.nodes, key)
			r.mu.Unlock()
			return Forward{}, false
		}
		copyAddr := *remote
		r.mu.Lock()
		r.nodes[key] = registration{addr: &copyAddr, lastSeen: now}
		r.mu.Unlock()
		return Forward{}, false
	}
	if p.Type != packet.TypeRelayData || p.Target == "" || len(p.Payload) > 64<<10 {
		return Forward{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	source, ok := r.nodes[key]
	if !ok || now.Sub(source.lastSeen) > r.ttl {
		delete(r.nodes, key)
		return Forward{}, false
	}
	if !sameUDPAddr(source.addr, remote) {
		return Forward{}, false
	}
	targetKey := nodeKey(p.Room, p.Target)
	target, ok := r.nodes[targetKey]
	if !ok || now.Sub(target.lastSeen) > r.ttl {
		delete(r.nodes, targetKey)
		return Forward{}, false
	}
	copyTarget := *target.addr
	return Forward{Payload: append([]byte(nil), p.Payload...), Target: &copyTarget}, true
}

// Prune removes expired endpoint registrations and returns their stable keys.
func (r *Registry) Prune() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	removed := make([]string, 0)
	for key, value := range r.nodes {
		if now.Sub(value.lastSeen) > r.ttl {
			delete(r.nodes, key)
			removed = append(removed, key)
		}
	}
	sort.Strings(removed)
	return removed
}

func nodeKey(room, source string) string { return room + "\x00" + source }

func sameUDPAddr(first, second *net.UDPAddr) bool {
	return first != nil && second != nil && first.Port == second.Port && first.IP.Equal(second.IP)
}
