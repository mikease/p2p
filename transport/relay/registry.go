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

type bandwidthBucket struct {
	tokens  float64
	updated time.Time
}

type Registry struct {
	mu         sync.Mutex
	authorize  func(room, source, credential string) bool
	ttl        time.Duration
	now        func() time.Time
	nodes      map[string]registration
	rateBytes  float64
	burstBytes float64
	buckets    map[string]bandwidthBucket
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
	return &Registry{
		authorize: authorize, ttl: ttl, now: time.Now, nodes: make(map[string]registration),
		buckets: make(map[string]bandwidthBucket),
	}
}

// SetBandwidthLimit configures a per-registered-node relay payload limit.
// A non-positive rate disables limiting. Direct P2P traffic never reaches this
// registry and is therefore unaffected.
func (r *Registry) SetBandwidthLimit(bytesPerSecond, burstBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if bytesPerSecond <= 0 {
		r.rateBytes = 0
		r.burstBytes = 0
		r.buckets = make(map[string]bandwidthBucket)
		return
	}
	if burstBytes < 64<<10 {
		burstBytes = 64 << 10
	}
	r.rateBytes = float64(bytesPerSecond)
	r.burstBytes = float64(burstBytes)
	r.buckets = make(map[string]bandwidthBucket)
}

// Handle consumes one outer relay datagram. Accepted registrations return a
// small acknowledgement to the source endpoint. Relay data is accepted only
// from the endpoint most recently registered for that room and source.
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
			delete(r.buckets, key)
			r.mu.Unlock()
			return Forward{}, false
		}
		copyAddr := *remote
		r.mu.Lock()
		r.nodes[key] = registration{addr: &copyAddr, lastSeen: now}
		if r.rateBytes > 0 {
			if _, exists := r.buckets[key]; !exists {
				r.buckets[key] = bandwidthBucket{tokens: r.burstBytes, updated: now}
			}
		}
		r.mu.Unlock()
		ack, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayReady, Room: p.Room, Source: "relay", Target: p.Source,
		})
		if err != nil {
			return Forward{}, false
		}
		return Forward{Payload: ack, Target: &copyAddr}, true
	}
	if p.Type != packet.TypeRelayData || p.Target == "" || len(p.Payload) > 64<<10 {
		return Forward{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	source, ok := r.nodes[key]
	if !ok || now.Sub(source.lastSeen) > r.ttl {
		delete(r.nodes, key)
		delete(r.buckets, key)
		return Forward{}, false
	}
	if !sameUDPAddr(source.addr, remote) {
		return Forward{}, false
	}
	targetKey := nodeKey(p.Room, p.Target)
	target, ok := r.nodes[targetKey]
	if !ok || now.Sub(target.lastSeen) > r.ttl {
		delete(r.nodes, targetKey)
		delete(r.buckets, targetKey)
		return Forward{}, false
	}
	if !r.allowPayloadLocked(key, len(p.Payload), now) {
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
			delete(r.buckets, key)
			removed = append(removed, key)
		}
	}
	sort.Strings(removed)
	return removed
}

func (r *Registry) allowPayloadLocked(key string, size int, now time.Time) bool {
	if r.rateBytes <= 0 {
		return true
	}
	bucket, exists := r.buckets[key]
	if !exists {
		bucket = bandwidthBucket{tokens: r.burstBytes, updated: now}
	}
	if elapsed := now.Sub(bucket.updated).Seconds(); elapsed > 0 {
		bucket.tokens += elapsed * r.rateBytes
		if bucket.tokens > r.burstBytes {
			bucket.tokens = r.burstBytes
		}
	}
	bucket.updated = now
	if float64(size) > bucket.tokens {
		r.buckets[key] = bucket
		return false
	}
	bucket.tokens -= float64(size)
	r.buckets[key] = bucket
	return true
}

func nodeKey(room, source string) string { return room + "\x00" + source }

func sameUDPAddr(first, second *net.UDPAddr) bool {
	return first != nil && second != nil && first.Port == second.Port && first.IP.Equal(second.IP)
}
