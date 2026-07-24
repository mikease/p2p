package relay

import (
	"net"
	"strings"
	"testing"
	"time"

	"virtual-lan/control/ticket"
	"virtual-lan/transport/packet"
)

func TestRegisteredSourceCanForwardToRegisteredTarget(t *testing.T) {
	registry := NewRegistry("secret", 30*time.Second)
	alice := &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000}
	bob := &net.UDPAddr{IP: net.ParseIP("192.0.2.11"), Port: 2000}
	registerRelayNode(t, registry, "room", "alice", "secret", alice)
	registerRelayNode(t, registry, "room", "bob", "secret", bob)

	datagram := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayData, Room: "room", Source: "alice", Target: "bob",
		Payload: []byte("encrypted-inner-packet"),
	})
	forward, ok := registry.Handle(datagram, alice)
	if !ok || !sameUDPAddr(forward.Target, bob) || string(forward.Payload) != "encrypted-inner-packet" {
		t.Fatalf("unexpected relay result: ok=%v forward=%#v", ok, forward)
	}
}

func TestRelayRejectsUnregisteredOrMismatchedSource(t *testing.T) {
	registry := NewRegistry("secret", 30*time.Second)
	alice := &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000}
	attacker := &net.UDPAddr{IP: net.ParseIP("192.0.2.99"), Port: 9000}
	bob := &net.UDPAddr{IP: net.ParseIP("192.0.2.11"), Port: 2000}
	registerRelayNode(t, registry, "room", "alice", "secret", alice)
	registerRelayNode(t, registry, "room", "bob", "secret", bob)
	datagram := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayData, Room: "room", Source: "alice", Target: "bob",
		Payload: []byte("payload"),
	})
	if _, ok := registry.Handle(datagram, attacker); ok {
		t.Fatal("relay accepted data from an endpoint not registered for the source")
	}
}

func TestRelayRegistrationExpires(t *testing.T) {
	registry := NewRegistry("secret", 10*time.Second)
	now := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	registry.now = func() time.Time { return now }
	registerRelayNode(t, registry, "room", "alice", "secret", &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000})
	registerRelayNode(t, registry, "room", "bob", "secret", &net.UDPAddr{IP: net.ParseIP("192.0.2.11"), Port: 2000})
	now = now.Add(11 * time.Second)
	removed := registry.Prune()
	if len(removed) != 2 {
		t.Fatalf("removed=%v; want two expired registrations", removed)
	}
}

func TestRelayRegistrationRequiresTicketForSameRoomAndNode(t *testing.T) {
	manager, _ := ticket.New(strings.Repeat("r", 32), 10*time.Minute)
	registry := NewAuthorizedRegistry(func(room, source, credential string) bool {
		_, err := manager.Verify(credential, room, source)
		return err == nil
	}, 30*time.Second)
	alice := &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000}
	signed, _ := manager.Issue("room", "alice", "user-alice")
	registration := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayRegister, Room: "room", Source: "alice", Token: signed.Token,
	})
	registry.Handle(registration, alice)
	if len(registry.nodes) != 1 {
		t.Fatalf("valid scoped registration was rejected: nodes=%v", registry.nodes)
	}

	wrongScope, _ := manager.Issue("other-room", "bob", "user-bob")
	registration = encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayRegister, Room: "room", Source: "bob", Token: wrongScope.Token,
	})
	registry.Handle(registration, &net.UDPAddr{IP: net.ParseIP("192.0.2.11"), Port: 2000})
	if len(registry.nodes) != 1 {
		t.Fatalf("wrong-scope registration was accepted: nodes=%v", registry.nodes)
	}
}

func TestRejectedReregistrationRevokesExistingRelayEndpoint(t *testing.T) {
	allowed := true
	registry := NewAuthorizedRegistry(func(_, _, _ string) bool { return allowed }, 30*time.Second)
	alice := &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000}
	registerRelayNode(t, registry, "room", "alice", "ticket", alice)
	if len(registry.nodes) != 1 {
		t.Fatal("initial relay registration failed")
	}
	allowed = false
	rejected := encodeRelayPacket(t, packet.Packet{Type: packet.TypeRelayRegister, Room: "room", Source: "alice", Token: "ticket"})
	if _, acknowledged := registry.Handle(rejected, alice); acknowledged {
		t.Fatal("rejected registration was acknowledged")
	}
	if len(registry.nodes) != 0 {
		t.Fatal("rejected registration left an authorized relay endpoint behind")
	}
}

func TestRelayBandwidthLimitIsPerNodeAndRegistrationDoesNotResetBurst(t *testing.T) {
	registry := NewRegistry("secret", 30*time.Second)
	now := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	registry.now = func() time.Time { return now }
	registry.SetBandwidthLimit(100, 64<<10)
	// Override the enforced production minimum to make this deterministic and
	// exercise the bucket arithmetic with small test datagrams.
	registry.burstBytes = 100
	alice := &net.UDPAddr{IP: net.ParseIP("192.0.2.10"), Port: 1000}
	bob := &net.UDPAddr{IP: net.ParseIP("192.0.2.11"), Port: 2000}
	charlie := &net.UDPAddr{IP: net.ParseIP("192.0.2.12"), Port: 3000}
	registerRelayNode(t, registry, "room", "alice", "secret", alice)
	registerRelayNode(t, registry, "room", "bob", "secret", bob)
	registerRelayNode(t, registry, "room", "charlie", "secret", charlie)
	data := func(source, target string, payloadSize int, remote *net.UDPAddr) bool {
		datagram := encodeRelayPacket(t, packet.Packet{
			Type: packet.TypeRelayData, Room: "room", Source: source, Target: target,
			Payload: []byte(strings.Repeat("x", payloadSize)),
		})
		_, ok := registry.Handle(datagram, remote)
		return ok
	}
	if !data("alice", "bob", 60, alice) || data("alice", "bob", 60, alice) {
		t.Fatal("Alice relay bucket did not enforce its burst")
	}
	registerRelayNode(t, registry, "room", "alice", "secret", alice)
	if data("alice", "bob", 60, alice) {
		t.Fatal("relay registration reset the exhausted bandwidth burst")
	}
	if !data("charlie", "bob", 60, charlie) {
		t.Fatal("Alice bandwidth use consumed Charlie's independent bucket")
	}
	now = now.Add(time.Second)
	if !data("alice", "bob", 60, alice) {
		t.Fatal("relay bandwidth bucket did not refill")
	}
}

func registerRelayNode(t *testing.T, registry *Registry, room, source, token string, addr *net.UDPAddr) {
	t.Helper()
	datagram := encodeRelayPacket(t, packet.Packet{Type: packet.TypeRelayRegister, Room: room, Source: source, Token: token})
	ack, ok := registry.Handle(datagram, addr)
	if !ok || !sameUDPAddr(ack.Target, addr) {
		t.Fatalf("registration acknowledgement missing: ok=%v ack=%#v", ok, ack)
	}
	decoded, err := packet.Decode(ack.Payload)
	if err != nil || decoded.Type != packet.TypeRelayReady || decoded.Target != source || decoded.Room != room {
		t.Fatalf("invalid registration acknowledgement: packet=%#v err=%v", decoded, err)
	}
}

func encodeRelayPacket(t *testing.T, value packet.Packet) []byte {
	t.Helper()
	encoded, err := packet.Encode(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
