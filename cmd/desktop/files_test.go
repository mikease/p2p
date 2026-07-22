package main

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"virtual-lan/client/filetransfer"
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
)

func TestPublicFileTransferDoesNotExposeAccessToken(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	transfer := social.FileTransferView{ID: "file-1", AccessToken: "secret-token"}
	public := desktop.publicFileTransfer(transfer)
	if public.AccessToken != "" {
		t.Fatalf("local web response exposed access token: %q", public.AccessToken)
	}
}

func TestReadClientStatusRequiresFreshMatchingRoom(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "status.json")
	desktop.mu.Lock()
	desktop.statusFile = statusPath
	desktop.network = NetworkState{Status: "connected", RoomID: "room-1"}
	desktop.mu.Unlock()
	write := func(status protocol.ClientStatus) {
		encoded, _ := json.Marshal(status)
		if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(protocol.ClientStatus{RoomID: "room-1", NodeID: "node-a", VirtualIP: "10.231.0.2", UpdatedAt: time.Now().UTC()})
	if status, err := desktop.readClientStatus("room-1"); err != nil || status.NodeID != "node-a" {
		t.Fatalf("fresh status=%#v err=%v", status, err)
	}
	if _, err := desktop.readClientStatus("room-2"); err == nil {
		t.Fatal("mismatching room status was accepted")
	}
	write(protocol.ClientStatus{RoomID: "room-1", NodeID: "node-a", VirtualIP: "10.231.0.2", UpdatedAt: time.Now().Add(-time.Minute)})
	if _, err := desktop.readClientStatus("room-1"); err == nil {
		t.Fatal("stale virtual route status was accepted")
	}
}

func TestRemoteCancelRemovesIncomingPartialFiles(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "received.bin")
	part, metadata := filetransfer.PartialPaths(destination)
	if err := os.WriteFile(part, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadata, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	desktop.fileMu.Lock()
	desktop.fileJobs["file-1"] = &fileJob{Direction: "incoming", Status: "paused", Destination: destination}
	desktop.fileMu.Unlock()
	desktop.applyFileEvent(social.FileTransferView{ID: "file-1", Status: "cancelled"})
	for _, path := range []string{part, metadata} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cancel left partial path %s: %v", path, err)
		}
	}
}
