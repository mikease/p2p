package wireguard

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"virtual-lan/control/protocol"
	"virtual-lan/tunnel/memory"
)

func TestEnginesExchangeEncryptedIPv4Packet(t *testing.T) {
	aliceKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	aliceTUN := memory.New(4)
	bobTUN := memory.New(4)
	var aliceEngine, bobEngine *Engine

	aliceSend := func(peerID string, datagram []byte) error {
		if peerID != "bob" || bobEngine == nil {
			return nil
		}
		return bobEngine.Inject("alice", datagram)
	}
	bobSend := func(peerID string, datagram []byte) error {
		if peerID != "alice" || aliceEngine == nil {
			return nil
		}
		return aliceEngine.Inject("bob", datagram)
	}
	var err error
	aliceEngine, err = NewEngine(aliceKey, aliceTUN, "alice-tun", 1280, aliceSend, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer aliceEngine.Close()
	bobEngine, err = NewEngine(bobKey, bobTUN, "bob-tun", 1280, bobSend, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bobEngine.Close()

	if err := aliceEngine.ConfigurePeers(map[string]protocol.Peer{
		"bob": {NodeID: "bob", PublicKey: encodeWGPublic(bobKey), VirtualIP: "10.231.0.2"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := bobEngine.ConfigurePeers(map[string]protocol.Peer{
		"alice": {NodeID: "alice", PublicKey: encodeWGPublic(aliceKey), VirtualIP: "10.231.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	// The first keepalive can arrive before the remote peer configuration and
	// WireGuard then retries the handshake after five seconds.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	want := testIPv4Packet([4]byte{10, 231, 0, 1}, [4]byte{10, 231, 0, 2})
	if err := aliceTUN.InjectOutbound(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := bobTUN.ReceiveInbound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("WireGuard packet changed: got=%x want=%x", got, want)
	}
}

func encodeWGPublic(key *ecdh.PrivateKey) string {
	return base64.RawStdEncoding.EncodeToString(key.PublicKey().Bytes())
}

func testIPv4Packet(source, destination [4]byte) []byte {
	p := make([]byte, 20)
	p[0] = 0x45
	p[2], p[3] = 0, 20
	p[8] = 64
	p[9] = 1
	copy(p[12:16], source[:])
	copy(p[16:20], destination[:])
	return p
}
