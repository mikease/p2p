package server

import (
	"errors"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"virtual-lan/control/protocol"
)

func TestHeartbeatReturnsOtherPeers(t *testing.T) {
	s := NewStore(time.Minute)
	_, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", Name: "Alice", PublicKey: "key-a"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "b", Name: "Bob", PublicKey: "key-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Peers) != 1 || got.Peers[0].NodeID != "a" {
		t.Fatalf("unexpected peers: %#v", got.Peers)
	}
	if got.VirtualIP == "" || got.Peers[0].VirtualIP == "" || got.VirtualIP == got.Peers[0].VirtualIP {
		t.Fatalf("invalid virtual IP assignment: self=%q peers=%#v", got.VirtualIP, got.Peers)
	}
}

func TestHeartbeatReturnsOnlyTargetedICEOffer(t *testing.T) {
	s := NewStore(time.Minute)
	offerForB := protocol.ICESession{Generation: "g-b", Ufrag: "u-b", Password: "p-b", Candidates: []string{"candidate-b"}}
	offerForC := protocol.ICESession{Generation: "g-c", Ufrag: "u-c", Password: "p-c", Candidates: []string{"candidate-c"}}
	_, err := s.Heartbeat(protocol.HeartbeatRequest{
		Room: "r", NodeID: "a", PublicKey: "key-a",
		ICEOffers: map[string]protocol.ICESession{"b": offerForB, "c": offerForC},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "b", PublicKey: "key-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Peers) != 1 || got.Peers[0].ICE == nil || got.Peers[0].ICE.Generation != "g-b" {
		t.Fatalf("targeted ICE offer missing: %#v", got.Peers)
	}
	if len(got.Peers[0].ICEOffers) != 0 || got.Peers[0].ICE.Password != "p-b" {
		t.Fatalf("another target's offer leaked: %#v", got.Peers[0])
	}
}

func TestVirtualIPLeaseIsStableAndPoolExhausts(t *testing.T) {
	s, err := NewStoreWithPrefix(time.Minute, netip.MustParsePrefix("10.99.0.0/30"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", PublicKey: "key-a"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", PublicKey: "key-a"})
	if err != nil {
		t.Fatal(err)
	}
	if first.VirtualIP != "10.99.0.1" || again.VirtualIP != first.VirtualIP {
		t.Fatalf("unstable lease: first=%q again=%q", first.VirtualIP, again.VirtualIP)
	}
	second, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "b", PublicKey: "key-b"})
	if err != nil || second.VirtualIP != "10.99.0.2" {
		t.Fatalf("second lease: response=%#v err=%v", second, err)
	}
	if _, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "c", PublicKey: "key-c"}); !errors.Is(err, ErrAddressPoolExhausted) {
		t.Fatalf("expected pool exhaustion, got %v", err)
	}
}

func TestHeartbeatRemovesExpiredPeers(t *testing.T) {
	s := NewStore(time.Second)
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	_, _ = s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", PublicKey: "key-a"})
	now = now.Add(2 * time.Second)
	got, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "b", PublicKey: "key-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Peers) != 0 {
		t.Fatalf("expired peer returned: %#v", got.Peers)
	}
}

func TestHeartbeatReclaimsExpiredLease(t *testing.T) {
	now := time.Date(2026, 7, 25, 0, 0, 0, 0, time.UTC)
	store, err := NewStoreWithPrefix(time.Second, netip.MustParsePrefix("10.231.0.0/30"))
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return now }
	store.leaseTTL = time.Second
	first, err := store.Heartbeat(protocol.HeartbeatRequest{Room: "room", NodeID: "first", PublicKey: "key-first"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	second, err := store.Heartbeat(protocol.HeartbeatRequest{Room: "room", NodeID: "second", PublicKey: "key-second"})
	if err != nil {
		t.Fatal(err)
	}
	if second.VirtualIP != first.VirtualIP {
		t.Fatalf("reclaimed IP=%s want %s", second.VirtualIP, first.VirtualIP)
	}
}

func TestHeartbeatRejectsLiveNodeKeyChange(t *testing.T) {
	s := NewStore(time.Minute)
	_, _ = s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", PublicKey: "key-a"})
	if _, err := s.Heartbeat(protocol.HeartbeatRequest{Room: "r", NodeID: "a", PublicKey: "key-b"}); !errors.Is(err, ErrPublicKeyConflict) {
		t.Fatalf("expected key conflict, got %v", err)
	}
}

func TestGlobalNetworkLeaseSurvivesRestartAndOfflineTTL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "leases.json")
	prefix := netip.MustParsePrefix("10.88.0.0/29")
	now := time.Date(2026, 7, 29, 0, 0, 0, 0, time.UTC)
	store, err := NewStoreWithPersistentLeases(time.Second, prefix, path)
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return now }
	store.leaseTTL = time.Second
	first, err := store.Heartbeat(protocol.HeartbeatRequest{Room: protocol.GlobalNetworkID, NodeID: "device-a", PublicKey: "key-a"})
	if err != nil {
		t.Fatal(err)
	}

	now = now.Add(48 * time.Hour)
	reloaded, err := NewStoreWithPersistentLeases(time.Second, prefix, path)
	if err != nil {
		t.Fatal(err)
	}
	reloaded.now = func() time.Time { return now }
	reloaded.leaseTTL = time.Second
	again, err := reloaded.Heartbeat(protocol.HeartbeatRequest{Room: protocol.GlobalNetworkID, NodeID: "device-a", PublicKey: "key-a"})
	if err != nil {
		t.Fatal(err)
	}
	if again.VirtualIP != first.VirtualIP {
		t.Fatalf("global lease changed across restart: first=%s again=%s", first.VirtualIP, again.VirtualIP)
	}
	second, err := reloaded.Heartbeat(protocol.HeartbeatRequest{Room: protocol.GlobalNetworkID, NodeID: "device-b", PublicKey: "key-b"})
	if err != nil || second.VirtualIP == first.VirtualIP {
		t.Fatalf("second global lease=%#v err=%v", second, err)
	}
}
