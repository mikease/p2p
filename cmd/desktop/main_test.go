package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
)

func TestNewDesktopUsesPackagedPublicNetworkDefaults(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if desktop.config.CoordinatorURL != defaultCoordinatorURL || desktop.config.STUN != defaultSTUNServers || desktop.config.Relay != defaultRelayAddress {
		t.Fatalf("unexpected packaged defaults: %#v", desktop.config)
	}
}

func TestNewDesktopMigratesKnownLegacyNetworkDefaults(t *testing.T) {
	directory := t.TempDir()
	legacy := Config{
		CoordinatorURL: "http://127.0.0.1:8080",
		STUN:           "38.76.183.75:3478",
		Relay:          "node.shuan.space:3479",
		Username:       "existing_user",
		SessionToken:   "keep-session",
	}
	encoded, _ := json.Marshal(legacy)
	if err := os.WriteFile(filepath.Join(directory, "desktop.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	desktop, err := newDesktop(directory, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if desktop.config.CoordinatorURL != defaultCoordinatorURL || desktop.config.STUN != defaultSTUNServers || desktop.config.Relay != defaultRelayAddress || desktop.config.SessionToken != "keep-session" {
		t.Fatalf("legacy configuration was not safely migrated: %#v", desktop.config)
	}
	var persisted Config
	data, err := os.ReadFile(filepath.Join(directory, "desktop.json"))
	if err != nil || json.Unmarshal(data, &persisted) != nil || persisted.STUN != defaultSTUNServers {
		t.Fatalf("migrated configuration was not persisted: config=%#v err=%v", persisted, err)
	}
}

func TestAutomaticNetworkConfigurationPreservesCustomDeployment(t *testing.T) {
	config := Config{
		CoordinatorURL: "https://custom.example.com", STUN: "203.0.113.10:3478",
		Relay: "203.0.113.10:3479", TunName: "CustomLAN",
	}
	if applyPackagedNetworkDefaults(&config) {
		t.Fatalf("custom deployment was unexpectedly rewritten: %#v", config)
	}
}

func TestPreferredRoomRestoresLastRoomAndFallsBack(t *testing.T) {
	rooms := []social.RoomView{{ID: "room-a", Name: "A"}, {ID: "room-b", Name: "B"}}
	selected, ok := preferredRoom(rooms, "room-b")
	if !ok || selected.ID != "room-b" {
		t.Fatalf("preferred room=%#v ok=%v", selected, ok)
	}
	selected, ok = preferredRoom(rooms, "missing")
	if !ok || selected.ID != "room-a" {
		t.Fatalf("fallback room=%#v ok=%v", selected, ok)
	}
	if _, ok := preferredRoom(nil, "room-a"); ok {
		t.Fatal("empty room list reported an automatic network target")
	}
}

func TestRememberLastRoomPersistsApplicationNetworkTarget(t *testing.T) {
	directory := t.TempDir()
	desktop := &Desktop{
		configDir:  directory,
		configPath: filepath.Join(directory, "desktop.json"),
		config:     Config{CoordinatorURL: defaultCoordinatorURL, TunName: "VirtualLAN"},
	}
	desktop.rememberLastRoom("room-b")
	data, err := os.ReadFile(desktop.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.LastRoomID != "room-b" {
		t.Fatalf("last room=%q", saved.LastRoomID)
	}
}

func TestLegacyChatEnvelopeMismatchDetection(t *testing.T) {
	for _, test := range []struct {
		name    string
		err     error
		matches bool
	}{
		{name: "old coordinator envelope validation", err: errors.New("服务器返回 400 Bad Request: invalid input"), matches: true},
		{name: "authentication failure", err: errors.New("服务器返回 401 Unauthorized: unauthorized")},
		{name: "unrelated bad request", err: errors.New("服务器返回 400 Bad Request: message rate limited")},
		{name: "no error", err: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isLegacyChatEnvelopeMismatch(test.err); got != test.matches {
				t.Fatalf("isLegacyChatEnvelopeMismatch(%v)=%v want %v", test.err, got, test.matches)
			}
		})
	}
}

func TestDesktopSetupCreateRoomAndBootstrap(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, err := social.NewStore(statePath)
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
		"coordinator_url": remote.URL,
		"stun":            "stun.example.test:3478",
		"relay":           "relay.example.test:3479",
		"username":        "alice_player",
		"mode":            "register",
		"password":        "correct-horse-2026",
		"tun_name":        "VirtualLAN-Test",
	}
	response := localJSONRequest(t, localMux, http.MethodPost, "/api/setup", setup)
	if response.Code != http.StatusOK {
		t.Fatalf("setup status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/logout", map[string]string{})
	if response.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", response.Code, response.Body.String())
	}
	setup["mode"] = "login"
	setup["password"] = "wrong-password"
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/setup", setup)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "401 Unauthorized") {
		t.Fatalf("wrong-password status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/password/reset", map[string]string{
		"username": "alice_player", "new_password": "recovered-password-2026",
	})
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"reset":true`) {
		t.Fatalf("password reset status=%d body=%s", response.Code, response.Body.String())
	}
	setup["password"] = "correct-horse-2026"
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/setup", setup)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "401 Unauthorized") {
		t.Fatalf("old-password-after-reset status=%d body=%s", response.Code, response.Body.String())
	}
	setup["password"] = "recovered-password-2026"
	response = localJSONRequest(t, localMux, http.MethodPost, "/api/setup", setup)
	if response.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", response.Code, response.Body.String())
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
	globalTicket, supported, err := desktop.issueNetworkTicket(context.Background(), identity.NodeID(), identity.PublicKey())
	if err != nil || !supported {
		t.Fatalf("issue global network ticket: supported=%v err=%v", supported, err)
	}
	if _, err := tickets.Verify(globalTicket.Token, protocol.GlobalNetworkID, identity.NodeID()); err != nil {
		t.Fatalf("desktop received invalid global network ticket: %v", err)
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
	if bootstrap.SetupRequired || bootstrap.Snapshot == nil || bootstrap.Snapshot.Me.DisplayName != "alice_player" || len(bootstrap.Snapshot.Rooms) != 1 || bootstrap.Snapshot.Rooms[0].ID != room.ID {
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
	var confirmation struct {
		Message social.ChatMessageView `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&confirmation); err != nil {
		t.Fatal(err)
	}
	if confirmation.Message.Text != "hello desktop" || !confirmation.Message.Encrypted || confirmation.Message.Envelope != nil {
		t.Fatalf("desktop returned an unexpected encrypted confirmation: %#v", confirmation.Message)
	}
	serverState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serverState, []byte("hello desktop")) {
		t.Fatal("coordinator state contains chat plaintext")
	}
	localHistory, err := os.ReadFile(filepath.Join(desktop.configDir, "chat-history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(localHistory, []byte("hello desktop")) {
		t.Fatal("local encrypted history contains chat plaintext")
	}
	_ = eventConnection.SetReadDeadline(time.Now().Add(2 * time.Second))
	var event social.Event
	if err := websocket.JSON.Receive(eventConnection, &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "chat_message" || event.Message == nil || event.Message.Text != "hello desktop" || !event.Message.Encrypted || event.Message.Envelope != nil {
		t.Fatalf("unexpected desktop event: %#v", event)
	}
	response = localJSONRequest(t, localMux, http.MethodGet, "/api/rooms/messages?room_id="+url.QueryEscape(room.ID), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("desktop chat history status=%d body=%s", response.Code, response.Body.String())
	}
	var history social.ChatHistory
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	if len(history.Messages) != 1 || history.Messages[0].Text != "hello desktop" || history.Messages[0].Envelope != nil {
		t.Fatalf("unexpected decrypted desktop history: %#v", history)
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

func TestBootstrapKeepsGlobalNetworkRunningWithoutRooms(t *testing.T) {
	store, err := social.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{91}, 32)
	session, err := store.Register(social.RegisterRequest{
		Username: "global_only", DisplayName: "Global Only",
		DeviceID: "device-global-only", DevicePublicKey: base64.RawStdEncoding.EncodeToString(key),
		Credential: base64.RawURLEncoding.EncodeToString(key), Password: "global-network-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	remoteMux := http.NewServeMux()
	(&social.API{Store: store, Events: social.NewEventHub()}).Register(remoteMux)
	remote := httptest.NewServer(remoteMux)
	defer remote.Close()

	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.config.CoordinatorURL = remote.URL
	desktop.config.SessionToken = session.Token
	desktop.config.UserID = session.User.ID
	desktop.network = NetworkState{
		Status: "connected", RoomID: protocol.GlobalNetworkID, RoomName: "全局虚拟网络",
		VirtualIP: "10.231.0.24",
	}

	response := httptest.NewRecorder()
	desktop.bootstrap(response, httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	var bootstrap bootstrapResponse
	if err := json.NewDecoder(response.Body).Decode(&bootstrap); err != nil {
		t.Fatal(err)
	}
	if bootstrap.SetupRequired || bootstrap.Snapshot == nil || len(bootstrap.Snapshot.Rooms) != 0 {
		t.Fatalf("unexpected zero-room bootstrap: %#v", bootstrap)
	}
	if bootstrap.Network.Status != "connected" || bootstrap.Network.RoomID != protocol.GlobalNetworkID || bootstrap.Network.VirtualIP != "10.231.0.24" {
		t.Fatalf("global network was stopped by zero-room bootstrap: %#v", bootstrap.Network)
	}
	_, network := desktop.stateSnapshot()
	if network.Status != "connected" || network.RoomID != protocol.GlobalNetworkID {
		t.Fatalf("desktop global network state changed: %#v", network)
	}
}

func TestDesktopCoordinatorCheck(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()

	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	desktop.registerAPI(mux)

	request := httptest.NewRequest(http.MethodGet, "/api/coordinator/check?url="+url.QueryEscape(remote.URL), nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"reachable":true`) {
		t.Fatalf("reachable check status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/coordinator/check?url=not-a-url", nil)
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"reachable":false`) {
		t.Fatalf("invalid check status=%d body=%s", response.Code, response.Body.String())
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

func TestTwoDesktopsExchangeEndToEndEncryptedVoiceSignal(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, err := social.NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	remoteMux := http.NewServeMux()
	(&social.API{Store: store, Events: social.NewEventHub()}).Register(remoteMux)
	remote := httptest.NewServer(remoteMux)
	defer remote.Close()

	aliceDesktop, _ := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	bobDesktop, _ := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	aliceMux := http.NewServeMux()
	bobMux := http.NewServeMux()
	aliceDesktop.registerAPI(aliceMux)
	bobDesktop.registerAPI(bobMux)
	alice := setupDesktopUser(t, aliceMux, remote.URL, "alice_voice_e2e", "Alice")
	bob := setupDesktopUser(t, bobMux, remote.URL, "bob_voice_e2e", "Bob")

	response := localJSONRequest(t, aliceMux, http.MethodPost, "/api/friends/request", map[string]string{"username": "bob_voice_e2e"})
	var friendRequest social.FriendRequestView
	if response.Code != http.StatusOK || json.NewDecoder(response.Body).Decode(&friendRequest) != nil {
		t.Fatalf("friend request status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, bobMux, http.MethodPost, "/api/friends/accept", map[string]string{"request_id": friendRequest.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("friend accept status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/rooms", map[string]string{"name": "Encrypted Voice Room"})
	var room social.RoomView
	if response.Code != http.StatusOK || json.NewDecoder(response.Body).Decode(&room) != nil {
		t.Fatalf("room create status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/rooms/invite", map[string]string{"room_id": room.ID, "user_id": bob.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("room invite status=%d body=%s", response.Code, response.Body.String())
	}

	bobServer := httptest.NewServer(bobMux)
	defer bobServer.Close()
	eventConnection, err := websocket.Dial("ws"+strings.TrimPrefix(bobServer.URL, "http")+"/api/events", "", bobServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer eventConnection.Close()
	time.Sleep(100 * time.Millisecond)
	payload := map[string]any{"description": map[string]string{"type": "offer", "sdp": "secret-voice-sdp"}}
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/voice/signal", map[string]any{
		"room_id": room.ID, "recipient_id": bob.ID, "call_id": "call_desktop_01", "signal_id": "signal_desktop_01", "kind": "invite", "payload": payload,
	})
	if response.Code != http.StatusAccepted {
		t.Fatalf("voice relay status=%d body=%s", response.Code, response.Body.String())
	}
	_ = eventConnection.SetReadDeadline(time.Now().Add(2 * time.Second))
	var event social.Event
	if err := websocket.JSON.Receive(eventConnection, &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "voice_signal" || event.Voice == nil || event.Voice.Sender.ID != alice.ID || event.Voice.RecipientID != bob.ID || event.Voice.Envelope != nil || event.Voice.SenderDevicePublicKey != "" || !bytes.Contains(event.Voice.Payload, []byte("secret-voice-sdp")) {
		t.Fatalf("unexpected decrypted voice event: %#v", event)
	}
	serverState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serverState, []byte("secret-voice-sdp")) {
		t.Fatal("coordinator persisted voice SDP plaintext")
	}
}

func TestTwoDesktopsExchangeEndToEndEncryptedChat(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, err := social.NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	remoteMux := http.NewServeMux()
	(&social.API{Store: store, Events: social.NewEventHub()}).Register(remoteMux)
	remote := httptest.NewServer(remoteMux)
	defer remote.Close()

	aliceDesktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	bobDesktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	aliceMux := http.NewServeMux()
	bobMux := http.NewServeMux()
	aliceDesktop.registerAPI(aliceMux)
	bobDesktop.registerAPI(bobMux)
	alice := setupDesktopUser(t, aliceMux, remote.URL, "alice_e2e", "Alice")
	bob := setupDesktopUser(t, bobMux, remote.URL, "bob_e2e", "Bob")

	response := localJSONRequest(t, aliceMux, http.MethodPost, "/api/friends/request", map[string]string{"username": "bob_e2e"})
	if response.Code != http.StatusOK {
		t.Fatalf("friend request status=%d body=%s", response.Code, response.Body.String())
	}
	var friendRequest social.FriendRequestView
	if err := json.NewDecoder(response.Body).Decode(&friendRequest); err != nil {
		t.Fatal(err)
	}
	response = localJSONRequest(t, bobMux, http.MethodPost, "/api/friends/accept", map[string]string{"request_id": friendRequest.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("friend accept status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/rooms", map[string]string{"name": "Encrypted Room"})
	if response.Code != http.StatusOK {
		t.Fatalf("create room status=%d body=%s", response.Code, response.Body.String())
	}
	var room social.RoomView
	if err := json.NewDecoder(response.Body).Decode(&room); err != nil {
		t.Fatal(err)
	}
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/rooms/invite", map[string]string{"room_id": room.ID, "user_id": bob.ID})
	if response.Code != http.StatusOK {
		t.Fatalf("invite status=%d body=%s", response.Code, response.Body.String())
	}

	bobServer := httptest.NewServer(bobMux)
	defer bobServer.Close()
	bobEvents, err := websocket.Dial("ws"+strings.TrimPrefix(bobServer.URL, "http")+"/api/events", "", bobServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer bobEvents.Close()
	time.Sleep(100 * time.Millisecond)
	secret := "alice-to-bob-e2e-secret"
	response = localJSONRequest(t, aliceMux, http.MethodPost, "/api/rooms/message", map[string]string{
		"room_id": room.ID, "client_id": "desktop-e2e-0001", "text": secret,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("encrypted send status=%d body=%s", response.Code, response.Body.String())
	}
	_ = bobEvents.SetReadDeadline(time.Now().Add(2 * time.Second))
	var event social.Event
	if err := websocket.JSON.Receive(bobEvents, &event); err != nil {
		t.Fatal(err)
	}
	if event.Message == nil || event.Message.Text != secret || !event.Message.Encrypted || event.Message.DecryptionFailed || event.Message.Sender.ID != alice.ID {
		t.Fatalf("Bob received unexpected encrypted event: %#v", event)
	}
	serverState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(serverState, []byte(secret)) {
		t.Fatal("coordinator persisted two-party chat plaintext")
	}
	bobHistory, err := os.ReadFile(filepath.Join(bobDesktop.configDir, "chat-history.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(bobHistory, []byte(secret)) {
		t.Fatal("Bob local history persisted plaintext")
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

func TestDesktopPreflightAndLocalLogout(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.mu.Lock()
	desktop.config.SessionToken = "local-session"
	desktop.config.UserID = "user-local"
	if err := desktop.saveConfigLocked(); err != nil {
		desktop.mu.Unlock()
		t.Fatal(err)
	}
	desktop.mu.Unlock()
	mux := http.NewServeMux()
	desktop.registerAPI(mux)

	request := httptest.NewRequest(http.MethodGet, "/api/preflight", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "runtime_ready") || !strings.Contains(response.Body.String(), "administrator") {
		t.Fatalf("preflight status=%d body=%s", response.Code, response.Body.String())
	}
	response = localJSONRequest(t, mux, http.MethodPost, "/api/logout", map[string]any{})
	if response.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", response.Code, response.Body.String())
	}
	config, _ := desktop.stateSnapshot()
	if config.SessionToken != "" || config.UserID != "" {
		t.Fatalf("logout retained local session: %#v", config)
	}
}

func TestDesktopWintunRepairUsesOwnedRuntimeAndRecordsResult(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	clientPath := filepath.Join(t.TempDir(), "client.exe")
	dllPath := filepath.Join(t.TempDir(), "wintun.dll")
	if err := os.WriteFile(clientPath, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dllPath, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	desktop.mu.Lock()
	desktop.config.ClientPath = clientPath
	desktop.config.WintunDLL = dllPath
	desktop.config.TunName = "VirtualLAN"
	desktop.mu.Unlock()
	called := false
	desktop.repairRunner = func(_ context.Context, gotClient, gotDLL, gotName string) (WintunRepairResult, error) {
		called = true
		if gotClient != clientPath || gotDLL != dllPath || gotName != "VirtualLAN" {
			t.Fatalf("unexpected repair runtime client=%q dll=%q name=%q", gotClient, gotDLL, gotName)
		}
		return WintunRepairResult{
			AdapterName: "VirtualLAN", AdapterGUID: "{6F0D7D03-CDBF-4F50-B5DF-DFC39E4D2FA3}",
			InterfaceIndex: 69, DriverVersion: "0.14", RemovedIPv4: 1, StableIdentity: true,
		}, nil
	}
	mux := http.NewServeMux()
	desktop.registerAPI(mux)
	response := localJSONRequest(t, mux, http.MethodPost, "/api/network/repair", map[string]any{})
	if response.Code != http.StatusOK || !called || !strings.Contains(response.Body.String(), `"stable_identity":true`) {
		t.Fatalf("repair status=%d called=%v body=%s", response.Code, called, response.Body.String())
	}
	_, network := desktop.stateSnapshot()
	if network.Status != "stopped" || network.LastError != "" || !strings.Contains(strings.Join(network.Logs, "\n"), "Wintun 修复检查通过") {
		t.Fatalf("unexpected repaired network state: %#v", network)
	}
}

func TestDesktopUIUsesLobbyNavigationAndGuidedSetup(t *testing.T) {
	html, err := webAssets.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"data-page=\"home\"", "data-page=\"room\"", "data-page=\"friends\"", "data-page=\"chat\"", "data-page=\"files\"", "data-page=\"settings\"", "data-setup-step=\"4\"", "homeJoinForm", "roomReadyMessage", "settingsRuntimeText", "settingsRepairButton"} {
		if !bytes.Contains(html, []byte(required)) {
			t.Fatalf("desktop UI missing %q", required)
		}
	}
}

func TestNetworkSnapshotIncludesPeerVirtualIPAndPath(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(desktop.configDir, "network-status.json")
	status := protocol.ClientStatus{
		RoomID: "room-ui", NodeID: "alice-node", VirtualIP: "10.231.0.2", Network: "10.231.0.0/16",
		Peers:       []protocol.Peer{{NodeID: "bob-node", Name: "Bob", VirtualIP: "10.231.0.3"}, {NodeID: "carol-node", Name: "Carol", VirtualIP: "10.231.0.4"}},
		DirectPeers: []string{"bob-node"}, PeerPaths: map[string]string{"bob-node": protocol.PeerPathP2P, "carol-node": protocol.PeerPathUDPRelay},
		RelayAvailable: true, UDPRelayReady: true, NetworkPolicy: protocol.NetworkPolicySocial,
		MinecraftLANReady: true, UpdatedAt: time.Now(),
	}
	encoded, _ := json.Marshal(status)
	if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	desktop.mu.Lock()
	desktop.statusFile = statusPath
	desktop.network = NetworkState{Status: "connected", RoomID: "room-ui", VirtualIP: "10.231.0.2", Logs: []string{}}
	desktop.mu.Unlock()
	_, network := desktop.stateSnapshot()
	if !network.RelayAvailable || !network.UDPRelayReady || !network.MinecraftLANReady || network.NetworkPolicy != protocol.NetworkPolicySocial || len(network.Peers) != 2 || network.Peers[0].NodeID != "bob-node" || network.Peers[0].Path != protocol.PeerPathP2P || network.Peers[0].VirtualIP != "10.231.0.3" || network.Peers[1].Path != protocol.PeerPathUDPRelay {
		t.Fatalf("unexpected network peer snapshot: %#v", network)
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

func TestClientLogReportsTransportOnlyWithDirectEndpoint(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.scanClient(strings.NewReader(strings.Join([]string{
		"client: start virtual adapter: configure Wintun: object already exists",
		"direct path established: peer=bob addr=112.43.49.81:12390",
	}, "\n")))
	_, network := desktop.stateSnapshot()
	if network.Status != "transport_only" || network.DirectPeers != 1 || network.DirectEndpoints["bob"] != "112.43.49.81:12390" {
		t.Fatalf("unexpected transport-only state: %#v", network)
	}
}

func TestClientLogReportsPunchBeforeAdapterResult(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	desktop.mu.Lock()
	desktop.network.Status = "starting"
	desktop.network.RoomID = "room"
	desktop.mu.Unlock()
	desktop.scanClient(strings.NewReader("direct path established: peer=bob addr=198.51.100.22:4567\n"))
	_, network := desktop.stateSnapshot()
	if network.Status != "transport_only" || network.DirectEndpoints["bob"] != "198.51.100.22:4567" {
		t.Fatalf("unexpected punch-only state: %#v", network)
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

func setupDesktopUser(t *testing.T, handler http.Handler, coordinatorURL, username, displayName string) social.UserView {
	t.Helper()
	response := localJSONRequest(t, handler, http.MethodPost, "/api/setup", map[string]string{
		"coordinator_url": coordinatorURL, "username": username, "display_name": displayName, "tun_name": "VirtualLAN-Test",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("setup %s status=%d body=%s", username, response.Code, response.Body.String())
	}
	var result struct {
		User social.UserView `json:"user"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result.User
}
