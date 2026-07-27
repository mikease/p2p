package networkservice

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"virtual-lan/control/protocol"
)

func TestManagerRejectsIncompleteOrMissingRuntime(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(StartRequest{}); err == nil {
		t.Fatal("incomplete start request was accepted")
	}
	err = manager.Start(StartRequest{
		Coordinator: "https://example.test", RoomID: "room", Name: "Alice", TunName: "VirtualLAN", RoomTicket: "ticket",
	})
	if err == nil {
		t.Fatal("missing trusted runtime was accepted")
	}
}

func TestStateDoesNotReportConnectedWhenTunFailed(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "status.json")
	encoded, _ := json.Marshal(protocol.ClientStatus{
		RoomID: "room", VirtualIP: "10.231.0.2", DirectPeers: []string{"bob"},
		DirectEndpoints: map[string]string{"bob": "112.43.49.81:12390"}, TunReady: false,
		TunError: "open Wintun: device is not ready", UpdatedAt: time.Now(),
	})
	if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	manager.command = &exec.Cmd{}
	manager.statusFile = statusPath
	manager.state = State{Running: true, Status: "starting", RoomID: "room"}
	state := manager.State()
	if state.Status != "transport_only" || state.DirectPeers != 1 || state.DirectEndpoints["bob"] != "112.43.49.81:12390" {
		t.Fatalf("unexpected state: %#v", state)
	}
	if state.LastError != "open Wintun: device is not ready" {
		t.Fatalf("last error=%q", state.LastError)
	}
}

func TestStateReportsAdapterFailureWithoutDirectPath(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "status.json")
	encoded, _ := json.Marshal(protocol.ClientStatus{
		RoomID: "room", VirtualIP: "10.231.0.2", TunError: "configure Wintun: device is not ready", UpdatedAt: time.Now(),
	})
	if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	manager.command = &exec.Cmd{}
	manager.statusFile = statusPath
	manager.state = State{Running: true, Status: "starting", RoomID: "room"}
	state := manager.State()
	if state.Status != "error" || state.LastError != "configure Wintun: device is not ready" {
		t.Fatalf("unexpected state: %#v", state)
	}
}

func TestWriteSecretAtomicallyReplacesContents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ticket.txt")
	if err := writeSecret(path, "first"); err != nil {
		t.Fatal(err)
	}
	if err := writeSecret(path, "second"); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || string(data) != "second" {
		t.Fatalf("secret=%q err=%v", data, err)
	}
}
