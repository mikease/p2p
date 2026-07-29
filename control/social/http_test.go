package social

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/control/protocol"
	"virtual-lan/control/ticket"
)

func TestSocialAPIRegistrationAndAuthenticatedSnapshot(t *testing.T) {
	store, _ := NewStore("")
	api := &API{Store: store, DeploymentToken: "server-secret"}
	mux := http.NewServeMux()
	api.Register(mux)

	body, _ := json.Marshal(registerRequest("alice", "Alice", "device-alice", 9))
	request := httptest.NewRequest(http.MethodPost, "/v1/social/register", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var session Session
	if err := json.NewDecoder(recorder.Body).Decode(&session); err != nil {
		t.Fatal(err)
	}

	request = httptest.NewRequest(http.MethodGet, "/v1/social/snapshot", nil)
	request.Header.Set("Authorization", "Bearer "+session.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var snapshot Snapshot
	if err := json.NewDecoder(recorder.Body).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Me.Username != "alice" || snapshot.Rooms == nil || snapshot.Friends == nil {
		t.Fatalf("unexpected snapshot: %#v", snapshot)
	}
}

func TestSocialAPIPasswordResetUsesBoundDeviceProof(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("api_recovery", "API Recovery", "device-api-recovery", 45)
	registration.Password = "old-password-2026"
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&API{Store: store}).Register(mux)
	body, _ := json.Marshal(PasswordResetRequest{
		Username: registration.Username, Credential: registration.Credential,
		DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey, NewPassword: "new-password-2026",
	})
	request := httptest.NewRequest(http.MethodPost, "/v1/social/password/reset", bytes.NewReader(body))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"revoked_sessions":1`) {
		t.Fatalf("reset status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := store.Authenticate(session.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("reset retained old session: %v", err)
	}
}

func TestSocialAPIRemovesFriendAndRoomMembership(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_api_remove", "Alice", "device-alice-api-remove", 106))
	bob, _ := store.Register(registerRequest("bob_api_remove", "Bob", "device-bob-api-remove", 107))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	friendRequest, _ := store.RequestFriend(aliceID, "bob_api_remove")
	_ = store.AcceptFriend(bobID, friendRequest.ID)
	room, _ := store.CreateRoom(aliceID, "API Remove Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	api := &API{Store: store}
	mux := http.NewServeMux()
	api.Register(mux)

	request := httptest.NewRequest(http.MethodDelete, "/v1/social/friends/"+bobID, nil)
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("remove friend status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodDelete, "/v1/social/rooms/"+room.ID, nil)
	request.Header.Set("Authorization", "Bearer "+bob.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"left":true`) {
		t.Fatalf("leave room status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSocialAPIRelaysEncryptedVoiceSignalWithoutPersistence(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, err := NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := store.Register(registerRequest("alice_voice", "Alice", "device-alice-voice", 80))
	bob, _ := store.Register(registerRequest("bob_voice", "Bob", "device-bob-voice", 81))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Voice Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	// The recipient must have a recent authenticated presence before ringing.
	_, _ = store.Authenticate(bob.Token)
	hub := NewEventHub()
	events, cancel := hub.Subscribe(bobID)
	defer cancel()
	mux := http.NewServeMux()
	(&API{Store: store, Events: hub}).Register(mux)
	envelope := protocol.VoiceEnvelope{
		Version: protocol.VoiceEncryptionVersion, Algorithm: protocol.VoiceEncryptionAlgorithm,
		Nonce:      base64.RawStdEncoding.EncodeToString(make([]byte, 12)),
		Ciphertext: base64.RawStdEncoding.EncodeToString(make([]byte, 17)),
	}
	body, _ := json.Marshal(map[string]any{
		"recipient_id": bobID, "recipient_device_id": "device-bob-voice", "call_id": "call_test_01", "signal_id": "signal_test_01", "kind": "invite", "envelope": envelope,
	})
	request := httptest.NewRequest(http.MethodPost, "/v1/social/rooms/"+room.ID+"/voice-signals", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("voice signal status=%d body=%s", response.Code, response.Body.String())
	}
	select {
	case event := <-events:
		if event.Type != "voice_signal" || event.Voice == nil || event.Voice.Sender.ID != aliceID || event.Voice.RecipientID != bobID || event.Voice.Envelope == nil {
			t.Fatalf("unexpected voice event: %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("voice signal was not published")
	}
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(state, []byte("signal_test_01")) || bytes.Contains(state, []byte(envelope.Ciphertext)) {
		t.Fatal("ephemeral voice signal was persisted")
	}
}

func TestSocialAPIIssuesTicketOnlyForRegisteredRoomDevice(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("alice", "Alice", "device-alice", 7)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	actorID, _ := store.Authenticate(session.Token)
	room, err := store.CreateRoom(actorID, "Ticket Room")
	if err != nil {
		t.Fatal(err)
	}
	tickets, _ := ticket.New(strings.Repeat("t", 32), 10*time.Minute)
	api := &API{Store: store, Tickets: tickets}
	mux := http.NewServeMux()
	api.Register(mux)

	issue := func(nodeID string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{
			"node_id": nodeID, "public_key": registration.DevicePublicKey, "credential": registration.Credential,
		})
		request := httptest.NewRequest(http.MethodPost, "/v1/social/rooms/"+room.ID+"/ticket", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+session.Token)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	recorder := issue("device-alice")
	if recorder.Code != http.StatusCreated {
		t.Fatalf("ticket status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var signed ticket.Signed
	if err := json.NewDecoder(recorder.Body).Decode(&signed); err != nil {
		t.Fatal(err)
	}
	if _, err := tickets.Verify(signed.Token, room.ID, "device-alice"); err != nil {
		t.Fatalf("issued ticket failed verification: %v", err)
	}

	recorder = issue("device-other")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("wrong device status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSocialAPIIssuesGlobalNetworkTicketWithoutRoom(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("global_api", "Global API", "device-global-api", 92)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	tickets, _ := ticket.New(strings.Repeat("g", 32), 10*time.Minute)
	mux := http.NewServeMux()
	(&API{Store: store, Tickets: tickets}).Register(mux)
	body, _ := json.Marshal(map[string]string{
		"node_id": registration.DeviceID, "public_key": registration.DevicePublicKey, "credential": registration.Credential,
	})
	request := httptest.NewRequest(http.MethodPost, "/v1/social/network/ticket", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+session.Token)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("global ticket status=%d body=%s", response.Code, response.Body.String())
	}
	var signed ticket.Signed
	if err := json.NewDecoder(response.Body).Decode(&signed); err != nil {
		t.Fatal(err)
	}
	claims, err := tickets.Verify(signed.Token, protocol.GlobalNetworkID, registration.DeviceID)
	if err != nil || claims.AccessVersion != protocol.GlobalNetworkAccessVersion {
		t.Fatalf("verify global ticket claims=%#v err=%v", claims, err)
	}
}

func TestSocialAPIChatConfirmsPublishesAndTracksUnread(t *testing.T) {
	store, _ := NewStore("")
	aliceRegistration := registerRequest("alice_api", "Alice", "device-alice-api", 30)
	bobRegistration := registerRequest("bob_api", "Bob", "device-bob-api", 31)
	alice, _ := store.Register(aliceRegistration)
	bob, _ := store.Register(bobRegistration)
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "API Chat")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	hub := NewEventHub()
	events, cancel := hub.Subscribe(bobID)
	defer cancel()
	api := &API{Store: store, Events: hub}
	mux := http.NewServeMux()
	api.Register(mux)

	body, _ := json.Marshal(map[string]any{"client_id": "client-api-0001", "envelope": encryptedEnvelope(store, room.ID, 31)})
	request := httptest.NewRequest(http.MethodPost, "/v1/social/rooms/"+room.ID+"/messages", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var confirmation struct {
		Message   ChatMessageView `json:"message"`
		Confirmed bool            `json:"confirmed"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&confirmation); err != nil {
		t.Fatal(err)
	}
	if !confirmation.Confirmed || !confirmation.Message.Encrypted || confirmation.Message.Sequence != 1 || confirmation.Message.Text != "" {
		t.Fatalf("unexpected confirmation: %#v", confirmation)
	}
	select {
	case event := <-events:
		if event.Type != "chat_message" || event.Message == nil || event.Message.ID != confirmation.Message.ID {
			t.Fatalf("unexpected chat event: %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("chat event was not published")
	}
	request = httptest.NewRequest(http.MethodGet, "/v1/social/rooms/"+room.ID+"/messages", nil)
	request.Header.Set("Authorization", "Bearer "+bob.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("history status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var history ChatHistory
	if err := json.NewDecoder(recorder.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	if len(history.Messages) != 1 || history.UnreadCount != 1 {
		t.Fatalf("unexpected history: %#v", history)
	}
	readBody, _ := json.Marshal(map[string]uint64{"sequence": history.LatestSequence})
	request = httptest.NewRequest(http.MethodPost, "/v1/social/rooms/"+room.ID+"/read", bytes.NewReader(readBody))
	request.Header.Set("Authorization", "Bearer "+bob.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("mark read status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSocialWebSocketStopsBeforeDeliveringAfterSessionRevocation(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("alice_ws", "Alice", "device-alice-ws", 32)
	session, _ := store.Register(registration)
	userID, _ := store.Authenticate(session.Token)
	hub := NewEventHub()
	mux := http.NewServeMux()
	(&API{Store: store, Events: hub}).Register(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	config, err := websocket.NewConfig("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/social/events", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	config.Header.Set("Authorization", "Bearer "+session.Token)
	connection, err := websocket.DialConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	time.Sleep(100 * time.Millisecond)
	hub.Publish([]string{userID}, Event{ID: "before", Type: "chat_message", CreatedAt: time.Now()})
	_ = connection.SetReadDeadline(time.Now().Add(time.Second))
	var event Event
	if err := websocket.JSON.Receive(connection, &event); err != nil || event.ID != "before" {
		t.Fatalf("initial websocket event=%#v err=%v", event, err)
	}
	if _, err := store.RevokeUserSessions(registration.Username); err != nil {
		t.Fatal(err)
	}
	hub.Publish([]string{userID}, Event{ID: "after", Type: "chat_message", CreatedAt: time.Now()})
	_ = connection.SetReadDeadline(time.Now().Add(time.Second))
	if err := websocket.JSON.Receive(connection, &event); err == nil {
		t.Fatalf("revoked websocket received event: %#v", event)
	}
}

func TestSocialAPIFileProposalPublishesAndRequiresRecipientConsent(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_file_api", "Alice", "device-alice-file-api", 60))
	bob, _ := store.Register(registerRequest("bob_file_api", "Bob", "device-bob-file-api", 61))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "API Files")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	hub := NewEventHub()
	events, cancel := hub.Subscribe(bobID)
	defer cancel()
	mux := http.NewServeMux()
	(&API{Store: store, Events: hub}).Register(mux)

	proposal := FileProposal{
		RecipientID: bobID, SenderNodeID: "device-alice-file-api", FileName: "world.zip", Size: FileChunkSize + 1,
		SHA256: strings.Repeat("c", 64), ChunkSize: FileChunkSize, SenderPort: 31234, AccessToken: strings.Repeat("z", 43),
	}
	body, _ := json.Marshal(proposal)
	request := httptest.NewRequest(http.MethodPost, "/v1/social/rooms/"+room.ID+"/files", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("propose status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var transfer FileTransferView
	if err := json.NewDecoder(recorder.Body).Decode(&transfer); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if event.Type != "file_offer" || event.Transfer == nil || event.Transfer.ID != transfer.ID {
			t.Fatalf("unexpected file event: %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("file proposal event was not published")
	}

	request = httptest.NewRequest(http.MethodPost, "/v1/social/files/"+transfer.ID+"/accept", bytes.NewReader([]byte("{}")))
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("sender consent status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/social/files/"+transfer.ID+"/accept", bytes.NewReader([]byte("{}")))
	request.Header.Set("Authorization", "Bearer "+bob.Token)
	recorder = httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("recipient accept status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
