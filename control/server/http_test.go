package server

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

	"virtual-lan/control/audit"
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
)

func TestHeartbeatRejectsControlCharactersInIdentifiers(t *testing.T) {
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	for _, request := range []protocol.HeartbeatRequest{
		{Room: "bad\x00room", NodeID: "alice", PublicKey: key},
		{Room: "room", NodeID: "bad\nnode", PublicKey: key},
	} {
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		httpRequest := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
		server := &HTTP{Store: NewStore(time.Minute)}
		server.Handler().ServeHTTP(recorder, httpRequest)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("request=%#v status=%d; want %d", request, recorder.Code, http.StatusBadRequest)
		}
	}
}

func TestLiveMembershipAndPinnedPublicKeyAuthorizeDataPlane(t *testing.T) {
	socialStore, err := social.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	alice := registerServerTestUser(t, socialStore, "alice", "device-alice", 1)
	bob := registerServerTestUser(t, socialStore, "bob_01", "device-bob", 2)
	aliceID, _ := socialStore.Authenticate(alice.Token)
	bobID, _ := socialStore.Authenticate(bob.Token)
	friendRequest, err := socialStore.RequestFriend(aliceID, "bob_01")
	if err != nil {
		t.Fatal(err)
	}
	if err := socialStore.AcceptFriend(bobID, friendRequest.ID); err != nil {
		t.Fatal(err)
	}
	room, err := socialStore.CreateRoom(aliceID, "Revocation Room")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := socialStore.InviteFriend(aliceID, room.ID, bobID); err != nil {
		t.Fatal(err)
	}
	version, err := socialStore.RoomDeviceAccess(bobID, room.ID, "device-bob")
	if err != nil {
		t.Fatal(err)
	}
	manager, _ := ticket.New(strings.Repeat("i", 32), 10*time.Minute)
	signed, err := manager.IssueVersioned(room.ID, "device-bob", bobID, version)
	if err != nil {
		t.Fatal(err)
	}
	api := &social.API{Store: socialStore, Tickets: manager}
	handler := (&HTTP{
		Store: NewStore(time.Minute), Social: api, Tickets: manager,
		InternalToken: "relay-internal-secret",
	}).Handler()
	bobKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	heartbeatBody, _ := json.Marshal(protocol.HeartbeatRequest{Room: room.ID, NodeID: "device-bob", PublicKey: bobKey})
	heartbeat := func(publicKey string) int {
		body, _ := json.Marshal(protocol.HeartbeatRequest{Room: room.ID, NodeID: "device-bob", PublicKey: publicKey})
		request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed.Token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if status := heartbeat(bobKey); status != http.StatusOK {
		t.Fatalf("pinned heartbeat status=%d; want OK; body=%s", status, heartbeatBody)
	}
	wrongKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	if status := heartbeat(wrongKey); status != http.StatusUnauthorized {
		t.Fatalf("replacement public key status=%d; want unauthorized", status)
	}
	introspect := func() int {
		body, _ := json.Marshal(map[string]string{"room_id": room.ID, "node_id": "device-bob"})
		request := httptest.NewRequest(http.MethodPost, "/v1/tickets/introspect", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed.Token)
		request.Header.Set("X-Virtual-LAN-Internal-Token", "relay-internal-secret")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if status := introspect(); status != http.StatusNoContent {
		t.Fatalf("live ticket introspection status=%d; want no content", status)
	}
	if err := socialStore.RemoveRoomMember(aliceID, room.ID, bobID); err != nil {
		t.Fatal(err)
	}
	if status := introspect(); status != http.StatusUnauthorized {
		t.Fatalf("revoked ticket introspection status=%d; want unauthorized", status)
	}
	if status := heartbeat(bobKey); status != http.StatusUnauthorized {
		t.Fatalf("revoked heartbeat status=%d; want unauthorized", status)
	}
}

func TestGlobalNetworkHeartbeatsConnectAccountsWithoutSharedRoom(t *testing.T) {
	socialStore, _ := social.NewStore("")
	alice := registerServerTestUser(t, socialStore, "global_alice", "device-global-alice", 21)
	bob := registerServerTestUser(t, socialStore, "global_bob", "device-global-bob", 22)
	aliceID, _ := socialStore.Authenticate(alice.Token)
	bobID, _ := socialStore.Authenticate(bob.Token)
	aliceKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{21}, 32))
	bobKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{22}, 32))
	aliceGrant, err := socialStore.GlobalNetworkDeviceAccessWithIdentity(aliceID, "device-global-alice", aliceKey, base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{21}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	bobGrant, err := socialStore.GlobalNetworkDeviceAccessWithIdentity(bobID, "device-global-bob", bobKey, base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{22}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	manager, _ := ticket.New(strings.Repeat("z", 32), 10*time.Minute)
	aliceTicket, _ := manager.IssueAuthorized(protocol.GlobalNetworkID, "device-global-alice", aliceID, aliceGrant.AccessVersion, aliceGrant.AccountVersion)
	bobTicket, _ := manager.IssueAuthorized(protocol.GlobalNetworkID, "device-global-bob", bobID, bobGrant.AccessVersion, bobGrant.AccountVersion)
	handler := (&HTTP{Store: NewStore(time.Minute), Social: &social.API{Store: socialStore}, Tickets: manager}).Handler()
	heartbeat := func(nodeID, name, publicKey, signed string) protocol.HeartbeatResponse {
		body, _ := json.Marshal(protocol.HeartbeatRequest{Room: protocol.GlobalNetworkID, NodeID: nodeID, Name: name, PublicKey: publicKey})
		request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("heartbeat %s status=%d body=%s", nodeID, response.Code, response.Body.String())
		}
		var result protocol.HeartbeatResponse
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	heartbeat("device-global-alice", "Alice", aliceKey, aliceTicket.Token)
	result := heartbeat("device-global-bob", "Bob", bobKey, bobTicket.Token)
	if len(result.Peers) != 1 || result.Peers[0].NodeID != "device-global-alice" || result.Peers[0].VirtualIP == result.VirtualIP {
		t.Fatalf("global peer snapshot=%#v", result)
	}
}

func TestGlobalNetworkSocialPolicyFiltersAndKeepsAuthorizedOfflineDevices(t *testing.T) {
	socialStore, _ := social.NewStore("")
	alice := registerServerTestUser(t, socialStore, "policy_alice", "device-policy-alice", 31)
	bob := registerServerTestUser(t, socialStore, "policy_bob", "device-policy-bob", 32)
	charlie := registerServerTestUser(t, socialStore, "policy_charlie", "device-policy-charlie", 33)
	aliceID, _ := socialStore.Authenticate(alice.Token)
	bobID, _ := socialStore.Authenticate(bob.Token)
	charlieID, _ := socialStore.Authenticate(charlie.Token)
	friendRequest, _ := socialStore.RequestFriend(aliceID, "policy_bob")
	if err := socialStore.AcceptFriend(bobID, friendRequest.ID); err != nil {
		t.Fatal(err)
	}

	type identity struct {
		nodeID, key, credential string
		userID                  string
	}
	identities := []identity{
		{nodeID: "device-policy-alice", key: base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{31}, 32)), credential: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{31}, 32)), userID: aliceID},
		{nodeID: "device-policy-bob", key: base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{32}, 32)), credential: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{32}, 32)), userID: bobID},
		{nodeID: "device-policy-charlie", key: base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{33}, 32)), credential: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{33}, 32)), userID: charlieID},
	}
	manager, _ := ticket.New(strings.Repeat("p", 32), 10*time.Minute)
	tickets := make(map[string]string)
	for _, item := range identities {
		grant, err := socialStore.GlobalNetworkDeviceAccessWithIdentity(item.userID, item.nodeID, item.key, item.credential)
		if err != nil {
			t.Fatal(err)
		}
		signed, _ := manager.IssueAuthorized(protocol.GlobalNetworkID, item.nodeID, item.userID, grant.AccessVersion, grant.AccountVersion)
		tickets[item.nodeID] = signed.Token
	}
	now := time.Now().UTC()
	networkStore := NewStore(time.Minute)
	networkStore.now = func() time.Time { return now }
	handler := (&HTTP{Store: networkStore, Social: &social.API{Store: socialStore}, Tickets: manager, NetworkPolicy: protocol.NetworkPolicySocial}).Handler()
	heartbeat := func(item identity) protocol.HeartbeatResponse {
		body, _ := json.Marshal(protocol.HeartbeatRequest{Room: protocol.GlobalNetworkID, NodeID: item.nodeID, Name: item.nodeID, PublicKey: item.key})
		request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+tickets[item.nodeID])
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("heartbeat %s status=%d body=%s", item.nodeID, recorder.Code, recorder.Body.String())
		}
		var result protocol.HeartbeatResponse
		_ = json.NewDecoder(recorder.Body).Decode(&result)
		return result
	}
	heartbeat(identities[1])
	heartbeat(identities[2])
	result := heartbeat(identities[0])
	if result.Policy != protocol.NetworkPolicySocial || len(result.Peers) != 1 || result.Peers[0].NodeID != identities[1].nodeID || result.Peers[0].UpdatedAt.IsZero() {
		t.Fatalf("online social policy snapshot=%#v", result)
	}
	bobVirtualIP := result.Peers[0].VirtualIP
	now = now.Add(2 * time.Minute)
	result = heartbeat(identities[0])
	if len(result.Peers) != 1 || result.Peers[0].NodeID != identities[1].nodeID || !result.Peers[0].UpdatedAt.IsZero() || result.Peers[0].VirtualIP != bobVirtualIP {
		t.Fatalf("offline authorized snapshot=%#v", result)
	}
}

func TestAdminRevocationInvalidatesSessionsAndRoomTickets(t *testing.T) {
	socialStore, _ := social.NewStore("")
	session := registerServerTestUser(t, socialStore, "bob_admin", "device-bob-admin", 4)
	userID, _ := socialStore.Authenticate(session.Token)
	room, err := socialStore.CreateRoom(userID, "Admin Room")
	if err != nil {
		t.Fatal(err)
	}
	accessVersion, _ := socialStore.RoomDeviceAccess(userID, room.ID, "device-bob-admin")
	manager, _ := ticket.New(strings.Repeat("m", 32), 10*time.Minute)
	signed, _ := manager.IssueAuthorized(room.ID, "device-bob-admin", userID, accessVersion, 1)
	auditPath := filepath.Join(t.TempDir(), "security.jsonl")
	auditLogger, err := audit.New(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	handler := (&HTTP{
		Store: NewStore(time.Minute), Social: &social.API{Store: socialStore}, Tickets: manager,
		AdminToken: "admin-secret-0123456789-abcdef", Audit: auditLogger,
	}).Handler()
	key := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32))
	heartbeatBody, _ := json.Marshal(protocol.HeartbeatRequest{Room: room.ID, NodeID: "device-bob-admin", PublicKey: key})
	heartbeatStatus := func() int {
		request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(heartbeatBody))
		request.Header.Set("Authorization", "Bearer "+signed.Token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if status := heartbeatStatus(); status != http.StatusOK {
		t.Fatalf("initial heartbeat status=%d", status)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/admin/users/bob_admin/revoke-sessions", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("admin endpoint without token status=%d", recorder.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/admin/users/bob_admin/revoke-sessions", nil)
	request.Header.Set("X-Virtual-LAN-Admin-Token", "admin-secret-0123456789-abcdef")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("session revocation status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if _, err := socialStore.Authenticate(session.Token); !errors.Is(err, social.ErrUnauthorized) {
		t.Fatalf("revoked session error=%v; want unauthorized", err)
	}
	if status := heartbeatStatus(); status != http.StatusUnauthorized {
		t.Fatalf("old ticket after session revocation status=%d", status)
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/admin/users/bob_admin/disable", nil)
	request.Header.Set("X-Virtual-LAN-Admin-Token", "admin-secret-0123456789-abcdef")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("account disable status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(auditData, []byte(`"action":"account_revoke_sessions"`)) || !bytes.Contains(auditData, []byte(`"action":"account_disable"`)) {
		t.Fatalf("admin actions missing from audit log: %s", auditData)
	}
}

func TestTicketIntrospectionRateLimit(t *testing.T) {
	socialStore, _ := social.NewStore("")
	manager, _ := ticket.New(strings.Repeat("l", 32), 10*time.Minute)
	handler := (&HTTP{
		Store: NewStore(time.Minute), Social: &social.API{Store: socialStore}, Tickets: manager,
		InternalToken: "internal-secret", IntrospectionLimiter: NewRateLimiter(1, 1),
	}).Handler()
	request := httptest.NewRequest(http.MethodPost, "/v1/tickets/introspect", bytes.NewReader([]byte(`{}`)))
	request.RemoteAddr = "198.51.100.2:9000"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("first introspection status=%d; want unauthorized", recorder.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/tickets/introspect", bytes.NewReader([]byte(`{}`)))
	request.RemoteAddr = "198.51.100.2:9001"
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("limited introspection status=%d headers=%v", recorder.Code, recorder.Header())
	}
}

func registerServerTestUser(t *testing.T, store *social.Store, username, deviceID string, fill byte) social.Session {
	t.Helper()
	credential := bytes.Repeat([]byte{fill}, 32)
	session, err := store.Register(social.RegisterRequest{
		Username: username, DisplayName: username, DeviceID: deviceID,
		DevicePublicKey: base64.RawStdEncoding.EncodeToString(credential),
		Credential:      base64.RawURLEncoding.EncodeToString(credential),
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestHeartbeatRejectsUnusableCandidates(t *testing.T) {
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	for _, candidate := range []protocol.Candidate{
		{Type: "host", Addr: "example.com:1234"},
		{Type: "unknown", Addr: "192.0.2.1:1234"},
		{Type: "srflx", Addr: "0.0.0.0:1234"},
		{Type: "host", Addr: "192.0.2.1:0"},
	} {
		body, err := json.Marshal(protocol.HeartbeatRequest{
			Room: "room", NodeID: "alice", PublicKey: key,
			Candidates: []protocol.Candidate{candidate},
		})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
		(&HTTP{Store: NewStore(time.Minute)}).Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("candidate=%#v status=%d body=%s", candidate, recorder.Code, recorder.Body.String())
		}
	}
}

func TestHeartbeatAcceptsLiteralIPv4AndIPv6Candidates(t *testing.T) {
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	body, err := json.Marshal(protocol.HeartbeatRequest{
		Room: "room", NodeID: "alice", PublicKey: key,
		Candidates: []protocol.Candidate{
			{Type: "host", Addr: "192.0.2.1:1234"},
			{Type: "srflx", Addr: "[2001:db8::1]:5678"},
			{Type: "mapped", Addr: "198.51.100.8:2345"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
	(&HTTP{Store: NewStore(time.Minute)}).Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestHeartbeatRequiresTicketScopedToRoomAndNode(t *testing.T) {
	manager, err := ticket.New(strings.Repeat("k", 32), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := manager.Issue("room", "alice", "user-alice")
	if err != nil {
		t.Fatal(err)
	}
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	body, _ := json.Marshal(protocol.HeartbeatRequest{Room: "room", NodeID: "alice", PublicKey: key})
	handler := (&HTTP{Store: NewStore(time.Minute), Tickets: manager}).Handler()

	request := httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing ticket status=%d; want unauthorized", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+signed.Token)
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("valid ticket status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	wrongScope, _ := manager.Issue("other-room", "alice", "user-alice")
	request = httptest.NewRequest(http.MethodPost, "/v1/heartbeat", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+wrongScope.Token)
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-scope ticket status=%d; want unauthorized", recorder.Code)
	}
}
