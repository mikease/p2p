package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/client/device"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
)

func TestDesktopSetupCreateRoomAndBootstrap(t *testing.T) {
	store, err := social.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	tickets, err := ticket.New(strings.Repeat("d", 32), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	remoteMux := http.NewServeMux()
	(&social.API{Store: store, DeploymentToken: "server-secret", Tickets: tickets, Events: social.NewEventHub()}).Register(remoteMux)
	remote := httptest.NewServer(remoteMux)
	defer remote.Close()

	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	localMux := http.NewServeMux()
	desktop.registerAPI(localMux)

	setup := map[string]string{
		"coordinator_url":  remote.URL,
		"stun":             "stun.example.test:3478",
		"relay":            "relay.example.test:3479",
		"deployment_token": "server-secret",
		"username":         "alice_player",
		"display_name":     "Alice",
		"tun_name":         "VirtualLAN-Test",
	}
	response := localJSONRequest(t, localMux, http.MethodPost, "/api/setup", setup)
	if response.Code != http.StatusOK {
		t.Fatalf("setup status=%d body=%s", response.Code, response.Body.String())
	}

	response = localJSONRequest(t, localMux, http.MethodPost, "/api/rooms", map[string]string{"name": "Weekend Game"})
	if response.Code != http.StatusOK {
		t.Fatalf("create room status=%d body=%s", response.Code, response.Body.String())
	}
	var room social.RoomView
	if err := json.NewDecoder(response.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	if room.Name != "Weekend Game" || len(room.InviteCode) != 8 {
		t.Fatalf("unexpected room: %#v", room)
	}
	identity, err := device.LoadOrCreate(filepath.Join(desktop.configDir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	signed, supported, err := desktop.issueRoomTicket(context.Background(), room.ID, identity.NodeID(), identity.PublicKey())
	if err != nil || !supported {
		t.Fatalf("issue room ticket: supported=%v err=%v", supported, err)
	}
	if _, err := tickets.Verify(signed.Token, room.ID, identity.NodeID()); err != nil {
		t.Fatalf("desktop received invalid room ticket: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil)
	response = httptest.NewRecorder()
	localMux.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	var bootstrap bootstrapResponse
	if err := json.NewDecoder(response.Body).Decode(&bootstrap); err != nil {
		t.Fatal(err)
	}
	if bootstrap.SetupRequired || bootstrap.Snapshot == nil || len(bootstrap.Snapshot.Rooms) != 1 || bootstrap.Snapshot.Rooms[0].ID != room.ID {
		t.Fatalf("unexpected bootstrap: %#v", bootstrap)
	}
	localServer := httptest.NewServer(localMux)
	defer localServer.Close()
	eventURL := "ws" + strings.TrimPrefix(localServer.URL, "http") + "/api/events"
	eventConnection, err := websocket.Dial(eventURL, "", localServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer eventConnection.Close()
	time.Sleep(100 * time.Millisecond)
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/rooms/message", map[string]string{
		"room_id": room.ID, "client_id": "desktop-client-0001", "text": "hello desktop",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("desktop chat send status=%d body=%s", response.Code, response.Body.String())
	}
	_ = eventConnection.SetReadDeadline(time.Now().Add(2 * time.Second))
	var event social.Event
	if err := websocket.JSON.Receive(eventConnection, &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "chat_message" || event.Message == nil || event.Message.Text != "hello desktop" {
		t.Fatalf("unexpected desktop event: %#v", event)
	}
	response = localJSONRequest(t, localMux, http.MethodGet, "/api/rooms/messages?room_id="+url.QueryEscape(room.ID), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("desktop chat history status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := store.RevokeUserSessions("alice_player"); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil)
	response = httptest.NewRecorder()
	localMux.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("revoked bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	bootstrap = bootstrapResponse{}
	if err := json.NewDecoder(response.Body).Decode(&bootstrap); err != nil {
		t.Fatal(err)
	}
	if !bootstrap.SetupRequired {
		t.Fatalf("revoked desktop session did not return to setup: %#v", bootstrap)
	}
}

func TestDesktopSetupRejectsNonHTTPServer(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	desktop.registerAPI(mux)
	for _, coordinatorURL := range []string{"coordinator.local", "file:///tmp/server", "ftp://coordinator.local"} {
		response := localJSONRequest(t, mux, http.MethodPost, "/api/setup", map[string]string{
			"coordinator_url": coordinatorURL,
			"username":        "alice_player",
			"display_name":    "Alice",
		})
		if response.Code != http.StatusBadRequest {
			t.Fatalf("url=%q status=%d body=%s", coordinatorURL, response.Code, response.Body.String())
		}
	}
}

func TestLocalOnlyRejectsRemoteAndForeignOrigin(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	handler := desktop.localOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.10:4567"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("remote request status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "127.0.0.1:4567"
	request.Header.Set("Origin", "https://example.test")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("foreign origin status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "127.0.0.1:4567"
	request.Header.Set("Origin", "http://127.0.0.1:8188")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("local origin status=%d", response.Code)
	}
}

func TestClientLogTrackingUsesLiveDirectPeerSet(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.scanClient(strings.NewReader(strings.Join([]string{
		"WireGuard ready: adapter=VirtualLAN address=10.231.0.2 network=10.231.0.0/16 mtu=1100",
		"direct path established: peer=bob addr=192.0.2.2:1000",
		"direct path established: peer=bob addr=192.0.2.2:1000",
		"direct path established: peer=charlie addr=192.0.2.3:1000",
		"direct path expired: peer=bob fallback=relay",
	}, "\n")))

	_, network := desktop.stateSnapshot()
	if network.Status != "connected" || network.VirtualIP != "10.231.0.2" || network.DirectPeers != 1 {
		t.Fatalf("unexpected network state: %#v", network)
	}
}

func TestClientLogReportsAdapterFailure(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.scanClient(strings.NewReader("client: start virtual adapter: open Wintun: access denied\n"))
	_, network := desktop.stateSnapshot()
	if network.Status != "error" || !strings.Contains(network.LastError, "Wintun") {
		t.Fatalf("unexpected network failure state: %#v", network)
	}
}

func TestRoomTicketFileCanBeAtomicallyReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "room-ticket.txt")
	if err := writeRoomTicket(path, "first-ticket"); err != nil {
		t.Fatal(err)
	}
	if err := writeRoomTicket(path, "second-ticket"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "second-ticket" {
		t.Fatalf("ticket file=%q; want replacement", data)
	}
}

func localJSONRequest(t *testing.T, handler http.Handler, method, path string, value any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
