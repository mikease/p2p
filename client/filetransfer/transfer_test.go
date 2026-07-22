package filetransfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransferPausesResumesAndVerifiesWholeFile(t *testing.T) {
	directory := t.TempDir()
	sourcePath := filepath.Join(directory, "source.bin")
	source := make([]byte, int(ChunkSize*2+12345))
	for index := range source {
		source[index] = byte((index * 31) % 251)
	}
	if err := os.WriteFile(sourcePath, source, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, modTime, err := Inspect(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	manifest.TransferID = "file-test-resume"
	manifest.AccessToken, err = NewAccessToken()
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer()
	t.Cleanup(func() { _ = server.Close() })
	port, err := server.Listen("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddOffer(Source{Manifest: manifest, Path: sourcePath, ModTime: modTime}); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(directory, "received.bin")
	ctx, cancel := context.WithCancel(context.Background())
	err = Receive(ctx, fmt.Sprintf("127.0.0.1:%d", port), manifest, destination, ReceiveOptions{Progress: func(progress Progress) {
		if progress.CompletedChunks == 1 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("paused receive error=%v", err)
	}
	part, metadata := PartialPaths(destination)
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("partial file missing: %v", err)
	}
	if _, err := os.Stat(metadata); err != nil {
		t.Fatalf("resume metadata missing: %v", err)
	}
	if err := Receive(context.Background(), fmt.Sprintf("127.0.0.1:%d", port), manifest, destination, ReceiveOptions{}); err != nil {
		t.Fatal(err)
	}
	received, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received, source) {
		t.Fatal("resumed file content differs from source")
	}
	if _, err := os.Stat(metadata); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resume metadata still exists: %v", err)
	}
}

func TestTransferRejectsBadTokenAndChangedSource(t *testing.T) {
	directory := t.TempDir()
	sourcePath := filepath.Join(directory, "source.bin")
	if err := os.WriteFile(sourcePath, bytes.Repeat([]byte("a"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, modTime, err := Inspect(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	manifest.TransferID = "file-test-security"
	manifest.AccessToken, _ = NewAccessToken()
	server := NewServer()
	t.Cleanup(func() { _ = server.Close() })
	port, err := server.Listen("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddOffer(Source{Manifest: manifest, Path: sourcePath, ModTime: modTime}); err != nil {
		t.Fatal(err)
	}
	badToken := manifest
	badToken.AccessToken, _ = NewAccessToken()
	if err := Receive(context.Background(), fmt.Sprintf("127.0.0.1:%d", port), badToken, filepath.Join(directory, "bad.bin"), ReceiveOptions{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad token error=%v", err)
	}
	changedTime := modTime.Add(2 * time.Second)
	if err := os.Chtimes(sourcePath, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	if err := Receive(context.Background(), fmt.Sprintf("127.0.0.1:%d", port), manifest, filepath.Join(directory, "changed.bin"), ReceiveOptions{}); !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("changed source error=%v", err)
	}
}

func TestDestinationRequiresExplicitAbsoluteNonSystemPath(t *testing.T) {
	if _, err := ValidateDestination("relative.bin"); err == nil {
		t.Fatal("relative destination was accepted")
	}
	destination := filepath.Join(t.TempDir(), "safe.bin")
	validated, err := ValidateDestination(destination)
	if err != nil || validated != destination {
		t.Fatalf("validated=%q err=%v", validated, err)
	}
	if _, err := ValidateDestination(t.TempDir()); err == nil {
		t.Fatal("directory destination was accepted")
	}
}

func TestReceiveSafelyReplacesExistingFile(t *testing.T) {
	directory := t.TempDir()
	sourcePath := filepath.Join(directory, "source.bin")
	content := bytes.Repeat([]byte("replace-me"), 160000)
	if err := os.WriteFile(sourcePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, modTime, err := Inspect(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	manifest.TransferID = "replace-transfer"
	manifest.AccessToken, _ = NewAccessToken()
	server := NewServer()
	t.Cleanup(func() { _ = server.Close() })
	port, err := server.Listen("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddOffer(Source{Manifest: manifest, Path: sourcePath, ModTime: modTime}); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(directory, "existing.bin")
	if err := os.WriteFile(destination, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := fmt.Sprintf("127.0.0.1:%d", port)
	if err := Receive(context.Background(), endpoint, manifest, destination, ReceiveOptions{AllowOverwrite: true}); err != nil {
		t.Fatal(err)
	}
	received, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(received, content) {
		t.Fatalf("replacement mismatch: bytes=%d err=%v", len(received), err)
	}
}

func TestReceiveCancellationInterruptsStalledChunk(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	requestReceived := make(chan struct{})
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer connection.Close()
		var request chunkRequest
		if readFrame(connection, &request) == nil {
			close(requestReceived)
		}
		buffer := make([]byte, 1)
		_, _ = connection.Read(buffer)
	}()
	manifest := Manifest{
		TransferID: "cancel-stalled", FileName: "stalled.bin", Size: 1, SHA256: strings.Repeat("a", 64),
		ChunkSize: ChunkSize, TotalChunks: 1, AccessToken: strings.Repeat("c", 43),
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	destination := filepath.Join(t.TempDir(), "stalled.bin")
	go func() {
		result <- Receive(ctx, listener.Addr().String(), manifest, destination, ReceiveOptions{})
	}()
	select {
	case <-requestReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("receiver did not issue a chunk request")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled receive error=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not interrupt the stalled chunk")
	}
}
