package integration_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"virtual-lan/client/routing"
	"virtual-lan/control/protocol"
	"virtual-lan/tunnel"
	"virtual-lan/tunnel/memory"
	"virtual-lan/tunnel/secure"
)

type encryptedFrame struct {
	source string
	target string
	data   []byte
}

func TestEncryptedBroadcastFanoutPath(t *testing.T) {
	testEncryptedFanoutPath(t, ipv4Packet([4]byte{10, 231, 0, 1}, [4]byte{10, 231, 0, 255}))
}

func TestEncryptedMinecraftLANMulticastFanoutPath(t *testing.T) {
	testEncryptedFanoutPath(t, minecraftLANAnnouncement([4]byte{10, 231, 0, 1}, 25565))
}

func testEncryptedFanoutPath(t *testing.T, want []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	aliceKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	aliceCrypto, _ := secure.New(aliceKey, "alice", "room")
	bobCrypto, _ := secure.New(bobKey, "bob", "room")
	_ = aliceCrypto.UpdatePeer("bob", publicKey(bobKey))
	_ = bobCrypto.UpdatePeer("alice", publicKey(aliceKey))

	aliceRoutes := routing.New()
	bobRoutes := routing.New()
	_ = aliceRoutes.Update("10.231.0.1", "10.231.0.0/24", []protocol.Peer{{NodeID: "bob", VirtualIP: "10.231.0.2"}})
	_ = bobRoutes.Update("10.231.0.2", "10.231.0.0/24", []protocol.Peer{{NodeID: "alice", VirtualIP: "10.231.0.1"}})
	aliceTUN := memory.New(1)
	bobTUN := memory.New(1)
	wire := make(chan encryptedFrame, 1)

	go func() {
		_ = tunnel.PumpOutbound(ctx, aliceTUN, aliceRoutes.Targets, func(peerID string, packet []byte) error {
			sealed, err := aliceCrypto.Seal(peerID, packet)
			if err == nil {
				wire <- encryptedFrame{source: "alice", target: peerID, data: sealed}
			}
			return err
		})
	}()
	go func() {
		select {
		case <-ctx.Done():
		case frame := <-wire:
			plain, err := bobCrypto.Open(frame.source, frame.data)
			if err == nil && frame.target == "bob" && bobRoutes.ValidateSource(frame.source, plain) {
				_ = bobTUN.WritePacket(ctx, plain)
			}
		}
	}()

	if err := aliceTUN.InjectOutbound(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := bobTUN.ReceiveInbound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("virtual packet changed in transit: got=%x want=%x", got, want)
	}
}

func minecraftLANAnnouncement(source [4]byte, gamePort uint16) []byte {
	payload := []byte("[MOTD]VirtualLAN Test[/MOTD][AD]25565[/AD]")
	packet := make([]byte, 20+8+len(payload))
	packet[0] = 0x45
	packet[2], packet[3] = byte(len(packet)>>8), byte(len(packet))
	packet[8] = 1
	packet[9] = 17
	copy(packet[12:16], source[:])
	copy(packet[16:20], []byte{224, 0, 2, 60})
	packet[20], packet[21] = byte(gamePort>>8), byte(gamePort)
	packet[22], packet[23] = 0x11, 0x5d // UDP destination port 4445.
	udpLength := 8 + len(payload)
	packet[24], packet[25] = byte(udpLength>>8), byte(udpLength)
	copy(packet[28:], payload)
	return packet
}

func publicKey(key *ecdh.PrivateKey) string {
	return base64.RawStdEncoding.EncodeToString(key.PublicKey().Bytes())
}

func ipv4Packet(source, destination [4]byte) []byte {
	p := make([]byte, 20)
	p[0] = 0x45
	p[2], p[3] = 0, 20
	copy(p[12:16], source[:])
	copy(p[16:20], destination[:])
	return p
}
