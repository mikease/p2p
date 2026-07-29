package main

import (
	"bytes"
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

func TestDesktopRestoresEncryptedFileJobsPaused(t *testing.T) {
	configDir := t.TempDir()
	desktop, err := newDesktop(configDir, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(configDir, "private-world.zip")
	token := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	manifest := filetransfer.Manifest{
		TransferID: "file-restart-1", FileName: "world.zip", Size: 1,
		SHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ChunkSize: filetransfer.ChunkSize, TotalChunks: 1, AccessToken: token,
	}
	desktop.fileMu.Lock()
	desktop.fileJobs[manifest.TransferID] = &fileJob{
		Direction: "outgoing", Status: "accepted", RoomID: "room-1", SourcePath: sourcePath,
		SourceModTime: time.Now().UTC(), Manifest: manifest, UpdatedAt: time.Now().UTC(),
	}
	destination := filepath.Join(configDir, "cancelled-download.bin")
	partPath, _ := filetransfer.PartialPaths(destination)
	if err := os.WriteFile(partPath, []byte("partial"), 0o600); err != nil {
		desktop.fileMu.Unlock()
		t.Fatal(err)
	}
	incomingManifest := manifest
	incomingManifest.TransferID = "file-restart-cancel"
	desktop.fileJobs[incomingManifest.TransferID] = &fileJob{
		Direction: "incoming", Status: "cancel_pending", RoomID: "room-1", Destination: destination,
		Manifest: incomingManifest, UpdatedAt: time.Now().UTC(),
	}
	terminalDestination := filepath.Join(configDir, "cancelled-before-restart.bin")
	terminalPartPath, _ := filetransfer.PartialPaths(terminalDestination)
	if err := os.WriteFile(terminalPartPath, []byte("partial"), 0o600); err != nil {
		desktop.fileMu.Unlock()
		t.Fatal(err)
	}
	terminalManifest := manifest
	terminalManifest.TransferID = "file-restart-cancelled"
	desktop.fileJobs[terminalManifest.TransferID] = &fileJob{
		Direction: "incoming", Status: "cancelled", RoomID: "room-1", Destination: terminalDestination,
		Manifest: terminalManifest, UpdatedAt: time.Now().UTC(),
	}
	if err := desktop.persistFileJobsLocked(); err != nil {
		desktop.fileMu.Unlock()
		t.Fatal(err)
	}
	desktop.fileMu.Unlock()
	onDisk, err := os.ReadFile(filepath.Join(configDir, "file-jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(onDisk, []byte(sourcePath)) || bytes.Contains(onDisk, []byte(destination)) || bytes.Contains(onDisk, []byte(token)) {
		t.Fatal("desktop file job store leaked path or access token")
	}
	restarted, err := newDesktop(configDir, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	restarted.fileMu.Lock()
	restored := restarted.fileJobs[manifest.TransferID]
	restarted.fileMu.Unlock()
	if restored == nil || restored.Status != "paused" || restored.PreviousStatus != "accepted" || restored.SourcePath != sourcePath || restored.Manifest.AccessToken != token {
		t.Fatalf("restored job=%#v", restored)
	}
	if cancelled := restarted.fileJobs[incomingManifest.TransferID]; cancelled == nil || cancelled.Status != "cancel_pending" {
		t.Fatalf("restored cancellation=%#v", cancelled)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("cancelled partial survived restart: %v", err)
	}
	if terminal := restarted.fileJobs[terminalManifest.TransferID]; terminal != nil {
		t.Fatalf("terminal cancellation survived restart: %#v", terminal)
	}
	if _, err := os.Stat(terminalPartPath); !os.IsNotExist(err) {
		t.Fatalf("terminal cancelled partial survived restart: %v", err)
	}
}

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

func TestAutomaticFileDestinationUsesSafeUniqueName(t *testing.T) {
	dir := t.TempDir()
	first, err := automaticFileDestinationIn(dir, `..\world.zip`)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(first) != dir || filepath.Base(first) != "world.zip" {
		t.Fatalf("unexpected automatic destination: %q", first)
	}
	if err := os.WriteFile(first, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := automaticFileDestinationIn(dir, "world.zip")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(second) != "world (1).zip" {
		t.Fatalf("expected collision suffix, got %q", second)
	}
}

func TestPublicFileTransferReportsDirectRelayAndETA(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "network-status.json")
	desktop.mu.Lock()
	desktop.config.UserID = "user-alice"
	desktop.statusFile = statusPath
	desktop.network = NetworkState{Status: "connected", RoomID: protocol.GlobalNetworkID}
	desktop.mu.Unlock()
	status := protocol.ClientStatus{
		RoomID: protocol.GlobalNetworkID, NodeID: "node-alice", VirtualIP: "10.231.0.2", Network: "10.231.0.0/16",
		Peers: []protocol.Peer{{NodeID: "node-bob", VirtualIP: "10.231.0.3", UpdatedAt: time.Now().UTC()}}, DirectPeers: []string{"node-bob"},
		PeerPaths: map[string]string{"node-bob": protocol.PeerPathP2P}, RelayAvailable: true, UDPRelayReady: true, UpdatedAt: time.Now().UTC(),
	}
	writeStatus := func() {
		encoded, _ := json.Marshal(status)
		if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeStatus()
	transfer := social.FileTransferView{
		ID: "file-path", RoomID: "room-1", Sender: social.UserView{ID: "user-alice"},
		Recipient: social.UserView{ID: "user-bob"}, SenderNodeID: "node-alice", RecipientNodeID: "node-bob", Size: 1000,
	}
	desktop.fileMu.Lock()
	desktop.fileJobs[transfer.ID] = &fileJob{Direction: "outgoing", Status: "accepted", CompletedBytes: 400, BytesPerSecond: 100}
	desktop.fileMu.Unlock()
	public := desktop.publicFileTransfer(transfer)
	if public.TransportPath != protocol.PeerPathP2P || public.Local == nil || public.Local.ETASeconds != 6 {
		t.Fatalf("direct public transfer=%#v", public)
	}
	status.DirectPeers = nil
	status.PeerPaths["node-bob"] = protocol.PeerPathUDPRelay
	status.UpdatedAt = time.Now().UTC()
	writeStatus()
	if public = desktop.publicFileTransfer(transfer); public.TransportPath != protocol.PeerPathUDPRelay {
		t.Fatalf("relay transport path=%q", public.TransportPath)
	}
}

func TestReadClientStatusRequiresFreshGlobalNetwork(t *testing.T) {
	desktop, err := newDesktop(t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "status.json")
	desktop.mu.Lock()
	desktop.statusFile = statusPath
	desktop.network = NetworkState{Status: "connected", RoomID: protocol.GlobalNetworkID}
	desktop.mu.Unlock()
	write := func(status protocol.ClientStatus) {
		encoded, _ := json.Marshal(status)
		if err := os.WriteFile(statusPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(protocol.ClientStatus{RoomID: protocol.GlobalNetworkID, NodeID: "node-a", VirtualIP: "10.231.0.2", UpdatedAt: time.Now().UTC()})
	if status, err := desktop.readClientStatus("room-1"); err != nil || status.NodeID != "node-a" {
		t.Fatalf("fresh status=%#v err=%v", status, err)
	}
	if status, err := desktop.readClientStatus("room-2"); err != nil || status.NodeID != "node-a" {
		t.Fatalf("global network was not reusable by another room: status=%#v err=%v", status, err)
	}
	write(protocol.ClientStatus{RoomID: protocol.GlobalNetworkID, NodeID: "node-a", VirtualIP: "10.231.0.2", UpdatedAt: time.Now().Add(-time.Minute)})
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
