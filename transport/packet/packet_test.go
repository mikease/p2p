package packet

import (
	"encoding/json"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	want := Packet{Type: TypeData, Room: "room", Source: "a", Target: "b", Payload: []byte("hello")}
	b, err := Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != want.Type || got.Room != want.Room || got.Source != want.Source || string(got.Payload) != "hello" {
		t.Fatalf("unexpected packet: %#v", got)
	}
	if string(b[:len(magic)]) != string(magic) {
		t.Fatalf("new packets should use compact format: %q", b[:len(magic)])
	}
}

func TestDecodesLegacyJSONPacket(t *testing.T) {
	want := Packet{Type: TypeData, Room: "room", Source: "a", Target: "b", Payload: []byte("hello")}
	body, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	encoded := append(append([]byte(nil), legacyMagic...), body...)
	got, err := Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != want.Type || got.Target != want.Target || string(got.Payload) != "hello" {
		t.Fatalf("unexpected legacy packet: %#v", got)
	}
}

func TestRelayEnvelopeFitsConservativeUDPPayload(t *testing.T) {
	wireGuardDatagram := make([]byte, 1032)
	inner, err := Encode(Packet{
		Type: TypeWireGuard, Room: "game-1", Source: "0123456789abcdef",
		Target: "fedcba9876543210", Payload: wireGuardDatagram,
	})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := Encode(Packet{
		Type: TypeRelayData, Room: "game-1", Source: "0123456789abcdef",
		Target: "fedcba9876543210", Token: "local-development-only", Payload: inner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(outer) > 1200 {
		t.Fatalf("relayed WireGuard envelope is %d bytes; want <= 1200", len(outer))
	}
}

func TestRejectsGarbage(t *testing.T) {
	if _, err := Decode([]byte("garbage")); err == nil {
		t.Fatal("expected invalid packet to fail")
	}
}
