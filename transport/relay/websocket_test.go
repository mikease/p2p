package relay

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/transport/packet"
)

func TestWebSocketRelayRegistersAndForwardsEncryptedInnerPacket(t *testing.T) {
	hub := NewAuthorizedWebSocketHub(func(room, source, credential string) bool {
		return room == "room" && credential == "ticket-"+source
	}, 30*time.Second)
	server := httptest.NewServer(websocket.Handler(hub.Serve))
	defer server.Close()

	alice := dialRelayWebSocket(t, server.URL)
	defer alice.Close()
	bob := dialRelayWebSocket(t, server.URL)
	defer bob.Close()
	registerWebSocketNode(t, alice, "alice")
	registerWebSocketNode(t, bob, "bob")

	inner := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeData, Room: "room", Source: "alice", Target: "bob", Payload: []byte("encrypted"),
	})
	outer := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayData, Room: "room", Source: "alice", Target: "bob", Payload: inner,
	})
	if err := websocket.Message.Send(alice, outer); err != nil {
		t.Fatal(err)
	}
	_ = bob.SetReadDeadline(time.Now().Add(time.Second))
	var received []byte
	if err := websocket.Message.Receive(bob, &received); err != nil {
		t.Fatal(err)
	}
	if string(received) != string(inner) {
		t.Fatalf("forwarded packet changed: got=%x want=%x", received, inner)
	}
}

func TestWebSocketRelayRejectsIdentityChangeOnRegisteredConnection(t *testing.T) {
	hub := NewAuthorizedWebSocketHub(func(_, _, credential string) bool { return credential == "valid" }, 30*time.Second)
	server := httptest.NewServer(websocket.Handler(hub.Serve))
	defer server.Close()
	client := dialRelayWebSocket(t, server.URL)
	defer client.Close()

	registration := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayRegister, Room: "room", Source: "alice", Token: "valid",
	})
	if err := websocket.Message.Send(client, registration); err != nil {
		t.Fatal(err)
	}
	receiveRelayReady(t, client, "alice")
	changed := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayRegister, Room: "room", Source: "mallory", Token: "valid",
	})
	if err := websocket.Message.Send(client, changed); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	var response []byte
	if err := websocket.Message.Receive(client, &response); err == nil {
		t.Fatal("identity-changing registration unexpectedly kept the connection open")
	}
}

func dialRelayWebSocket(t *testing.T, httpURL string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http")
	client, err := websocket.Dial(wsURL, "", httpURL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func registerWebSocketNode(t *testing.T, client *websocket.Conn, source string) {
	t.Helper()
	registration := encodeRelayPacket(t, packet.Packet{
		Type: packet.TypeRelayRegister, Room: "room", Source: source, Token: "ticket-" + source,
	})
	if err := websocket.Message.Send(client, registration); err != nil {
		t.Fatal(err)
	}
	receiveRelayReady(t, client, source)
}

func receiveRelayReady(t *testing.T, client *websocket.Conn, target string) {
	t.Helper()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	var response []byte
	if err := websocket.Message.Receive(client, &response); err != nil {
		t.Fatal(err)
	}
	value, err := packet.Decode(response)
	if err != nil || value.Type != packet.TypeRelayReady || value.Target != target {
		t.Fatalf("unexpected relay acknowledgement: packet=%#v err=%v", value, err)
	}
}
