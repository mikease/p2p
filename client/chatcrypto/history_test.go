package chatcrypto

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"virtual-lan/control/social"
)

func TestHistoryStoreEncryptsAtRestAndRejectsAnotherDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat-history.json")
	deviceKey := bytes.Repeat([]byte{7}, 32)
	store, err := OpenHistory(path, deviceKey)
	if err != nil {
		t.Fatal(err)
	}
	message := social.ChatMessageView{
		ID: "msg-1", RoomID: "room-1", ClientID: "client-1", Text: "classified-local-message",
		Sender: social.UserView{ID: "alice", DisplayName: "Alice"}, Sequence: 1, CreatedAt: time.Now(), Encrypted: true,
	}
	if err := store.Merge([]social.ChatMessageView{message}); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(onDisk, []byte(message.Text)) || bytes.Contains(onDisk, []byte(message.Sender.DisplayName)) {
		t.Fatalf("plaintext leaked into encrypted local history: %s", onDisk)
	}
	reloaded, err := OpenHistory(path, deviceKey)
	if err != nil {
		t.Fatal(err)
	}
	messages := reloaded.List("room-1", 0, 50)
	if len(messages) != 1 || messages[0].Text != message.Text {
		t.Fatalf("reloaded messages=%#v", messages)
	}
	if _, err := OpenHistory(path, bytes.Repeat([]byte{8}, 32)); err == nil {
		t.Fatal("another device key decrypted local history")
	}
}
