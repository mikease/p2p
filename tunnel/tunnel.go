// Package tunnel defines the boundary between operating-system packet devices
// and the encrypted virtual network data plane.
package tunnel

import "context"

// Device exchanges layer-3 packets with an operating-system virtual adapter.
type Device interface {
	ReadPacket(ctx context.Context, dst []byte) (int, error)
	WritePacket(ctx context.Context, packet []byte) error
	Close() error
}

// SecureTransport authenticates control messages and fanout IP packets. The
// WireGuard engine handles ordinary unicast IP traffic. Implementations must
// never expose private device keys to the coordinator or relay.
type SecureTransport interface {
	Seal(peerID string, packet []byte) ([]byte, error)
	Open(peerID string, sealed []byte) ([]byte, error)
}
