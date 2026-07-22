package filetransfer

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJobStoreEncryptsSensitiveStateAndReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file-jobs.json")
	key := bytes.Repeat([]byte{7}, 32)
	store, err := OpenJobStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	record := validJobRecord(t.TempDir())
	if err := store.Replace([]JobRecord{record}); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{record.SourcePath, record.AccessToken, record.Manifest.FileName} {
		if bytes.Contains(onDisk, []byte(secret)) {
			t.Fatalf("encrypted job store leaked %q", secret)
		}
	}
	reloaded, err := OpenJobStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	records := reloaded.Records()
	if len(records) != 1 || records[0].SourcePath != record.SourcePath || records[0].AccessToken != record.AccessToken {
		t.Fatalf("reloaded records=%#v", records)
	}
	if _, err := OpenJobStore(path, bytes.Repeat([]byte{8}, 32)); err == nil {
		t.Fatal("wrong device key decrypted file jobs")
	}
}

func TestJobStoreRejectsTamperAndInvalidPaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file-jobs.json")
	key := bytes.Repeat([]byte{9}, 32)
	store, err := OpenJobStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	record := validJobRecord(t.TempDir())
	invalid := record
	invalid.SourcePath = "relative.bin"
	if err := store.Replace([]JobRecord{invalid}); err == nil {
		t.Fatal("relative source path was persisted")
	}
	if err := store.Replace([]JobRecord{record}); err != nil {
		t.Fatal(err)
	}
	encoded, _ := os.ReadFile(path)
	encoded[len(encoded)-3] ^= 1
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJobStore(path, key); err == nil {
		t.Fatal("tampered job store was accepted")
	}
}

func validJobRecord(directory string) JobRecord {
	manifest := Manifest{
		TransferID: "file-persist-1", FileName: "world.zip", Size: ChunkSize + 3,
		SHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ChunkSize: ChunkSize, TotalChunks: 2,
	}
	return JobRecord{
		TransferID: manifest.TransferID, Direction: "outgoing", Status: "accepted", RoomID: "room-1",
		SourcePath: filepath.Join(directory, "world.zip"), SourceModTime: time.Now().UTC(), Manifest: manifest,
		AccessToken: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", UpdatedAt: time.Now().UTC(),
	}
}
