package social

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"virtual-lan/control/protocol"
)

func TestSocialLifecyclePersists(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, err := NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := store.Register(registerRequest("alice", "Alice", "device-alice", 1))
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.Register(registerRequest("bob_01", "Bob", "device-bob", 2))
	if err != nil {
		t.Fatal(err)
	}
	aliceID, err := store.Authenticate(alice.Token)
	if err != nil {
		t.Fatal(err)
	}
	bobID, err := store.Authenticate(bob.Token)
	if err != nil {
		t.Fatal(err)
	}
	request, err := store.RequestFriend(aliceID, "bob_01")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptFriend(bobID, request.ID); err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateRoom(aliceID, "周末联机")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InviteFriend(aliceID, room.ID, bobID); err != nil {
		t.Fatal(err)
	}
	accessVersion, err := store.RoomDeviceAccess(aliceID, room.ID, "device-alice")
	if err != nil {
		t.Fatalf("authorized room device rejected: %v", err)
	}
	if err := store.AuthorizeNetworkIdentity(aliceID, room.ID, "device-alice", accessVersion, 1, registerRequest("alice", "Alice", "device-alice", 1).DevicePublicKey); err != nil {
		t.Fatalf("pinned network identity rejected: %v", err)
	}
	if err := store.AuthorizeRoomDevice(aliceID, room.ID, "device-bob"); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("wrong room device error=%v; want access denied", err)
	}
	bobSnapshot, err := store.Snapshot(bobID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobSnapshot.Friends) != 1 || len(bobSnapshot.Rooms) != 1 || bobSnapshot.Rooms[0].Name != "周末联机" {
		t.Fatalf("unexpected Bob snapshot: %#v", bobSnapshot)
	}

	reloaded, err := NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Authenticate(alice.Token); err != nil {
		t.Fatalf("persisted session rejected: %v", err)
	}
	reloadedSnapshot, err := reloaded.Snapshot(aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloadedSnapshot.Friends) != 1 || len(reloadedSnapshot.Rooms) != 1 {
		t.Fatalf("social state was not persisted: %#v", reloadedSnapshot)
	}
}

func TestFriendRemovalAndRequestCancellation(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_remove", "Alice", "device-alice-remove", 101))
	bob, _ := store.Register(registerRequest("bob_remove", "Bob", "device-bob-remove", 102))
	charlie, _ := store.Register(registerRequest("charlie_remove", "Charlie", "device-charlie-remove", 103))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	charlieID, _ := store.Authenticate(charlie.Token)

	request, err := store.RequestFriend(aliceID, "bob_remove")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteFriendRequest(charlieID, request.ID); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("unrelated request deletion error=%v", err)
	}
	if err := store.DeleteFriendRequest(aliceID, request.ID); err != nil {
		t.Fatal(err)
	}
	request, _ = store.RequestFriend(aliceID, "bob_remove")
	if err := store.AcceptFriend(bobID, request.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveFriend(charlieID, bobID); !errors.Is(err, ErrFriendNotFound) {
		t.Fatalf("unrelated friendship removal error=%v", err)
	}
	if err := store.RemoveFriend(aliceID, bobID); err != nil {
		t.Fatal(err)
	}
	aliceSnapshot, _ := store.Snapshot(aliceID)
	bobSnapshot, _ := store.Snapshot(bobID)
	if len(aliceSnapshot.Friends) != 0 || len(bobSnapshot.Friends) != 0 {
		t.Fatalf("friendship remained: alice=%#v bob=%#v", aliceSnapshot.Friends, bobSnapshot.Friends)
	}
}

func TestRoomMemberLeavesAndOwnerDeletes(t *testing.T) {
	store, _ := NewStore("")
	aliceRegistration := registerRequest("alice_room_remove", "Alice", "device-alice-room-remove", 104)
	bobRegistration := registerRequest("bob_room_remove", "Bob", "device-bob-room-remove", 105)
	alice, _ := store.Register(aliceRegistration)
	bob, _ := store.Register(bobRegistration)
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Disposable Room")
	joined, _ := store.JoinRoom(bobID, room.InviteCode)
	oldEpoch := joined.ChatKeyEpoch
	oldVersion, _ := store.RoomDeviceAccess(bobID, room.ID, bobRegistration.DeviceID)

	deleted, err := store.LeaveOrDeleteRoom(bobID, room.ID)
	if err != nil || deleted {
		t.Fatalf("member leave deleted=%t err=%v", deleted, err)
	}
	if err := store.AuthorizeTicket(bobID, room.ID, bobRegistration.DeviceID, oldVersion, 1); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("left member ticket error=%v", err)
	}
	aliceSnapshot, _ := store.Snapshot(aliceID)
	if len(aliceSnapshot.Rooms) != 1 || len(aliceSnapshot.Rooms[0].Members) != 1 || aliceSnapshot.Rooms[0].ChatKeyEpoch <= oldEpoch {
		t.Fatalf("unexpected room after leave: %#v", aliceSnapshot.Rooms)
	}

	deleted, err = store.LeaveOrDeleteRoom(aliceID, room.ID)
	if err != nil || !deleted {
		t.Fatalf("owner delete deleted=%t err=%v", deleted, err)
	}
	if _, err := store.JoinRoom(bobID, room.InviteCode); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("deleted invite error=%v", err)
	}
	if _, err := store.RoomDeviceAccess(aliceID, room.ID, aliceRegistration.DeviceID); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("deleted room access error=%v", err)
	}
}

func TestRelayVoiceSignalRequiresPresenceAndRateLimits(t *testing.T) {
	store, _ := NewStore("")
	now := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	alice, _ := store.Register(registerRequest("alice_voice_store", "Alice", "device-alice-voice-store", 82))
	bob, _ := store.Register(registerRequest("bob_voice_store", "Bob", "device-bob-voice-store", 83))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Voice Store Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	envelope := protocol.VoiceEnvelope{
		Version: protocol.VoiceEncryptionVersion, Algorithm: protocol.VoiceEncryptionAlgorithm,
		Nonce: base64.RawStdEncoding.EncodeToString(make([]byte, 12)), Ciphertext: base64.RawStdEncoding.EncodeToString(make([]byte, 17)),
	}
	now = now.Add(31 * time.Second)
	_, _ = store.Authenticate(alice.Token)
	if _, err := store.RelayVoiceSignal(aliceID, "device-alice-voice-store", room.ID, bobID, "device-bob-voice-store", "call_store_01", "signal_offline_01", "invite", envelope); !errors.Is(err, ErrVoiceRecipientOffline) {
		t.Fatalf("offline recipient err=%v", err)
	}
	_, _ = store.Authenticate(bob.Token)
	for index := 0; index < 30; index++ {
		signalID := fmt.Sprintf("signal_rate_%02d", index)
		if _, err := store.RelayVoiceSignal(aliceID, "device-alice-voice-store", room.ID, bobID, "device-bob-voice-store", "call_store_01", signalID, "invite", envelope); err != nil {
			t.Fatalf("signal %d: %v", index, err)
		}
	}
	if _, err := store.RelayVoiceSignal(aliceID, "device-alice-voice-store", room.ID, bobID, "device-bob-voice-store", "call_store_01", "signal_rate_30", "invite", envelope); !errors.Is(err, ErrVoiceSignalRateLimited) {
		t.Fatalf("rate limit err=%v", err)
	}
}

func TestRelayVoiceSignalRequiresTargetDevicePresence(t *testing.T) {
	store, _ := NewStore("")
	now := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	aliceRequest := registerRequest("alice_voice_devices", "Alice", "alice-voice-device", 84)
	bobFirstRequest := registerRequest("bob_voice_devices", "Bob", "bob-voice-device-one", 85)
	alice, _ := store.Register(aliceRequest)
	bobFirst, _ := store.Register(bobFirstRequest)
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bobFirst.Token)
	bobSecondRequest := registerRequest("bob_voice_devices", "Bob", "bob-voice-device-two", 86)
	bobSecond, err := store.Login(LoginRequest{
		Username: bobSecondRequest.Username, Password: bobFirstRequest.Password,
		Credential: bobSecondRequest.Credential, DeviceID: bobSecondRequest.DeviceID,
		DevicePublicKey: bobSecondRequest.DevicePublicKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	room, _ := store.CreateRoom(aliceID, "Voice Device Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	now = now.Add(31 * time.Second)
	_, _ = store.Authenticate(alice.Token)
	_, _, _ = store.AuthenticateDevice(bobSecond.Token)
	envelope := protocol.VoiceEnvelope{
		Version: protocol.VoiceEncryptionVersion, Algorithm: protocol.VoiceEncryptionAlgorithm,
		Nonce: base64.RawStdEncoding.EncodeToString(make([]byte, 12)), Ciphertext: base64.RawStdEncoding.EncodeToString(make([]byte, 17)),
	}
	if _, err := store.RelayVoiceSignal(aliceID, aliceRequest.DeviceID, room.ID, bobID, bobFirstRequest.DeviceID, "call_devices_01", "signal_device_offline", "invite", envelope); !errors.Is(err, ErrVoiceRecipientOffline) {
		t.Fatalf("offline target device err=%v", err)
	}
	if _, err := store.RelayVoiceSignal(aliceID, aliceRequest.DeviceID, room.ID, bobID, bobSecondRequest.DeviceID, "call_devices_01", "signal_device_online", "invite", envelope); err != nil {
		t.Fatalf("online target device err=%v", err)
	}
}

func TestRoomChatPersistsIdempotencyUnreadAndReadCursor(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, _ := NewStore(statePath)
	alice, _ := store.Register(registerRequest("alice_chat", "Alice", "device-alice-chat", 20))
	bob, _ := store.Register(registerRequest("bob_chat", "Bob", "device-bob-chat", 21))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Chat Room")
	if _, err := store.JoinRoom(bobID, room.InviteCode); err != nil {
		t.Fatal(err)
	}
	envelope := encryptedEnvelope(store, room.ID, 1)
	message, created, recipients, err := store.SendRoomMessage(aliceID, room.ID, "client-msg-0001", envelope)
	if err != nil || !created || !message.Encrypted || message.Text != "" || message.Sequence != 1 || len(recipients) != 2 {
		t.Fatalf("send result message=%#v created=%t recipients=%v err=%v", message, created, recipients, err)
	}
	duplicate, created, recipients, err := store.SendRoomMessage(aliceID, room.ID, "client-msg-0001", envelope)
	if err != nil || created || duplicate.ID != message.ID || len(recipients) != 0 {
		t.Fatalf("idempotent retry message=%#v created=%t recipients=%v err=%v", duplicate, created, recipients, err)
	}
	history, err := store.ListRoomMessages(bobID, room.ID, 0, false, 50)
	if err != nil || len(history.Messages) != 1 || history.UnreadCount != 1 || history.ReadSequence != 0 {
		t.Fatalf("Bob history=%#v err=%v", history, err)
	}
	read, err := store.MarkRoomRead(bobID, room.ID, message.Sequence)
	if err != nil || read.UnreadCount != 0 || read.ReadSequence != message.Sequence {
		t.Fatalf("read result=%#v err=%v", read, err)
	}
	reloaded, err := NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	history, err = reloaded.ListRoomMessages(bobID, room.ID, 0, false, 50)
	if err != nil || len(history.Messages) != 1 || history.UnreadCount != 0 || history.Messages[0].ID != message.ID {
		t.Fatalf("persisted history=%#v err=%v", history, err)
	}
}

func TestRoomChatValidatesAndRateLimitsMessages(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_rate", "Alice", "device-alice-rate", 22))
	aliceID, _ := store.Authenticate(alice.Token)
	room, _ := store.CreateRoom(aliceID, "Rate Room")
	envelope := encryptedEnvelope(store, room.ID, 2)
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "short", envelope); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid client ID error=%v", err)
	}
	oversized := encryptedEnvelope(store, room.ID, 3)
	oversized.Ciphertext = base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("x", maxMessageBytes+17)))
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "client-too-long", oversized); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("oversized message error=%v", err)
	}
	for index := 0; index < 20; index++ {
		if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, fmt.Sprintf("client-%08d", index), encryptedEnvelope(store, room.ID, byte(index+4))); err != nil {
			t.Fatalf("message %d rejected: %v", index, err)
		}
	}
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "client-overlimit", encryptedEnvelope(store, room.ID, 30)); !errors.Is(err, ErrMessageRateLimited) {
		t.Fatalf("rate limit error=%v", err)
	}
}

func TestRoomChatEpochRotatesWithMembershipAndRejectsStaleOrIncompleteEnvelope(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_epoch", "Alice", "device-alice-epoch", 40))
	bob, _ := store.Register(registerRequest("bob_epoch", "Bob", "device-bob-epoch", 41))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Epoch Room")
	initialEpoch := room.ChatKeyEpoch
	if _, err := store.JoinRoom(bobID, room.InviteCode); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := store.Snapshot(aliceID)
	if snapshot.Rooms[0].ChatKeyEpoch <= initialEpoch || len(snapshot.Rooms[0].Members) != 2 || snapshot.Rooms[0].Members[1].DevicePublicKey == "" {
		t.Fatalf("room key metadata was not rotated/exposed: %#v", snapshot.Rooms[0])
	}
	stale := encryptedEnvelope(store, room.ID, 42)
	stale.KeyEpoch = initialEpoch
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "client-stale-0001", stale); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("stale epoch error=%v", err)
	}
	incomplete := encryptedEnvelope(store, room.ID, 43)
	delete(incomplete.WrappedKeys, bobID)
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "client-missing-001", incomplete); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing recipient error=%v", err)
	}
	beforeRemoval := snapshot.Rooms[0].ChatKeyEpoch
	if err := store.RemoveRoomMember(aliceID, room.ID, bobID); err != nil {
		t.Fatal(err)
	}
	snapshot, _ = store.Snapshot(aliceID)
	if snapshot.Rooms[0].ChatKeyEpoch <= beforeRemoval {
		t.Fatalf("key epoch did not rotate on removal: before=%d after=%d", beforeRemoval, snapshot.Rooms[0].ChatKeyEpoch)
	}
}

func TestRemovingAndReaddingMemberRevokesOldGrant(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice", "Alice", "device-alice", 5))
	bob, _ := store.Register(registerRequest("bob_03", "Bob", "device-bob", 6))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	request, _ := store.RequestFriend(aliceID, "bob_03")
	_ = store.AcceptFriend(bobID, request.ID)
	room, _ := store.CreateRoom(aliceID, "Room")
	_, _ = store.InviteFriend(aliceID, room.ID, bobID)
	oldVersion, err := store.RoomDeviceAccess(bobID, room.ID, "device-bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveRoomMember(aliceID, room.ID, bobID); err != nil {
		t.Fatal(err)
	}
	if err := store.AuthorizeTicket(bobID, room.ID, "device-bob", oldVersion, 1); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("removed membership authorization error=%v; want access denied", err)
	}
	_, _ = store.InviteFriend(aliceID, room.ID, bobID)
	newVersion, err := store.RoomDeviceAccess(bobID, room.ID, "device-bob")
	if err != nil {
		t.Fatal(err)
	}
	if newVersion <= oldVersion {
		t.Fatalf("rejoined access version=%d; want newer than %d", newVersion, oldVersion)
	}
	if err := store.AuthorizeTicket(bobID, room.ID, "device-bob", oldVersion, 1); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("old grant became valid after rejoin: %v", err)
	}
}

func TestLoginPinsLegacyDevicePublicKeyAndRejectsReplacement(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("alice", "Alice", "device-alice", 8)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)
	store.mu.Lock()
	store.state.Users[userID].DevicePublicKey = ""
	store.mu.Unlock()
	login := LoginRequest{Username: registration.Username, Credential: registration.Credential, DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey}
	if _, err := store.Login(login); err != nil {
		t.Fatalf("legacy key pinning failed: %v", err)
	}
	replacement := make([]byte, 32)
	for index := range replacement {
		replacement[index] = 9
	}
	login.DevicePublicKey = base64.RawStdEncoding.EncodeToString(replacement)
	if _, err := store.Login(login); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("replacement public key error=%v; want unauthorized", err)
	}
}

func TestPasswordLoginRegistersAdditionalDevice(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "social.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := registerRequest("multi_device", "Multi Device", "device-one", 31)
	first.Password = "correct horse battery staple"
	session, err := store.Register(first)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)

	second := registerRequest("multi_device", "Multi Device", "device-two", 32)
	login, err := store.Login(LoginRequest{
		Username: second.Username, Password: first.Password, Credential: second.Credential,
		DeviceID: second.DeviceID, DevicePublicKey: second.DevicePublicKey,
	})
	if err != nil {
		t.Fatalf("register second device through password login: %v", err)
	}
	if _, err := store.Authenticate(login.Token); err != nil {
		t.Fatalf("authenticate second device session: %v", err)
	}
	if _, ok := store.state.Users[userID].Devices[first.DeviceID]; !ok {
		t.Fatal("first device was lost")
	}
	if device, ok := store.state.Users[userID].Devices[second.DeviceID]; !ok || device.PublicKey != second.DevicePublicKey {
		t.Fatal("second device was not bound to account")
	}
}

func TestMultiDeviceActionsUseAuthenticatedDevice(t *testing.T) {
	store, _ := NewStore("")
	aliceFirst := registerRequest("alice_multi_actions", "Alice", "alice-device-one", 33)
	aliceFirst.Password = "correct horse battery staple"
	aliceSession, _ := store.Register(aliceFirst)
	aliceID, _ := store.Authenticate(aliceSession.Token)
	aliceSecond := registerRequest("alice_multi_actions", "Alice", "alice-device-two", 34)
	aliceSecondSession, err := store.Login(LoginRequest{Username: aliceSecond.Username, Password: aliceFirst.Password, Credential: aliceSecond.Credential, DeviceID: aliceSecond.DeviceID, DevicePublicKey: aliceSecond.DevicePublicKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, deviceID, err := store.AuthenticateDevice(aliceSecondSession.Token); err != nil || deviceID != aliceSecond.DeviceID {
		t.Fatalf("second session device=%q err=%v", deviceID, err)
	}
	bobRegistration := registerRequest("bob_multi_actions", "Bob", "bob-device", 35)
	bob, _ := store.Register(bobRegistration)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Multi Device Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	_, _ = store.Authenticate(bob.Token)
	envelope := protocol.VoiceEnvelope{Version: protocol.VoiceEncryptionVersion, Algorithm: protocol.VoiceEncryptionAlgorithm, Nonce: base64.RawStdEncoding.EncodeToString(make([]byte, 12)), Ciphertext: base64.RawStdEncoding.EncodeToString(make([]byte, 17))}
	signal, err := store.RelayVoiceSignal(aliceID, aliceSecond.DeviceID, room.ID, bobID, bobRegistration.DeviceID, "call_multi_01", "signal_multi_01", "invite", envelope)
	if err != nil || signal.SenderDevicePublicKey != aliceSecond.DevicePublicKey || signal.SenderDeviceID != aliceSecond.DeviceID {
		t.Fatalf("signal=%#v err=%v", signal, err)
	}
	legacyEnvelope := encryptedEnvelope(store, room.ID, 36)
	if _, _, _, err := store.SendRoomMessage(aliceID, room.ID, "client_multi_legacy", legacyEnvelope); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("multi-device legacy envelope err=%v", err)
	}
	if err := store.RemoveDevice(aliceID, aliceSecond.DeviceID, aliceFirst.DeviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(aliceSession.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("removed device session err=%v", err)
	}
}

func TestFileAcceptPersistsRecipientDevice(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_file_device", "Alice", "alice-file-device", 37))
	bobFirst := registerRequest("bob_file_device", "Bob", "bob-file-one", 38)
	bobFirst.Password = "correct horse battery staple"
	bob, _ := store.Register(bobFirst)
	bobSecond := registerRequest("bob_file_device", "Bob", "bob-file-two", 39)
	_, _ = store.Login(LoginRequest{Username: bobSecond.Username, Password: bobFirst.Password, Credential: bobSecond.Credential, DeviceID: bobSecond.DeviceID, DevicePublicKey: bobSecond.DevicePublicKey})
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Device File Room")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	transfer, _, err := store.ProposeFile(aliceID, room.ID, FileProposal{RecipientID: bobID, SenderNodeID: "alice-file-device", FileName: "file.bin", Size: 1, SHA256: strings.Repeat("a", 64), ChunkSize: FileChunkSize, SenderPort: 32145, AccessToken: strings.Repeat("t", 43)})
	if err != nil {
		t.Fatal(err)
	}
	accepted, _, err := store.UpdateFileTransferForDevice(bobID, bobSecond.DeviceID, transfer.ID, "accept")
	if err != nil || accepted.RecipientNodeID != bobSecond.DeviceID {
		t.Fatalf("accepted=%#v err=%v", accepted, err)
	}
}

func TestPasswordLoginRotatesCredentialAndMigratesLegacyAccount(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("password_user", "Password User", "device-password", 12)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)
	store.mu.Lock()
	passwordHash := store.state.Users[userID].PasswordHash
	store.mu.Unlock()
	if passwordHash == "" || strings.Contains(passwordHash, registration.Password) {
		t.Fatal("password was not stored as a one-way hash")
	}

	rotatedRaw := make([]byte, 32)
	for index := range rotatedRaw {
		rotatedRaw[index] = 13
	}
	rotated := base64.RawURLEncoding.EncodeToString(rotatedRaw)
	login := LoginRequest{
		Username: registration.Username, Password: registration.Password, Credential: rotated,
		DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey,
	}
	if _, err := store.Login(login); err != nil {
		t.Fatalf("password login failed: %v", err)
	}
	login.Password = "wrong-password"
	if _, err := store.Login(login); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong password error=%v; want unauthorized", err)
	}

	legacy := registerRequest("legacy_password", "Legacy", "device-legacy-password", 14)
	legacy.Password = ""
	if _, err := store.Register(legacy); err != nil {
		t.Fatal(err)
	}
	legacyLogin := LoginRequest{
		Username: legacy.Username, Password: "new-password-2026", Credential: legacy.Credential,
		DeviceID: legacy.DeviceID, DevicePublicKey: legacy.DevicePublicKey,
	}
	if _, err := store.Login(legacyLogin); err != nil {
		t.Fatalf("legacy password migration failed: %v", err)
	}
	legacyLogin.Credential = rotated
	if _, err := store.Login(legacyLogin); err != nil {
		t.Fatalf("migrated password login failed: %v", err)
	}
}

func TestPasswordResetRequiresBoundDeviceAndRevokesSessionsAndTickets(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("forgotten_password", "Forgotten Password", "device-recovery", 44)
	registration.Password = "old-password-2026"
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)
	room, _ := store.CreateRoom(userID, "Recovery Room")
	grant, err := store.RoomDeviceAccessWithIdentity(userID, room.ID, registration.DeviceID, registration.DevicePublicKey, registration.Credential)
	if err != nil {
		t.Fatal(err)
	}

	bad := PasswordResetRequest{
		Username: registration.Username, Credential: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{99}, 32)),
		DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey, NewPassword: "new-password-2026",
	}
	if _, err := store.ResetPassword(bad); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong device proof error=%v", err)
	}
	if _, err := store.Authenticate(session.Token); err != nil {
		t.Fatalf("failed recovery revoked session: %v", err)
	}

	request := PasswordResetRequest{
		Username: registration.Username, Credential: registration.Credential,
		DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey, NewPassword: "new-password-2026",
	}
	status, err := store.ResetPassword(request)
	if err != nil {
		t.Fatal(err)
	}
	if status.RevokedSessions != 1 || status.SecurityVersion <= grant.AccountVersion {
		t.Fatalf("unexpected reset status=%#v grant=%#v", status, grant)
	}
	if _, err := store.Authenticate(session.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old session error=%v", err)
	}
	if err := store.AuthorizeTicket(userID, room.ID, registration.DeviceID, grant.AccessVersion, grant.AccountVersion); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("old ticket error=%v", err)
	}
	login := LoginRequest{Username: registration.Username, Credential: registration.Credential, DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey, Password: registration.Password}
	if _, err := store.Login(login); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old password error=%v", err)
	}
	login.Password = request.NewPassword
	if _, err := store.Login(login); err != nil {
		t.Fatalf("new password login: %v", err)
	}
}

func TestGlobalNetworkAccessDoesNotRequireRoomAndIsRevocable(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("global_mesh", "Global Mesh", "device-global", 91)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)
	grant, err := store.GlobalNetworkDeviceAccessWithIdentity(userID, registration.DeviceID, registration.DevicePublicKey, registration.Credential)
	if err != nil {
		t.Fatalf("global access without room: %v", err)
	}
	if grant.AccessVersion != protocol.GlobalNetworkAccessVersion {
		t.Fatalf("global access version=%d", grant.AccessVersion)
	}
	if err := store.AuthorizeNetworkIdentity(userID, protocol.GlobalNetworkID, registration.DeviceID, grant.AccessVersion, grant.AccountVersion, registration.DevicePublicKey); err != nil {
		t.Fatalf("authorize global identity: %v", err)
	}
	if _, err := store.RevokeUserSessions(registration.Username); err != nil {
		t.Fatal(err)
	}
	if err := store.AuthorizeTicket(userID, protocol.GlobalNetworkID, registration.DeviceID, grant.AccessVersion, grant.AccountVersion); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("revoked global ticket error=%v", err)
	}
}

func TestAuthorizedNetworkDevicesEnforcesSocialPolicy(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("mesh_alice", "Alice", "mesh-device-alice", 92))
	bob, _ := store.Register(registerRequest("mesh_bob", "Bob", "mesh-device-bob", 93))
	charlie, _ := store.Register(registerRequest("mesh_charlie", "Charlie", "mesh-device-charlie", 94))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	charlieID, _ := store.Authenticate(charlie.Token)

	devices, err := store.AuthorizedNetworkDevices(aliceID, protocol.NetworkPolicySocial)
	if err != nil || len(devices) != 1 || devices[0].UserID != aliceID {
		t.Fatalf("initial social devices=%#v err=%v", devices, err)
	}
	request, _ := store.RequestFriend(aliceID, "mesh_bob")
	if err := store.AcceptFriend(bobID, request.ID); err != nil {
		t.Fatal(err)
	}
	room, _ := store.CreateRoom(aliceID, "Shared Access")
	if _, err := store.JoinRoom(charlieID, room.InviteCode); err != nil {
		t.Fatal(err)
	}
	devices, err = store.AuthorizedNetworkDevices(aliceID, protocol.NetworkPolicySocial)
	if err != nil || len(devices) != 3 {
		t.Fatalf("authorized social devices=%#v err=%v", devices, err)
	}
	accountDevices, _ := store.AuthorizedNetworkDevices(aliceID, protocol.NetworkPolicyAccount)
	if len(accountDevices) != 1 || accountDevices[0].UserID != aliceID {
		t.Fatalf("account policy devices=%#v", accountDevices)
	}
	allDevices, _ := store.AuthorizedNetworkDevices(aliceID, protocol.NetworkPolicyAll)
	if len(allDevices) != 3 {
		t.Fatalf("all policy devices=%#v", allDevices)
	}
	if err := store.RemoveFriend(aliceID, bobID); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveRoomMember(aliceID, room.ID, charlieID); err != nil {
		t.Fatal(err)
	}
	devices, err = store.AuthorizedNetworkDevices(aliceID, protocol.NetworkPolicySocial)
	if err != nil || len(devices) != 1 || devices[0].UserID != aliceID {
		t.Fatalf("revoked social devices=%#v err=%v", devices, err)
	}
}

func TestAccountSessionRevocationAndDisableInvalidateDataPlane(t *testing.T) {
	store, _ := NewStore("")
	registration := registerRequest("alice_sec", "Alice", "device-alice", 10)
	session, err := store.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := store.Authenticate(session.Token)
	room, err := store.CreateRoom(userID, "Secure Room")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := store.RoomDeviceAccessWithIdentity(userID, room.ID, registration.DeviceID, registration.DevicePublicKey, registration.Credential)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.RevokeUserSessions(registration.Username)
	if err != nil {
		t.Fatal(err)
	}
	if status.RevokedSessions != 1 || status.SecurityVersion <= grant.AccountVersion {
		t.Fatalf("unexpected revocation status: %#v grant=%#v", status, grant)
	}
	if _, err := store.Authenticate(session.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session error=%v; want unauthorized", err)
	}
	if err := store.AuthorizeTicket(userID, room.ID, registration.DeviceID, grant.AccessVersion, grant.AccountVersion); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("old ticket after session revocation error=%v; want access denied", err)
	}
	login := LoginRequest{
		Username: registration.Username, Credential: registration.Credential,
		DeviceID: registration.DeviceID, DevicePublicKey: registration.DevicePublicKey,
	}
	newSession, err := store.Login(login)
	if err != nil {
		t.Fatalf("login after session-only revocation failed: %v", err)
	}
	newGrant, err := store.RoomDeviceAccessWithIdentity(userID, room.ID, registration.DeviceID, registration.DevicePublicKey, registration.Credential)
	if err != nil || newGrant.AccountVersion != status.SecurityVersion {
		t.Fatalf("new account grant=%#v err=%v status=%#v", newGrant, err, status)
	}
	disabled, err := store.SetUserDisabled(registration.Username, true)
	if err != nil || !disabled.Disabled || disabled.RevokedSessions != 1 {
		t.Fatalf("disable status=%#v err=%v", disabled, err)
	}
	if _, err := store.Authenticate(newSession.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("disabled account session error=%v; want unauthorized", err)
	}
	if _, err := store.Login(login); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("disabled account login error=%v; want account disabled", err)
	}
	if err := store.AuthorizeTicket(userID, room.ID, registration.DeviceID, newGrant.AccessVersion, newGrant.AccountVersion); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("disabled account ticket error=%v; want access denied", err)
	}
	enabled, err := store.SetUserDisabled(registration.Username, false)
	if err != nil || enabled.Disabled {
		t.Fatalf("enable status=%#v err=%v", enabled, err)
	}
	if _, err := store.Login(login); err != nil {
		t.Fatalf("login after enable failed: %v", err)
	}
}

func TestRoomInviteRequiresFriendship(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice", "Alice", "device-alice", 3))
	bob, _ := store.Register(registerRequest("bob_02", "Bob", "device-bob", 4))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Room")
	if _, err := store.InviteFriend(aliceID, room.ID, bobID); !errors.Is(err, ErrFriendRequired) {
		t.Fatalf("expected friend requirement, got %v", err)
	}
}

func TestFileTransferRequiresRoomConsentAndValidStateTransitions(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "social.json")
	store, _ := NewStore(statePath)
	alice, _ := store.Register(registerRequest("alice_files", "Alice", "device-alice-files", 50))
	bob, _ := store.Register(registerRequest("bob_files", "Bob", "device-bob-files", 51))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Files Room")
	if _, err := store.JoinRoom(bobID, room.InviteCode); err != nil {
		t.Fatal(err)
	}
	proposal := FileProposal{
		RecipientID: bobID, SenderNodeID: "device-alice-files", FileName: "save-game.zip",
		Size: FileChunkSize + 7, SHA256: strings.Repeat("a", 64), ChunkSize: FileChunkSize,
		SenderPort: 32145, AccessToken: strings.Repeat("t", 43),
	}
	transfer, recipients, err := store.ProposeFile(aliceID, room.ID, proposal)
	if err != nil || transfer.Status != "proposed" || transfer.TotalChunks != 2 || transfer.RecipientNodeID != "" || len(recipients) != 1 || recipients[0] != bobID {
		t.Fatalf("proposal=%#v recipients=%v err=%v", transfer, recipients, err)
	}
	if _, _, err := store.UpdateFileTransfer(aliceID, transfer.ID, "accept"); !errors.Is(err, ErrFileTransferConflict) {
		t.Fatalf("sender accepted its own proposal: %v", err)
	}
	accepted, _, err := store.UpdateFileTransfer(bobID, transfer.ID, "accept")
	if err != nil || accepted.Status != "accepted" || accepted.RecipientNodeID != "device-bob-files" {
		t.Fatalf("accept=%#v err=%v", accepted, err)
	}
	if _, _, err := store.UpdateFileTransfer(aliceID, transfer.ID, "complete"); !errors.Is(err, ErrFileTransferConflict) {
		t.Fatalf("sender completed recipient download: %v", err)
	}
	completed, _, err := store.UpdateFileTransfer(bobID, transfer.ID, "complete")
	if err != nil || completed.Status != "completed" {
		t.Fatalf("complete=%#v err=%v", completed, err)
	}
	if _, _, err := store.UpdateFileTransfer(bobID, transfer.ID, "cancel"); !errors.Is(err, ErrFileTransferConflict) {
		t.Fatalf("completed transfer was cancelled: %v", err)
	}
	reloaded, err := NewStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := reloaded.ListFileTransfers(bobID)
	if err != nil || len(listed) != 1 || listed[0].Status != "completed" || listed[0].AccessToken != "" {
		t.Fatalf("persisted transfers=%#v err=%v", listed, err)
	}
}

func TestFileTransferRejectsUnsafeNamesAndWrongSenderDevice(t *testing.T) {
	store, _ := NewStore("")
	alice, _ := store.Register(registerRequest("alice_file_safe", "Alice", "device-alice-safe", 52))
	bob, _ := store.Register(registerRequest("bob_file_safe", "Bob", "device-bob-safe", 53))
	aliceID, _ := store.Authenticate(alice.Token)
	bobID, _ := store.Authenticate(bob.Token)
	room, _ := store.CreateRoom(aliceID, "Safe Files")
	_, _ = store.JoinRoom(bobID, room.InviteCode)
	proposal := FileProposal{
		RecipientID: bobID, SenderNodeID: "device-alice-safe", FileName: "ok.txt", Size: 1,
		SHA256: strings.Repeat("b", 64), ChunkSize: FileChunkSize, SenderPort: 33333, AccessToken: strings.Repeat("x", 43),
	}
	for _, name := range []string{"../payload.exe", `C:\\payload.exe`, "CON.txt", "bad?.txt"} {
		proposal.FileName = name
		if _, _, err := store.ProposeFile(aliceID, room.ID, proposal); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("unsafe name %q error=%v", name, err)
		}
	}
	proposal.FileName = "ok.txt"
	proposal.SenderNodeID = "device-other"
	if _, _, err := store.ProposeFile(aliceID, room.ID, proposal); !errors.Is(err, ErrRoomAccessDenied) {
		t.Fatalf("wrong sender device error=%v", err)
	}
}

func TestPersistenceFailuresRollBackMultiDeviceMutations(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	failingPath := t.TempDir() // Renaming the state file over a directory must fail.
	first := registerRequest("rollback_user", "Rollback", "device-rollback-1", 41)
	store.path = failingPath
	if _, err := store.Register(first); err == nil {
		t.Fatal("registration unexpectedly succeeded with an unwritable state target")
	}
	if len(store.state.Users) != 0 || len(store.state.Usernames) != 0 || len(store.state.Sessions) != 0 || len(store.state.SessionDevices) != 0 {
		t.Fatalf("failed registration leaked in-memory state: %#v", store.state)
	}

	store.path = ""
	firstSession, err := store.Register(first)
	if err != nil {
		t.Fatal(err)
	}
	userID, err := store.Authenticate(firstSession.Token)
	if err != nil {
		t.Fatal(err)
	}
	second := registerRequest(first.Username, first.DisplayName, "device-rollback-2", 42)
	secondLogin := LoginRequest{
		Username: first.Username, Password: first.Password, Credential: second.Credential,
		DeviceID: second.DeviceID, DevicePublicKey: second.DevicePublicKey,
	}
	store.path = failingPath
	if _, err := store.Login(secondLogin); err == nil {
		t.Fatal("device login unexpectedly succeeded with an unwritable state target")
	}
	if len(store.state.Users[userID].Devices) != 1 || len(store.state.Sessions) != 1 {
		t.Fatalf("failed login leaked device or session: user=%#v sessions=%#v", store.state.Users[userID], store.state.Sessions)
	}

	store.path = ""
	secondSession, err := store.Login(secondLogin)
	if err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateRoom(userID, "Rollback Room")
	if err != nil {
		t.Fatal(err)
	}
	originalVersion := store.state.Users[userID].SecurityVersion
	originalEpoch := store.state.Rooms[room.ID].ChatKeyEpoch
	store.path = failingPath
	if err := store.RemoveDevice(userID, second.DeviceID, first.DeviceID); err == nil {
		t.Fatal("device removal unexpectedly succeeded with an unwritable state target")
	}
	if len(store.state.Users[userID].Devices) != 2 || store.state.Users[userID].SecurityVersion != originalVersion || store.state.Rooms[room.ID].ChatKeyEpoch != originalEpoch {
		t.Fatalf("failed removal was not rolled back: user=%#v room=%#v", store.state.Users[userID], store.state.Rooms[room.ID])
	}
	if _, _, err := store.AuthenticateDevice(firstSession.Token); err != nil {
		t.Fatalf("failed removal revoked first device session: %v", err)
	}
	if _, deviceID, err := store.AuthenticateDevice(secondSession.Token); err != nil || deviceID != second.DeviceID {
		t.Fatalf("second device session changed after rollback: device=%q err=%v", deviceID, err)
	}
}

func registerRequest(username, displayName, deviceID string, fill byte) RegisterRequest {
	credential := make([]byte, 32)
	for index := range credential {
		credential[index] = fill
	}
	return RegisterRequest{
		Username: username, DisplayName: displayName, DeviceID: deviceID,
		DevicePublicKey: base64.RawStdEncoding.EncodeToString(credential),
		Credential:      base64.RawURLEncoding.EncodeToString(credential),
		Password:        "test-password-" + username,
	}
}

func encryptedEnvelope(store *Store, roomID string, fill byte) protocol.ChatEnvelope {
	store.mu.Lock()
	room := store.state.Rooms[roomID]
	epoch := room.ChatKeyEpoch
	members := make([]string, 0, len(room.Members))
	for userID := range room.Members {
		members = append(members, userID)
	}
	store.mu.Unlock()
	if fill == 0 {
		fill = 1
	}
	envelope := protocol.ChatEnvelope{
		Version: protocol.ChatEncryptionVersion, Algorithm: protocol.ChatEncryptionAlgorithm, KeyEpoch: epoch,
		EphemeralPublicKey: base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{fill}), 32))),
		Nonce:              base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{fill}), 12))),
		Ciphertext:         base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{fill}), 32))),
		WrappedKeys:        make(map[string]protocol.WrappedChatKey, len(members)),
	}
	for _, userID := range members {
		envelope.WrappedKeys[userID] = protocol.WrappedChatKey{
			Nonce:      base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{fill}), 12))),
			Ciphertext: base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{fill}), 48))),
		}
	}
	return envelope
}
