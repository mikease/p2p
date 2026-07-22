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
	registerRelayNode(t, registry, "room", "alice", "ticket", alice)
	if len(registry.nodes) != 0 {
		t.Fatal("rejected registration left an authorized relay endpoint behind")
	}
}

func registerRelayNode(t *testing.T, registry *Registry, room, source, token string, addr *net.UDPAddr) {
	t.Helper()
	datagram := encodeRelayPacket(t, packet.Packet{Type: packet.TypeRelayRegister, Room: room, Source: source, Token: token})
	if _, ok := registry.Handle(datagram, addr); ok {
		t.Fatal("registration unexpectedly produced a forward")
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
