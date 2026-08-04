package icetransport

import (
	"context"
	"testing"
	"time"

	"virtual-lan/control/protocol"
)

func TestTwoPeerRFCICEConnectionAndData(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	received := make(chan string, 2)
	a, err := New(ctx, Config{NodeID: "alice", IncludeLoopback: true, OnPacket: func(_ string, data []byte) { received <- string(data) }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := New(ctx, Config{NodeID: "bob", IncludeLoopback: true, OnPacket: func(_ string, data []byte) { received <- string(data) }})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	online := time.Now()
	for ctx.Err() == nil && (!a.Connected("bob") || !b.Connected("alice")) {
		a.UpdatePeers([]protocol.Peer{{NodeID: "bob", UpdatedAt: online, ICE: offerPtr(b.Offers()["alice"])}})
		b.UpdatePeers([]protocol.Peer{{NodeID: "alice", UpdatedAt: online, ICE: offerPtr(a.Offers()["bob"])}})
		time.Sleep(20 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatalf("ICE did not connect: alice=%+v bob=%+v", a.Status(), b.Status())
	}
	if err := a.Send("bob", []byte("hello over ICE")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if got != "hello over ICE" {
			t.Fatalf("unexpected payload %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for ICE payload")
	}
}

func TestICEOffersAreTargetScopedCopies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, err := New(ctx, Config{NodeID: "alice", IncludeLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.UpdatePeers([]protocol.Peer{{NodeID: "bob", UpdatedAt: time.Now()}})
	offers := m.Offers()
	if offers["bob"].Ufrag == "" || offers["bob"].Password == "" {
		t.Fatalf("missing offer credentials: %#v", offers)
	}
	offer := offers["bob"]
	offer.Candidates = append(offer.Candidates, "mutated")
	offers["bob"] = offer
	if contains(m.Offers()["bob"].Candidates, "mutated") {
		t.Fatal("caller mutated internal offer")
	}
}

func offerPtr(value protocol.ICESession) *protocol.ICESession {
	if value.Ufrag == "" {
		return nil
	}
	return &value
}
