package relaypath

import (
	"math"
	"testing"
	"time"
)

func TestParseLegacyAndRegionalRelayEndpoints(t *testing.T) {
	endpoints, err := Parse("192.0.2.10:3479, quic://relay.example:3480?region=cn-east&id=east-quic, wss://relay.example/v1/relay?region=cn-east&priority=20")
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 3 {
		t.Fatalf("endpoints=%#v", endpoints)
	}
	if endpoints[0].Transport != TransportUDP || endpoints[0].Address != "192.0.2.10:3479" {
		t.Fatalf("legacy endpoint=%#v", endpoints[0])
	}
	if endpoints[1].Transport != TransportQUIC || endpoints[1].ID != "east-quic" || endpoints[1].Region != "cn-east" {
		t.Fatalf("QUIC endpoint=%#v", endpoints[1])
	}
	if endpoints[2].Address != "wss://relay.example/v1/relay" || endpoints[2].Priority != 20 {
		t.Fatalf("WSS endpoint=%#v", endpoints[2])
	}
}

func TestManagerScoresRTTJitterLossAndTransport(t *testing.T) {
	now := time.Unix(100, 0)
	m := New([]Endpoint{
		{ID: "slow-udp", Transport: TransportUDP},
		{ID: "fast-quic", Transport: TransportQUIC},
		{ID: "wss", Transport: TransportWSS},
	}, 12*time.Second)
	for _, sample := range []struct {
		id  string
		rtt time.Duration
	}{{"slow-udp", 90 * time.Millisecond}, {"fast-quic", 20 * time.Millisecond}, {"wss", 20 * time.Millisecond}} {
		m.Probe(sample.id, now)
		m.Ack(sample.id, now.Add(sample.rtt))
	}
	best, ok := m.Best(now.Add(100 * time.Millisecond))
	if !ok || best.ID != "fast-quic" {
		t.Fatalf("best=%#v ok=%v snapshots=%#v", best, ok, m.Snapshot(now.Add(100*time.Millisecond)))
	}
	if snapshots := m.Snapshot(now.Add(13 * time.Second)); len(snapshots) != 3 || !math.IsInf(snapshots[0].Score, 1) {
		t.Fatalf("expired snapshots=%#v", snapshots)
	}
}

func TestManagerRejectsUnknownAck(t *testing.T) {
	m := New(nil, time.Second)
	if _, ok := m.Ack("missing", time.Now()); ok {
		t.Fatal("unknown relay acknowledgement was accepted")
	}
}

func TestManagerUsesHysteresisAndFailsOverWhenSelectedPathExpires(t *testing.T) {
	now := time.Unix(200, 0)
	m := New([]Endpoint{
		{ID: "primary", Transport: TransportUDP},
		{ID: "challenger", Transport: TransportUDP},
	}, 12*time.Second)
	m.Probe("primary", now)
	m.Ack("primary", now.Add(20*time.Millisecond))
	m.Probe("challenger", now)
	m.Ack("challenger", now.Add(25*time.Millisecond))
	if best, ok := m.Best(now.Add(30 * time.Millisecond)); !ok || best.ID != "primary" {
		t.Fatalf("initial best=%#v ok=%v", best, ok)
	}

	// A small measurement advantage must not oscillate the active path.
	m.Probe("challenger", now.Add(time.Second))
	m.Ack("challenger", now.Add(time.Second+5*time.Millisecond))
	if best, ok := m.Best(now.Add(2 * time.Second)); !ok || best.ID != "primary" {
		t.Fatalf("hysteresis best=%#v ok=%v", best, ok)
	}

	// Once the selected path becomes stale, the healthy path takes over.
	m.Probe("challenger", now.Add(13*time.Second))
	m.Ack("challenger", now.Add(13*time.Second+5*time.Millisecond))
	if best, ok := m.Best(now.Add(14 * time.Second)); !ok || best.ID != "challenger" {
		t.Fatalf("failover best=%#v ok=%v snapshots=%#v", best, ok, m.Snapshot(now.Add(14*time.Second)))
	}
}

func TestParseRejectsUnsafeOrAmbiguousEndpoints(t *testing.T) {
	for _, value := range []string{"http://relay.example/v1/relay", "ws://relay.example/v1/relay", "wss://relay.example", "quic://relay.example", "udp://relay.example:3479?priority=bad"} {
		if _, err := Parse(value); err == nil {
			t.Fatalf("Parse(%q) succeeded", value)
		}
	}
}

func TestParseAllowsInsecureWebSocketOnlyForLoopbackTests(t *testing.T) {
	endpoints, err := Parse("ws://127.0.0.1:18081/v1/relay?id=local-ws")
	if err != nil || len(endpoints) != 1 || endpoints[0].Transport != TransportWSS || endpoints[0].Address != "ws://127.0.0.1:18081/v1/relay" {
		t.Fatalf("endpoints=%#v err=%v", endpoints, err)
	}
}
