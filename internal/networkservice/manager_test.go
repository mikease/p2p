package networkservice

import (
	"io"
	"os"
	"path/filepath"
	"testing"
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
