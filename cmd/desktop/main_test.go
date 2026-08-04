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
		STUN:           "38.76.183.75:3478,stun.l.google.com:19302,global.stun.twilio.com:3478",
		Relay:          "38.76.183.75:3479,wss://shuan.space/v1/relay",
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
		{name: "old coordinator envelope validation", err: errors.New("æœåŠ¡å™¨è¿”å› 400 Bad Request: invalid input"), matches: true},
		{name: "authentication failure", err: errors.New("æœåŠ¡å™¨è¿”å› 401 Unauthorized: unauthorized")},
		{name: "unrelated bad request", err: errors.New("æœåŠ¡å™¨è¿”å› 400 Bad Request: message rate limited")},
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
		Status: "connected", RoomID: protocol.GlobalNetworkID, RoomName: "å…¨å±€è™šæ‹Ÿç½‘ç»œ",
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
	if response.Code×N¶¶‰Ëkºwµçe¹u…¹åì‰‘•ÍÉ¥ÁÑ¥½¸ˆèµ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰ÑåÁ”ˆè€‰½™™•Èˆ°€‰Í‘Àˆè€‰Í•É•ĞµÙ½¥”µÍ‘À‰õô(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°…±¥•5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½Ù½¥”½Í¥¹…°ˆ°µ…ÁmÍÑÉ¥¹u…¹åì($$‰É½½µ}¥ˆèÉ½½´¹%°€‰É•¥Á¥•¹Ñ}¥ˆè‰½ˆ¹%°€‰…±±}¥ˆè€‰…±±}‘•Í­Ñ½Á|ÀÄˆ°€‰Í¥¹…±}¥ˆè€‰Í¥¹…±}‘•Í­Ñ½Á|ÀÄˆ°€‰­¥¹ˆè€‰¥¹Ù¥Ñ”ˆ°€‰Á…å±½…ˆèÁ…å±½…°(%ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ•ÁÑ•ì($%Ğ¹…Ñ…±˜ ‰Ù½¥”É•±…äÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%|€ô•Ù•¹Ñ½¹¹•Ñ¥½¸¹M•ÑI•…‘•…‘±¥¹”¡Ñ¥µ”¹9½Ü ¤¹‘ È€¨Ñ¥µ”¹M•½¹¤¤(%Ù…È•Ù•¹ĞÍ½¥…°¹Ù•¹Ğ(%¥˜•ÉÈ€èôİ•‰Í½­•Ğ¹)M=8¹I••¥Ù”¡•Ù•¹Ñ½¹¹•Ñ¥½¸°€™•Ù•¹Ğ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜•Ù•¹Ğ¹QåÁ”€„ô€‰Ù½¥•}Í¥¹…°ˆñğ•Ù•¹Ğ¹Y½¥”€ôô¹¥°ñğ•Ù•¹Ğ¹Y½¥”¹M•¹‘•È¹%€„ô…±¥”¹%ñğ•Ù•¹Ğ¹Y½¥”¹I•¥Á¥•¹Ñ%€„ô‰½ˆ¹%ñğ•Ù•¹Ğ¹Y½¥”¹¹Ù•±½Á”€„ô¹¥°ñğ•Ù•¹Ğ¹Y½¥”¹M•¹‘•É•Ù¥•AÕ‰±¥-•ä€„ô€ˆˆñğ€…‰åÑ•Ì¹½¹Ñ…¥¹Ì¡•Ù•¹Ğ¹Y½¥”¹A…å±½…°mu‰åÑ” ‰Í•É•ĞµÙ½¥”µÍ‘Àˆ¤¤ì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•‘•ÉåÁÑ•Ù½¥”•Ù•¹Ğè€”Øˆ°•Ù•¹Ğ¤(%ô(%Í•ÉÙ•ÉMÑ…Ñ”°•ÉÈ€èô½Ì¹I•…‘¥±”¡ÍÑ…Ñ•A…Ñ ¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜‰åÑ•Ì¹½¹Ñ…¥¹Ì¡Í•ÉÙ•ÉMÑ…Ñ”°mu‰åÑ” ‰Í•É•ĞµÙ½¥”µÍ‘Àˆ¤¤ì($%Ğ¹…Ñ…° ‰½½É‘¥¹…Ñ½ÈÁ•ÉÍ¥ÍÑ•Ù½¥”M@Á±…¥¹Ñ•áĞˆ¤(%ô)ô()™Õ¹ŒQ•ÍÑQİ½•Í­Ñ½ÁÍá¡…¹•¹‘Q½¹‘¹ÉåÁÑ•‘¡…Ğ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%ÍÑ…Ñ•A…Ñ €èô™¥±•Á…Ñ ¹)½¥¸¡Ğ¹Q•µÁ¥È ¤°€‰Í½¥…°¹©Í½¸ˆ¤(%ÍÑ½É”°•ÉÈ€èôÍ½¥…°¹9•İMÑ½É”¡ÍÑ…Ñ•A…Ñ ¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%É•µ½Ñ•5Õà€èô¡ÑÑÀ¹9•İM•ÉÙ•5Õà ¤($ ™Í½¥…°¹A%íMÑ½É”èÍÑ½É”°Ù•¹ÑÌèÍ½¥…°¹9•İÙ•¹Ñ!Õˆ ¥ô¤¹I•¥ÍÑ•È¡É•µ½Ñ•5Õà¤(%É•µ½Ñ”€èô¡ÑÑÁÑ•ÍĞ¹9•İM•ÉÙ•È¡É•µ½Ñ•5Õà¤(%‘•™•ÈÉ•µ½Ñ”¹±½Í” ¤((%…±¥••Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‰½‰•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%…±¥•5Õà€èô¡ÑÑÀ¹9•İM•ÉÙ•5Õà ¤(%‰½‰5Õà€èô¡ÑÑÀ¹9•İM•ÉÙ•5Õà ¤(%…±¥••Í­Ñ½À¹É•¥ÍÑ•ÉA$¡…±¥•5Õà¤(%‰½‰•Í­Ñ½À¹É•¥ÍÑ•ÉA$¡‰½‰5Õà¤(%…±¥”€èôÍ•ÑÕÁ•Í­Ñ½ÁUÍ•È¡Ğ°…±¥•5Õà°É•µ½Ñ”¹UI0°€‰…±¥•}”É”ˆ°€‰±¥”ˆ¤(%‰½ˆ€èôÍ•ÑÕÁ•Í­Ñ½ÁUÍ•È¡Ğ°‰½‰5Õà°É•µ½Ñ”¹UI0°€‰‰½‰}”É”ˆ°€‰	½ˆˆ¤((%É•ÍÁ½¹Í”€èô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°…±¥•5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½™É¥•¹‘Ì½É•ÅÕ•ÍĞˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰ÕÍ•É¹…µ”ˆè€‰‰½‰}”É”‰ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰™É¥•¹É•ÅÕ•ÍĞÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%Ù…È™É¥•¹‘I•ÅÕ•ÍĞÍ½¥…°¹É¥•¹‘I•ÅÕ•ÍÑY¥•Ü(%¥˜•ÉÈ€èô©Í½¸¹9•İ•½‘•È¡É•ÍÁ½¹Í”¹	½‘ä¤¹•½‘” ™™É¥•¹‘I•ÅÕ•ÍĞ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°‰½‰5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½™É¥•¹‘Ì½…•ÁĞˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰É•ÅÕ•ÍÑ}¥ˆè™É¥•¹‘I•ÅÕ•ÍĞ¹%ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰™É¥•¹…•ÁĞÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°…±¥•5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½É½½µÌˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰¹…µ”ˆè€‰¹ÉåÁÑ•I½½´‰ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰É•…Ñ”É½½´ÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%Ù…ÈÉ½½´Í½¥…°¹I½½µY¥•Ü(%¥˜•ÉÈ€èô©Í½¸¹9•İ•½‘•È¡É•ÍÁ½¹Í”¹	½‘ä¤¹•½‘” ™É½½´¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°…±¥•5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½É½½µÌ½¥¹Ù¥Ñ”ˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰É½½µ}¥ˆèÉ½½´¹%°€‰ÕÍ•É}¥ˆè‰½ˆ¹%ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰¥¹Ù¥Ñ”ÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô((%‰½‰M•ÉÙ•È€èô¡ÑÑÁÑ•ÍĞ¹9•İM•ÉÙ•È¡‰½‰5Õà¤(%‘•™•È‰½‰M•ÉÙ•È¹±½Í” ¤(%‰½‰Ù•¹ÑÌ°•ÉÈ€èôİ•‰Í½­•Ğ¹¥…° ‰İÌˆ­ÍÑÉ¥¹Ì¹QÉ¥µAÉ•™¥à¡‰½‰M•ÉÙ•È¹UI0°€‰¡ÑÑÀˆ¤¬ˆ½…Á¤½•Ù•¹ÑÌˆ°€ˆˆ°‰½‰M•ÉÙ•È¹UI0¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•™•È‰½‰Ù•¹ÑÌ¹±½Í” ¤(%Ñ¥µ”¹M±••À ÄÀÀ€¨Ñ¥µ”¹5¥±±¥Í•½¹¤(%Í•É•Ğ€èô€‰…±¥”µÑ¼µ‰½ˆµ”É”µÍ•É•Ğˆ(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°…±¥•5Õà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½É½½µÌ½µ•ÍÍ…”ˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì($$‰É½½µ}¥ˆèÉ½½´¹%°€‰±¥•¹Ñ}¥ˆè€‰‘•Í­Ñ½Àµ”É”´ÀÀÀÄˆ°€‰Ñ•áĞˆèÍ•É•Ğ°(%ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰•¹ÉåÁÑ•Í•¹ÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%|€ô‰½‰Ù•¹ÑÌ¹M•ÑI•…‘•…‘±¥¹”¡Ñ¥µ”¹9½Ü ¤¹‘ È€¨Ñ¥µ”¹M•½¹¤¤(%Ù…È•Ù•¹ĞÍ½¥…°¹Ù•¹Ğ(%¥˜•ÉÈ€èôİ•‰Í½­•Ğ¹)M=8¹I••¥Ù”¡‰½‰Ù•¹ÑÌ°€™•Ù•¹Ğ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜•Ù•¹Ğ¹5•ÍÍ…”€ôô¹¥°ñğ•Ù•¹Ğ¹5•ÍÍ…”¹Q•áĞ€„ôÍ•É•Ğñğ€…•Ù•¹Ğ¹5•ÍÍ…”¹¹ÉåÁÑ•ñğ•Ù•¹Ğ¹5•ÍÍ…”¹•ÉåÁÑ¥½¹…¥±•ñğ•Ù•¹Ğ¹5•ÍÍ…”¹M•¹‘•È¹%€„ô…±¥”¹%ì($%Ğ¹…Ñ…±˜ ‰	½ˆÉ••¥Ù•Õ¹•áÁ•Ñ••¹ÉåÁÑ••Ù•¹Ğè€”Øˆ°•Ù•¹Ğ¤(%ô(%Í•ÉÙ•ÉMÑ…Ñ”°•ÉÈ€èô½Ì¹I•…‘¥±”¡ÍÑ…Ñ•A…Ñ ¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜‰åÑ•Ì¹½¹Ñ…¥¹Ì¡Í•ÉÙ•ÉMÑ…Ñ”°mu‰åÑ”¡Í•É•Ğ¤¤ì($%Ğ¹…Ñ…° ‰½½É‘¥¹…Ñ½ÈÁ•ÉÍ¥ÍÑ•Ñİ¼µÁ…ÉÑä¡…ĞÁ±…¥¹Ñ•áĞˆ¤(%ô(%‰½‰!¥ÍÑ½Éä°•ÉÈ€èô½Ì¹I•…‘¥±”¡™¥±•Á…Ñ ¹)½¥¸¡‰½‰•Í­Ñ½À¹½¹™¥¥È°€‰¡…Ğµ¡¥ÍÑ½Éä¹©Í½¸ˆ¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜‰åÑ•Ì¹½¹Ñ…¥¹Ì¡‰½‰!¥ÍÑ½Éä°mu‰åÑ”¡Í•É•Ğ¤¤ì($%Ğ¹…Ñ…° ‰	½ˆ±½…°¡¥ÍÑ½ÉäÁ•ÉÍ¥ÍÑ•Á±…¥¹Ñ•áĞˆ¤(%ô)ô()™Õ¹ŒQ•ÍÑ1½…±=¹±åI•©•ÑÍI•µ½Ñ•¹‘½É•¥¹=É¥¥¸¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¡…¹‘±•È€èô‘•Í­Ñ½À¹±½…±=¹±ä¡¡ÑÑÀ¹!…¹‘±•ÉÕ¹Œ¡™Õ¹Œ¡Ü¡ÑÑÀ¹I•ÍÁ½¹Í•]É¥Ñ•È°|€©¡ÑÑÀ¹I•ÅÕ•ÍĞ¤ì($%Ü¹]É¥Ñ•!•…‘•È¡¡ÑÑÀ¹MÑ…ÑÕÍ9½½¹Ñ•¹Ğ¤(%ô¤¤((%É•ÅÕ•ÍĞ€èô¡ÑÑÁÑ•ÍĞ¹9•İI•ÅÕ•ÍĞ¡¡ÑÑÀ¹5•Ñ¡½‘•Ğ°€ˆ¼ˆ°¹¥°¤(%É•ÅÕ•ÍĞ¹I•µ½Ñ•‘‘È€ô€ˆÈÀÌ¸À¸ÄÄÌ¸ÄÀèĞÔØÜˆ(%É•ÍÁ½¹Í”€èô¡ÑÑÁÑ•ÍĞ¹9•İI•½É‘•È ¤(%¡…¹‘±•È¹M•ÉÙ•!QQ@¡É•ÍÁ½¹Í”°É•ÅÕ•ÍĞ¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ½É‰¥‘‘•¸ì($%Ğ¹…Ñ…±˜ ‰É•µ½Ñ”É•ÅÕ•ÍĞÍÑ…ÑÕÌô•ˆ°É•ÍÁ½¹Í”¹½‘”¤(%ô((%É•ÅÕ•ÍĞ€ô¡ÑÑÁÑ•ÍĞ¹9•İI•ÅÕ•ÍĞ¡¡ÑÑÀ¹5•Ñ¡½‘•Ğ°€ˆ¼ˆ°¹¥°¤(%É•ÅÕ•ÍĞ¹I•µ½Ñ•‘‘È€ô€ˆÄÈÜ¸À¸À¸ÄèĞÔØÜˆ(%É•ÅÕ•ÍĞ¹!•…‘•È¹M•Ğ ‰=É¥¥¸ˆ°€‰¡ÑÑÁÌè¼½•á…µÁ±”¹Ñ•ÍĞˆ¤(%É•ÍÁ½¹Í”€ô¡ÑÑÁÑ•ÍĞ¹9•İI•½É‘•È ¤(%¡…¹‘±•È¹M•ÉÙ•!QQ@¡É•ÍÁ½¹Í”°É•ÅÕ•ÍĞ¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ½É‰¥‘‘•¸ì($%Ğ¹…Ñ…±˜ ‰™½É•¥¸½É¥¥¸ÍÑ…ÑÕÌô•ˆ°É•ÍÁ½¹Í”¹½‘”¤(%ô((%É•ÅÕ•ÍĞ€ô¡ÑÑÁÑ•ÍĞ¹9•İI•ÅÕ•ÍĞ¡¡ÑÑÀ¹5•Ñ¡½‘•Ğ°€ˆ¼ˆ°¹¥°¤(%É•ÅÕ•ÍĞ¹I•µ½Ñ•‘‘È€ô€ˆÄÈÜ¸À¸À¸ÄèĞÔØÜˆ(%É•ÅÕ•ÍĞ¹!•…‘•È¹M•Ğ ‰=É¥¥¸ˆ°€‰¡ÑÑÀè¼¼ÄÈÜ¸À¸À¸ÄèàÄààˆ¤(%É•ÍÁ½¹Í”€ô¡ÑÑÁÑ•ÍĞ¹9•İI•½É‘•È ¤(%¡…¹‘±•È¹M•ÉÙ•!QQ@¡É•ÍÁ½¹Í”°É•ÅÕ•ÍĞ¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ9½½¹Ñ•¹Ğì($%Ğ¹…Ñ…±˜ ‰±½…°½É¥¥¸ÍÑ…ÑÕÌô•ˆ°É•ÍÁ½¹Í”¹½‘”¤(%ô)ô()™Õ¹ŒQ•ÍÑ•Í­Ñ½ÁAÉ•™±¥¡Ñ¹‘1½…±1½½ÕĞ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹µÔ¹1½¬ ¤(%‘•Í­Ñ½À¹½¹™¥œ¹M•ÍÍ¥½¹Q½­•¸€ô€‰±½…°µÍ•ÍÍ¥½¸ˆ(%‘•Í­Ñ½À¹½¹™¥œ¹UÍ•É%€ô€‰ÕÍ•Èµ±½…°ˆ(%¥˜•ÉÈ€èô‘•Í­Ñ½À¹Í…Ù•½¹™¥1½­• ¤ì•ÉÈ€„ô¹¥°ì($%‘•Í­Ñ½À¹µÔ¹U¹±½¬ ¤($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹µÔ¹U¹±½¬ ¤(%µÕà€èô¡ÑÑÀ¹9•İM•ÉÙ•5Õà ¤(%‘•Í­Ñ½À¹É•¥ÍÑ•ÉA$¡µÕà¤((%É•ÅÕ•ÍĞ€èô¡ÑÑÁÑ•ÍĞ¹9•İI•ÅÕ•ÍĞ¡¡ÑÑÀ¹5•Ñ¡½‘•Ğ°€ˆ½…Á¤½ÁÉ•™±¥¡Ğˆ°¹¥°¤(%É•ÍÁ½¹Í”€èô¡ÑÑÁÑ•ÍĞ¹9•İI•½É‘•È ¤(%µÕà¹M•ÉÙ•!QQ@¡É•ÍÁ½¹Í”°É•ÅÕ•ÍĞ¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ñğ€…ÍÑÉ¥¹Ì¹½¹Ñ…¥¹Ì¡É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤°€‰ÉÕ¹Ñ¥µ•}É•…‘äˆ¤ñğ€…ÍÑÉ¥¹Ì¹½¹Ñ…¥¹Ì¡É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤°€‰…‘µ¥¹¥ÍÑÉ…Ñ½Èˆ¤ì($%Ğ¹…Ñ…±˜ ‰ÁÉ•™±¥¡ĞÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%É•ÍÁ½¹Í”€ô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°µÕà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½±½½ÕĞˆ°µ…ÁmÍÑÉ¥¹u…¹åíô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰±½½ÕĞÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%½¹™¥œ°|€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜½¹™¥œ¹M•ÍÍ¥½¹Q½­•¸€„ô€ˆˆñğ½¹™¥œ¹UÍ•É%€„ô€ˆˆì($%Ğ¹…Ñ…±˜ ‰±½½ÕĞÉ•Ñ…¥¹•±½…°Í•ÍÍ¥½¸è€”Øˆ°½¹™¥œ¤(%ô)ô()™Õ¹ŒQ•ÍÑ•Í­Ñ½Á]¥¹ÑÕ¹I•Á…¥ÉUÍ•Í=İ¹•‘IÕ¹Ñ¥µ•¹‘I•½É‘ÍI•ÍÕ±Ğ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%±¥•¹ÑA…Ñ €èô™¥±•Á…Ñ ¹)½¥¸¡Ğ¹Q•µÁ¥È ¤°€‰±¥•¹Ğ¹•á”ˆ¤(%‘±±A…Ñ €èô™¥±•Á…Ñ ¹)½¥¸¡Ğ¹Q•µÁ¥È ¤°€‰İ¥¹ÑÕ¸¹‘±°ˆ¤(%¥˜•ÉÈ€èô½Ì¹]É¥Ñ•¥±”¡±¥•¹ÑA…Ñ °mu‰åÑ” ‰Ñ•ÍĞˆ¤°€Á¼ØÀÀ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜•ÉÈ€èô½Ì¹]É¥Ñ•¥±”¡‘±±A…Ñ °mu‰åÑ” ‰Ñ•ÍĞˆ¤°€Á¼ØÀÀ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹µÔ¹1½¬ ¤(%‘•Í­Ñ½À¹½¹™¥œ¹±¥•¹ÑA…Ñ €ô±¥•¹ÑA…Ñ (%‘•Í­Ñ½À¹½¹™¥œ¹]¥¹ÑÕ¹10€ô‘±±A…Ñ (%‘•Í­Ñ½À¹½¹™¥œ¹QÕ¹9…µ”€ô€‰Y¥ÉÑÕ…±18ˆ(%‘•Í­Ñ½À¹µÔ¹U¹±½¬ ¤(%…±±•€èô™…±Í”(%‘•Í­Ñ½À¹É•Á…¥ÉIÕ¹¹•È€ô™Õ¹Œ¡|½¹Ñ•áĞ¹½¹Ñ•áĞ°½Ñ±¥•¹Ğ°½Ñ10°½Ñ9…µ”ÍÑÉ¥¹œ¤€¡]¥¹ÑÕ¹I•Á…¥ÉI•ÍÕ±Ğ°•ÉÉ½È¤ì($%…±±•€ôÑÉÕ”($%¥˜½Ñ±¥•¹Ğ€„ô±¥•¹ÑA…Ñ ñğ½Ñ10€„ô‘±±A…Ñ ñğ½Ñ9…µ”€„ô€‰Y¥ÉÑÕ…±18ˆì($$%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•É•Á…¥ÈÉÕ¹Ñ¥µ”±¥•¹Ğô•Ä‘±°ô•Ä¹…µ”ô•Äˆ°½Ñ±¥•¹Ğ°½Ñ10°½Ñ9…µ”¤($%ô($%É•ÑÕÉ¸]¥¹ÑÕ¹I•Á…¥ÉI•ÍÕ±Ñì($$%‘…ÁÑ•É9…µ”è€‰Y¥ÉÑÕ…±18ˆ°‘…ÁÑ•ÉU%è€‰ìÙÁİÀÌµ	´ÑÔÀµÕµÌåÑÉÍôˆ°($$%%¹Ñ•É™…•%¹‘•àè€Øä°É¥Ù•ÉY•ÉÍ¥½¸è€ˆÀ¸ÄĞˆ°I•µ½Ù•‘%AØĞè€Ä°MÑ…‰±•%‘•¹Ñ¥ÑäèÑÉÕ”°($%ô°¹¥°(%ô(%µÕà€èô¡ÑÑÀ¹9•İM•ÉÙ•5Õà ¤(%‘•Í­Ñ½À¹É•¥ÍÑ•ÉA$¡µÕà¤(%É•ÍÁ½¹Í”€èô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°µÕà°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½¹•Ñİ½É¬½É•Á…¥Èˆ°µ…ÁmÍÑÉ¥¹u…¹åíô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ñğ€……±±•ñğ€…ÍÑÉ¥¹Ì¹½¹Ñ…¥¹Ì¡É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤°€‰ÍÑ…‰±•}¥‘•¹Ñ¥ÑäˆéÑÉÕ•€¤ì($%Ğ¹…Ñ…±˜ ‰É•Á…¥ÈÍÑ…ÑÕÌô•…±±•ô•Ø‰½‘äô•Ìˆ°É•ÍÁ½¹Í”¹½‘”°…±±•°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜¹•Ñİ½É¬¹MÑ…ÑÕÌ€„ô€‰ÍÑ½ÁÁ•ˆñğ¹•Ñİ½É¬¹1…ÍÑÉÉ½È€„ô€ˆˆñğ€…ÍÑÉ¥¹Ì¹½¹Ñ…¥¹Ì¡ÍÑÉ¥¹Ì¹)½¥¸¡¹•Ñİ½É¬¹1½Ì°€‰q¸ˆ¤°€‰]¥¹ÑÕ¸ƒ’ş»–’7šš~—¦k¢şˆ¤ì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•É•Á…¥É•¹•Ñİ½É¬ÍÑ…Ñ”è€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑ•Í­Ñ½ÁU%UÍ•Í1½‰‰å9…Ù¥…Ñ¥½¹¹‘Õ¥‘•‘M•ÑÕÀ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%¡Ñµ°°•ÉÈ€èôİ•‰ÍÍ•ÑÌ¹I•…‘¥±” ‰İ•ˆ½¥¹‘•à¹¡Ñµ°ˆ¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%™½È|°É•ÅÕ¥É•€èôÉ…¹”muÍÑÉ¥¹ì‰‘…Ñ„µÁ…”õp‰¡½µ•pˆˆ°€‰‘…Ñ„µÁ…”õp‰É½½µpˆˆ°€‰‘…Ñ„µÁ…”õp‰™É¥•¹‘Ípˆˆ°€‰‘…Ñ„µÁ…”õp‰¡…Ñpˆˆ°€‰‘…Ñ„µÁ…”õp‰™¥±•Ípˆˆ°€‰‘…Ñ„µÁ…”õp‰Í•ÑÑ¥¹Ípˆˆ°€‰‘…Ñ„µÍ•ÑÕÀµÍÑ•ÀõpˆÑpˆˆ°€‰¡½µ•)½¥¹½É´ˆ°€‰É½½µI•…‘å5•ÍÍ…”ˆ°€‰Í•ÑÑ¥¹ÍIÕ¹Ñ¥µ•Q•áĞˆ°€‰Í•ÑÑ¥¹ÍI•Á…¥É	ÕÑÑ½¸‰ôì($%¥˜€…‰åÑ•Ì¹½¹Ñ…¥¹Ì¡¡Ñµ°°mu‰åÑ”¡É•ÅÕ¥É•¤¤ì($$%Ğ¹…Ñ…±˜ ‰‘•Í­Ñ½ÀU$µ¥ÍÍ¥¹œ€•Äˆ°É•ÅÕ¥É•¤($%ô(%ô)ô()™Õ¹ŒQ•ÍÑ9•Ñİ½É­M¹…ÁÍ¡½Ñ%¹±Õ‘•ÍA••ÉY¥ÉÑÕ…±%A¹‘A…Ñ ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%ÍÑ…ÑÕÍA…Ñ €èô™¥±•Á…Ñ ¹)½¥¸¡‘•Í­Ñ½À¹½¹™¥¥È°€‰¹•Ñİ½É¬µÍÑ…ÑÕÌ¹©Í½¸ˆ¤(%ÍÑ…ÑÕÌ€èôÁÉ½Ñ½½°¹±¥•¹ÑMÑ…ÑÕÍì($%I½½µ%è€‰É½½´µÕ¤ˆ°9½‘•%è€‰…±¥”µ¹½‘”ˆ°Y¥ÉÑÕ…±%@è€ˆÄÀ¸ÈÌÄ¸À¸Èˆ°9•Ñİ½É¬è€ˆÄÀ¸ÈÌÄ¸À¸À¼ÄØˆ°($%A••ÉÌè€€€€€€muÁÉ½Ñ½½°¹A••Éíí9½‘•%è€‰‰½ˆµ¹½‘”ˆ°9…µ”è€‰	½ˆˆ°Y¥ÉÑÕ…±%@è€ˆÄÀ¸ÈÌÄ¸À¸Ì‰ô°í9½‘•%è€‰…É½°µ¹½‘”ˆ°9…µ”è€‰…É½°ˆ°Y¥ÉÑÕ…±%@è€ˆÄÀ¸ÈÌÄ¸À¸Ğ‰õô°($%¥É•ÑA••ÉÌèmuÍÑÉ¥¹ì‰‰½ˆµ¹½‘”‰ô°A••ÉA…Ñ¡Ìèµ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì‰‰½ˆµ¹½‘”ˆèÁÉ½Ñ½½°¹A••ÉA…Ñ¡@É@°€‰…É½°µ¹½‘”ˆèÁÉ½Ñ½½°¹A••ÉA…Ñ¡UAI•±…åô°($%I•±…åÙ…¥±…‰±”èÑÉÕ”°UAI•±…åI•…‘äèÑÉÕ”°9•Ñİ½É­A½±¥äèÁÉ½Ñ½½°¹9•Ñİ½É­A½±¥åM½¥…°°($%5¥¹•É…™Ñ19I•…‘äèÑÉÕ”°UÁ‘…Ñ•‘ĞèÑ¥µ”¹9½Ü ¤°(%ô(%•¹½‘•°|€èô©Í½¸¹5…ÉÍ¡…°¡ÍÑ…ÑÕÌ¤(%¥˜•ÉÈ€èô½Ì¹]É¥Ñ•¥±”¡ÍÑ…ÑÕÍA…Ñ °•¹½‘•°€Á¼ØÀÀ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹µÔ¹1½¬ ¤(%‘•Í­Ñ½À¹ÍÑ…ÑÕÍ¥±”€ôÍÑ…ÑÕÍA…Ñ (%‘•Í­Ñ½À¹¹•Ñİ½É¬€ô9•Ñİ½É­MÑ…Ñ•íMÑ…ÑÕÌè€‰½¹¹•Ñ•ˆ°I½½µ%è€‰É½½´µÕ¤ˆ°Y¥ÉÑÕ…±%@è€ˆÄÀ¸ÈÌÄ¸À¸Èˆ°1½ÌèmuÍÑÉ¥¹íõô(%‘•Í­Ñ½À¹µÔ¹U¹±½¬ ¤(%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜€…¹•Ñİ½É¬¹I•±…åÙ…¥±…‰±”ñğ€…¹•Ñİ½É¬¹UAI•±…åI•…‘äñğ€…¹•Ñİ½É¬¹5¥¹•É…™Ñ19I•…‘äñğ¹•Ñİ½É¬¹9•Ñİ½É­A½±¥ä€„ôÁÉ½Ñ½½°¹9•Ñİ½É­A½±¥åM½¥…°ñğ±•¸¡¹•Ñİ½É¬¹A••ÉÌ¤€„ô€Èñğ¹•Ñİ½É¬¹A••ÉÍlÁt¹9½‘•%€„ô€‰‰½ˆµ¹½‘”ˆñğ¹•Ñİ½É¬¹A••ÉÍlÁt¹A…Ñ €„ôÁÉ½Ñ½½°¹A••ÉA…Ñ¡@É@ñğ¹•Ñİ½É¬¹A••ÉÍlÁt¹Y¥ÉÑÕ…±%@€„ô€ˆÄÀ¸ÈÌÄ¸À¸Ìˆñğ¹•Ñİ½É¬¹A••ÉÍlÅt¹A…Ñ €„ôÁÉ½Ñ½½°¹A••ÉA…Ñ¡UAI•±…äì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•¹•Ñİ½É¬Á••ÈÍ¹…ÁÍ¡½Ğè€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑ±¥•¹Ñ1½QÉ…­¥¹UÍ•Í1¥Ù•¥É•ÑA••ÉM•Ğ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹Í…¹±¥•¹Ğ¡ÍÑÉ¥¹Ì¹9•İI•…‘•È¡ÍÑÉ¥¹Ì¹)½¥¸¡muÍÑÉ¥¹ì($$‰]¥É•Õ…ÉÉ•…‘äè…‘…ÁÑ•ÈõY¥ÉÑÕ…±18…‘‘É•ÍÌôÄÀ¸ÈÌÄ¸À¸È¹•Ñİ½É¬ôÄÀ¸ÈÌÄ¸À¸À¼ÄØµÑÔôÄÄÀÀˆ°($$‰‘¥É•ĞÁ…Ñ •ÍÑ…‰±¥Í¡•èÁ••Èõ‰½ˆ…‘‘ÈôÄäÈ¸À¸È¸ÈèÄÀÀÀˆ°($$‰‘¥É•ĞÁ…Ñ •ÍÑ…‰±¥Í¡•èÁ••Èõ‰½ˆ…‘‘ÈôÄäÈ¸À¸È¸ÈèÄÀÀÀˆ°($$‰‘¥É•ĞÁ…Ñ •ÍÑ…‰±¥Í¡•èÁ••Èõ¡…É±¥”…‘‘ÈôÄäÈ¸À¸È¸ÌèÄÀÀÀˆ°($$‰‘¥É•ĞÁ…Ñ •áÁ¥É•èÁ••Èõ‰½ˆ™…±±‰…¬õÉ•±…äˆ°(%ô°€‰q¸ˆ¤¤¤((%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜¹•Ñİ½É¬¹MÑ…ÑÕÌ€„ô€‰½¹¹•Ñ•ˆñğ¹•Ñİ½É¬¹Y¥ÉÑÕ…±%@€„ô€ˆÄÀ¸ÈÌÄ¸À¸Èˆñğ¹•Ñİ½É¬¹¥É•ÑA••ÉÌ€„ô€Äì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•¹•Ñİ½É¬ÍÑ…Ñ”è€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑ±¥•¹Ñ1½I•Á½ÉÑÍ‘…ÁÑ•É…¥±ÕÉ”¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹Í…¹±¥•¹Ğ¡ÍÑÉ¥¹Ì¹9•İI•…‘•È ‰±¥•¹ĞèÍÑ…ÉĞÙ¥ÉÑÕ…°…‘…ÁÑ•Èè½Á•¸]¥¹ÑÕ¸è…•ÍÌ‘•¹¥•‘q¸ˆ¤¤(%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜¹•Ñİ½É¬¹MÑ…ÑÕÌ€„ô€‰•ÉÉ½Èˆñğ€…ÍÑÉ¥¹Ì¹½¹Ñ…¥¹Ì¡¹•Ñİ½É¬¹1…ÍÑÉÉ½È°€‰]¥¹ÑÕ¸ˆ¤ì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•¹•Ñİ½É¬™…¥±ÕÉ”ÍÑ…Ñ”è€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑ±¥•¹Ñ1½I•Á½ÉÑÍQÉ…¹ÍÁ½ÉÑ=¹±å]¥Ñ¡¥É•Ñ¹‘Á½¥¹Ğ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹Í…¹±¥•¹Ğ¡ÍÑÉ¥¹Ì¹9•İI•…‘•È¡ÍÑÉ¥¹Ì¹)½¥¸¡muÍÑÉ¥¹ì($$‰±¥•¹ĞèÍÑ…ÉĞÙ¥ÉÑÕ…°…‘…ÁÑ•Èè½¹™¥ÕÉ”]¥¹ÑÕ¸è½‰©•Ğ…±É•…‘ä•á¥ÍÑÌˆ°($$‰‘¥É•ĞÁ…Ñ •ÍÑ…‰±¥Í¡•èÁ••Èõ‰½ˆ…‘‘ÈôÄÄÈ¸ĞÌ¸Ğä¸àÄèÄÈÌäÀˆ°(%ô°€‰q¸ˆ¤¤¤(%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜¹•Ñİ½É¬¹MÑ…ÑÕÌ€„ô€‰ÑÉ…¹ÍÁ½ÉÑ}½¹±äˆñğ¹•Ñİ½É¬¹¥É•ÑA••ÉÌ€„ô€Äñğ¹•Ñİ½É¬¹¥É•Ñ¹‘Á½¥¹ÑÍl‰‰½ˆ‰t€„ô€ˆÄÄÈ¸ĞÌ¸Ğä¸àÄèÄÈÌäÀˆì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•ÑÉ…¹ÍÁ½ÉĞµ½¹±äÍÑ…Ñ”è€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑ±¥•¹Ñ1½I•Á½ÉÑÍAÕ¹¡	•™½É•‘…ÁÑ•ÉI•ÍÕ±Ğ¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%‘•Í­Ñ½À°•ÉÈ€èô¹•İ•Í­Ñ½À¡Ğ¹Q•µÁ¥È ¤°±½œ¹9•Ü¡¥¼¹¥Í…É°€ˆˆ°€À¤¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘•Í­Ñ½À¹µÔ¹1½¬ ¤(%‘•Í­Ñ½À¹¹•Ñİ½É¬¹MÑ…ÑÕÌ€ô€‰ÍÑ…ÉÑ¥¹œˆ(%‘•Í­Ñ½À¹¹•Ñİ½É¬¹I½½µ%€ô€‰É½½´ˆ(%‘•Í­Ñ½À¹µÔ¹U¹±½¬ ¤(%‘•Í­Ñ½À¹Í…¹±¥•¹Ğ¡ÍÑÉ¥¹Ì¹9•İI•…‘•È ‰‘¥É•ĞÁ…Ñ •ÍÑ…‰±¥Í¡•èÁ••Èõ‰½ˆ…‘‘ÈôÄäà¸ÔÄ¸ÄÀÀ¸ÈÈèĞÔØİq¸ˆ¤¤(%|°¹•Ñİ½É¬€èô‘•Í­Ñ½À¹ÍÑ…Ñ•M¹…ÁÍ¡½Ğ ¤(%¥˜¹•Ñİ½É¬¹MÑ…ÑÕÌ€„ô€‰ÑÉ…¹ÍÁ½ÉÑ}½¹±äˆñğ¹•Ñİ½É¬¹¥É•Ñ¹‘Á½¥¹ÑÍl‰‰½ˆ‰t€„ô€ˆÄäà¸ÔÄ¸ÄÀÀ¸ÈÈèĞÔØÜˆì($%Ğ¹…Ñ…±˜ ‰Õ¹•áÁ•Ñ•ÁÕ¹ µ½¹±äÍÑ…Ñ”è€”Øˆ°¹•Ñİ½É¬¤(%ô)ô()™Õ¹ŒQ•ÍÑI½½µQ¥­•Ñ¥±•…¹	•Ñ½µ¥…±±åI•Á±…•¡Ğ€©Ñ•ÍÑ¥¹œ¹P¤ì(%Á…Ñ €èô™¥±•Á…Ñ ¹)½¥¸¡Ğ¹Q•µÁ¥È ¤°€‰É½½´µÑ¥­•Ğ¹ÑáĞˆ¤(%¥˜•ÉÈ€èôİÉ¥Ñ•I½½µQ¥­•Ğ¡Á…Ñ °€‰™¥ÉÍĞµÑ¥­•Ğˆ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜•ÉÈ€èôİÉ¥Ñ•I½½µQ¥­•Ğ¡Á…Ñ °€‰Í•½¹µÑ¥­•Ğˆ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%‘…Ñ„°•ÉÈ€èô½Ì¹I•…‘¥±”¡Á…Ñ ¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%¥˜ÍÑÉ¥¹œ¡‘…Ñ„¤€„ô€‰Í•½¹µÑ¥­•Ğˆì($%Ğ¹…Ñ…±˜ ‰Ñ¥­•Ğ™¥±”ô•Äìİ…¹ĞÉ•Á±…•µ•¹Ğˆ°‘…Ñ„¤(%ô)ô()™Õ¹Œ±½…±)M=9I•ÅÕ•ÍĞ¡Ğ€©Ñ•ÍÑ¥¹œ¹P°¡…¹‘±•È¡ÑÑÀ¹!…¹‘±•È°µ•Ñ¡½°Á…Ñ ÍÑÉ¥¹œ°Ù…±Õ”…¹ä¤€©¡ÑÑÁÑ•ÍĞ¹I•ÍÁ½¹Í•I•½É‘•Èì(%Ğ¹!•±Á•È ¤(%‰½‘ä°•ÉÈ€èô©Í½¸¹5…ÉÍ¡…°¡Ù…±Õ”¤(%¥˜•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%É•ÅÕ•ÍĞ€èô¡ÑÑÁÑ•ÍĞ¹9•İI•ÅÕ•ÍĞ¡µ•Ñ¡½°Á…Ñ °‰åÑ•Ì¹9•İI•…‘•È¡‰½‘ä¤¤(%É•ÅÕ•ÍĞ¹!•…‘•È¹M•Ğ ‰½¹Ñ•¹ĞµQåÁ”ˆ°€‰…ÁÁ±¥…Ñ¥½¸½©Í½¸ˆ¤(%É•ÍÁ½¹Í”€èô¡ÑÑÁÑ•ÍĞ¹9•İI•½É‘•È ¤(%¡…¹‘±•È¹M•ÉÙ•!QQ@¡É•ÍÁ½¹Í”°É•ÅÕ•ÍĞ¤(%É•ÑÕÉ¸É•ÍÁ½¹Í”)ô()™Õ¹ŒÍ•ÑÕÁ•Í­Ñ½ÁUÍ•È¡Ğ€©Ñ•ÍÑ¥¹œ¹P°¡…¹‘±•È¡ÑÑÀ¹!…¹‘±•È°½½É‘¥¹…Ñ½ÉUI0°ÕÍ•É¹…µ”°‘¥ÍÁ±…å9…µ”ÍÑÉ¥¹œ¤Í½¥…°¹UÍ•ÉY¥•Üì(%Ğ¹!•±Á•È ¤(%É•ÍÁ½¹Í”€èô±½…±)M=9I•ÅÕ•ÍĞ¡Ğ°¡…¹‘±•È°¡ÑÑÀ¹5•Ñ¡½‘A½ÍĞ°€ˆ½…Á¤½Í•ÑÕÀˆ°µ…ÁmÍÑÉ¥¹uÍÑÉ¥¹ì($$‰½½É‘¥¹…Ñ½É}ÕÉ°ˆè½½É‘¥¹…Ñ½ÉUI0°€‰ÕÍ•É¹…µ”ˆèÕÍ•É¹…µ”°€‰‘¥ÍÁ±…å}¹…µ”ˆè‘¥ÍÁ±…å9…µ”°€‰ÑÕ¹}¹…µ”ˆè€‰Y¥ÉÑÕ…±18µQ•ÍĞˆ°(%ô¤(%¥˜É•ÍÁ½¹Í”¹½‘”€„ô¡ÑÑÀ¹MÑ…ÑÕÍ=,ì($%Ğ¹…Ñ…±˜ ‰Í•ÑÕÀ€•ÌÍÑ…ÑÕÌô•‰½‘äô•Ìˆ°ÕÍ•É¹…µ”°É•ÍÁ½¹Í”¹½‘”°É•ÍÁ½¹Í”¹	½‘ä¹MÑÉ¥¹œ ¤¤(%ô(%Ù…ÈÉ•ÍÕ±ĞÍÑÉÕĞì($%UÍ•ÈÍ½¥…°¹UÍ•ÉY¥•Ü©Í½¸è‰ÕÍ•È‰€(%ô(%¥˜•ÉÈ€èô©Í½¸¹9•İ•½‘•È¡É•ÍÁ½¹Í”¹	½‘ä¤¹•½‘” ™É•ÍÕ±Ğ¤ì•ÉÈ€„ô¹¥°ì($%Ğ¹…Ñ…°¡•ÉÈ¤(%ô(%É•ÑÕÉ¸É•ÍÕ±Ğ¹UÍ•È)ô(