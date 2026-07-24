package relay

import (
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/transport/packet"
)

const maxWebSocketRelayFrame = 128 << 10

type webSocketRegistration struct {
	conn     *websocket.Conn
	room     string
	source   string
	lastSeen time.Time
	writeMu  sync.Mutex
}

func (registration *webSocketRegistration) write(payload []byte) error {
	registration.writeMu.Lock()
	defer registration.writeMu.Unlock()
	_ = registration.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.Message.Send(registration.conn, payload)
}

// WebSocketHub provides the HTTPS/WSS relay fallback. It deliberately uses
// the same authenticated envelopes and encrypted inner packets as the UDP
// relay, so switching transports does not change the tunnel security model.
type WebSocketHub struct {
	mu         sync.Mutex
	authorize  func(room, source, credential string) bool
	ttl        time.Duration
	now        func() time.Time
	nodes      map[string]*webSocketRegistration
	rateBytes  float64
	burstBytes float64
	buckets    map[string]bandwidthBucket
}

func NewAuthorizedWebSocketHub(authorize func(room, source, credential string) bool, ttl time.Duration) *WebSocketHub {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &WebSocketHub{
		authorize: authorize,
		ttl:       ttl,
		now:       time.Now,
		nodes:     make(map[string]*webSocketRegistration),
		buckets:   make(map[string]bandwidthBucket),
	}
}

func (hub *WebSocketHub) SetBandwidthLimit(bytesPerSecond, burstBytes int64) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if bytesPerSecond <= 0 {
		hub.rateBytes = 0
		hub.burstBytes = 0
		hub.buckets = make(map[string]bandwidthBucket)
		return
	}
	if burstBytes < 64<<10 {
		burstBytes = 64 << 10
	}
	hub.rateBytes = float64(bytesPerSecond)
	hub.burstBytes = float64(burstBytes)
	hub.buckets = make(map[string]bandwidthBucket)
}

// Serve accepts one WebSocket relay session. A session must register before
// it can send data, and every later frame remains scoped to the same room and
// source identity.
func (hub *WebSocketHub) Serve(conn *websocket.Conn) {
	conn.PayloadType = websocket.BinaryFrame
	conn.MaxPayloadBytes = maxWebSocketRelayFrame
	registration := &webSocketRegistration{conn: conn}
	defer func() {
		hub.unregister(registration)
		_ = conn.Close()
	}()

	for {
		_ = conn.SetReadDeadline(time.Now().Add(hub.ttl + 10*time.Second))
		var datagram []byte
		if err := websocket.Message.Receive(conn, &datagram); err != nil {
			return
		}
		value, err := packet.Decode(datagram)
		if err != nil {
			return
		}
		switch value.Type {
		case packet.TypeRelayRegister:
			if !hub.register(registration, value) {
				return
			}
			ack, err := packet.Encode(packet.Packet{
				Type: packet.TypeRelayReady, Room: value.Room, Source: "relay-wss", Target: value.Source,
			})
			if err != nil || registration.write(ack) != nil {
				return
			}
		case packet.TypeRelayData:
			target, payload, ok := hub.forward(registration, value)
			if !ok {
				continue
			}
			if err := target.write(payload); err != nil {
				hub.unregister(target)
				_ = target.conn.Close()
			}
		default:
			return
		}
	}
}

func (hub *WebSocketHub) register(registration *webSocketRegistration, value packet.Packet) bool {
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
	if registration.room != "" && (registration.room != value.Room || registration.source != value.Source) {
		return false
	}
	registration.room = value.Room
	registration.source = value.Source
	registration.lastSeen = now
	previous := hub.nodes[key]
	hub.nodes[key] = registration
	if hub.rateBytes > 0 {
		if _, exists := hub.buckets[key]; !exists {
			hub.buckets[key] = bandwidthBucket{tokens: hub.burstBytes, updated: now}
		}
	}
	if previous != nil && previous != registration {
		_ = previous.conn.Close()
	}
	return true
}

func (hub *WebSocketHub) forward(source *webSocketRegistration, value packet.Packet) (*webSocketRegistration, []byte, bool) {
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
		hub.removeLocked(source)
		return nil, nil, false
	}
	targetKey := nodeKey(value.Room, value.Target)
	target := hub.nodes[targetKey]
	if target == nil || now.Sub(target.lastSeen) > hub.ttl {
		if target != nil {
			hub.removeLocked(target)
		}
		return nil, nil, false
	}
	if !hub.allowPayloadLocked(sourceKey, len(value.Payload), now) {
		return nil, nil, false
	}
	return target, append([]byte(nil), value.Payload...), true
}

func (hub *WebSocketHub) unregister(registration *webSocketRegistration) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.removeLocked(registration)
}

func (hub *WebSocketHub) removeLocked(registration *webSocketRegistration) {
	if registration == nil || registration.room == "" {
		return
	}
	key := nodeKey(registration.room, registration.source)
	if hub.nodes[key] == registration {
		delete(hub.nodes, key)
		delete(hub.buckets, key)
	}
}

func (hub *WebSocketHub) allowPayloadLocked(key string, size int, now time.Time) bool {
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
