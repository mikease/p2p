package relay

import (
	"context"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
	"virtual-lan/transport/packet"
)

const (
	QUICALPN             = "virtual-lan-relay/1"
	maxQUICRelayDatagram = 1200
)

type quicRegistration struct {
	conn     *quic.Conn
	room     string
	source   string
	lastSeen time.Time
	writeMu  sync.Mutex
}

func (registration *quicRegistration) write(payload []byte) error {
	registration.writeMu.Lock()
	defer registration.writeMu.Unlock()
	return registration.conn.SendDatagram(payload)
}

// QUICHub provides an encrypted, congestion-controlled, non-retransmitting
// relay using RFC 9221 QUIC datagrams. The inner packet remains protected by
// WireGuard or the existing AES-GCM envelope.
type QUICHub struct {
	mu         sync.Mutex
	authorize  func(room, source, credential string) bool
	ttl        time.Duration
	now        func() time.Time
	nodes      map[string]*quicRegistration
	rateBytes  float64
	burstBytes float64
	buckets    map[string]bandwidthBucket
}

func NewAuthorizedQUICHub(authorize func(room, source, credential string) bool, ttl time.Duration) *QUICHub {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &QUICHub{authorize: authorize, ttl: ttl, now: time.Now, nodes: make(map[string]*quicRegistration), buckets: make(map[string]bandwidthBucket)}
}

func (hub *QUICHub) SetBandwidthLimit(bytesPerSecond, burstBytes int64) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if bytesPerSecond <= 0 {
		hub.rateBytes, hub.burstBytes = 0, 0
		hub.buckets = make(map[string]bandwidthBucket)
		return
	}
	if burstBytes < 64<<10 {
		burstBytes = 64 << 10
	}
	hub.rateBytes, hub.burstBytes = float64(bytesPerSecond), float64(burstBytes)
	hub.buckets = make(map[string]bandwidthBucket)
}

func (hub *QUICHub) ServeConn(ctx context.Context, conn *quic.Conn) {
	registration := &quicRegistration{conn: conn}
	defer func() {
		hub.unregisterQUIC(registration)
		_ = conn.CloseWithError(0, "relay session closed")
	}()
	if !conn.ConnectionState().SupportsDatagrams.Remote {
		return
	}
	for {
		datagram, err := conn.ReceiveDatagram(ctx)
		if err != nil {
			return
		}
		if len(datagram) > maxQUICRelayDatagram {
			continue
		}
		value, err := packet.Decode(datagram)
		if err != nil {
			return
		}
		switch value.Type {
		case packet.TypeRelayRegister:
			if !hub.registerQUIC(registration, value) {
				return
			}
			ack, err := packet.Encode(packet.Packet{Type: packet.TypeRelayReady, Room: value.Room, Source: "relay-quic", Target: value.Source})
			if err != nil || registration.write(ack) != nil {
				return
			}
		case packet.TypeRelayData:
			target, payload, ok := hub.forwardQUIC(registration, value)
			if !ok {
				continue
			}
			if err := target.write(payload); err != nil {
				hub.unregisterQUIC(target)
				_ = target.conn.CloseWithError(1, "relay write failed")
			}
		default:
			return
		}
	}
}

func (hub *QUICHub) registerQUIC(registration *quicRegistration, value packet.Packet) bool {
	if value.Room == "" || value.Source == "" || hub.authorize == nil {
		return false
	}
	hub.mu.Lock()
	identityChanged := registration.room != "" && (registration.room != value.Room || registration.source != value.Source)
	hub.mu.Unlock()
	if identityChanged || !hub.authorize(value.Room, value.Source, value.Token) {
		return false
	}
	now := hub.now()
	key := nodeKey(value.Room, value.Source)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	registration.room, registration.source, registration.lastSeen = value.Room, value.Source, now
	previous := hub.nodes[key]
	hub.nodes[key] = registration
	if hub.rateBytes > 0 {
		if _, exists := hub.buckets[key]; !exists {
			hub.buckets[key] = bandwidthBucket{tokens: hub.burstBytes, updated: now}
		}
	}
	if previous != nil && previous != registration {
		_ = previous.conn.CloseWithError(2, "replaced by a newer relay session")
	}
	return true
}

func (hub *QUICHub) forwardQUIC(source *quicRegistration, value packet.Packet) (*quicRegistration, []byte, bool) {
	if value.Target == "" || len(value.Payload) > 64<<10 {
		return nil, nil, false
	}
	now := hub.now()
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if source.room == "" || value.Room != source.room || value.Source != source.source {
		return nil, nil, false
	}
	sourceKey := nodeKey(source.room, source.source)
	if hub.nodes[sourceKey] != source || now.Sub(source.lastSeen) > hub.ttl {
		hub.removeQUICLocked(source)
		return nil, nil, false
	}
	targetKey := nodeKey(value.Room, value.Target)
	target := hub.nodes[targetKey]
	if target == nil || now.Sub(target.lastSeen) > hub.ttl {
		if target != nil {
			hub.removeQUICLocked(target)
		}
		return nil, nil, false
	}
	if !hub.allowQUICPayloadLocked(sourceKey, len(value.Payload), now) {
		return nil, nil, false
	}
	return target, append([]byte(nil), value.Payload...), true
}

func (hub *QUICHub) unregisterQUIC(registration *quicRegistration) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.removeQUICLocked(registration)
}

func (hub *QUICHub) removeQUICLocked(registration *quicRegistration) {
	if registration == nil || registration.room == "" {
		return
	}
	key := nodeKey(registration.room, registration.source)
	if hub.nodes[key] == registration {
		delete(hub.nodes, key)
		delete(hub.buckets, key)
	}
}

func (hub *QUICHub) allowQUICPayloadLocked(key string, size int, now time.Time) bool {
	if hub.rateBytes <= 0 {
		return true
	}
	bucket, exists := hub.buckets[key]
	if !exists {
		bucket = bandwidthBucket{tokens: hub.burstBytes, updated: now}
	}
	if elapsed := now.Sub(bucket.updated).Seconds(); elapsed > 0 {
		bucket.tokens += elapsed * hub.rateBytes
		if bucket.tokens > hub.burstBytes {
			bucket.tokens = hub.burstBytes
		}
	}
	bucket.updated = now
	if float64(size) > bucket.tokens {
		hub.buckets[key] = bucket
		return false
	}
	bucket.tokens -= float64(size)
	hub.buckets[key] = bucket
	return true
}
