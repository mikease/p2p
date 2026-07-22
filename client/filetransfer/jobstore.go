package filetransfer

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/hkdf"
)

const (
	jobStoreVersion = 1
	maxStoredJobs   = 200
)

var jobStoreAAD = []byte("virtual-lan-file-jobs-v1")

type JobRecord struct {
	TransferID      string    `json:"transfer_id"`
	Direction       string    `json:"direction"`
	Status          string    `json:"status"`
	PreviousStatus  string    `json:"previous_status,omitempty"`
	RoomID          string    `json:"room_id"`
	SourcePath      string    `json:"source_path,omitempty"`
	SourceModTime   time.Time `json:"source_mod_time,omitempty"`
	Destination     string    `json:"destination,omitempty"`
	Manifest        Manifest  `json:"manifest"`
	AccessToken     string    `json:"access_token,omitempty"`
	CompletedBytes  int64     `json:"completed_bytes,omitempty"`
	CompletedChunks int       `json:"completed_chunks,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type encryptedJobFile struct {
	Version    int    `json:"version"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type jobData struct {
	Jobs []JobRecord `json:"jobs"`
}

// JobStore encrypts sensitive active-transfer state with a key derived from
// the local device identity. It never stores a plaintext source/destination
// path or access token on disk.
type JobStore struct {
	mu      sync.Mutex
	path    string
	key     []byte
	salt    []byte
	records []JobRecord
}

func OpenJobStore(path string, devicePrivateKey []byte) (*JobStore, error) {
	if path == "" || len(devicePrivateKey) != 32 {
		return nil, errors.New("invalid file job store configuration")
	}
	store := &JobStore{path: path}
	encoded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		store.salt = make([]byte, 32)
		if _, err := rand.Read(store.salt); err != nil {
			return nil, err
		}
		store.key, err = deriveJobStoreKey(devicePrivateKey, store.salt)
		return store, err
	}
	if err != nil {
		return nil, err
	}
	var encrypted encryptedJobFile
	if err := json.Unmarshal(encoded, &encrypted); err != nil || encrypted.Version != jobStoreVersion {
		return nil, errors.New("decode encrypted file job store")
	}
	store.salt, err = base64.RawStdEncoding.DecodeString(encrypted.Salt)
	if err != nil || len(store.salt) != 32 {
		return nil, errors.New("decode file job store salt")
	}
	store.key, err = deriveJobStoreKey(devicePrivateKey, store.salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(store.key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce, nonceErr := base64.RawStdEncoding.DecodeString(encrypted.Nonce)
	ciphertext, ciphertextErr := base64.RawStdEncoding.DecodeString(encrypted.Ciphertext)
	if nonceErr != nil || len(nonce) != aead.NonceSize() || ciphertextErr != nil {
		return nil, errors.New("decode encrypted file job payload")
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, jobStoreAAD)
	if err != nil {
		return nil, errors.New("decrypt local file jobs")
	}
	var data jobData
	if err := json.Unmarshal(plaintext, &data); err != nil || len(data.Jobs) > maxStoredJobs {
		return nil, errors.New("decode local file jobs")
	}
	for _, record := range data.Jobs {
		if err := validateJobRecord(record); err != nil {
			return nil, errors.New("invalid local file job")
		}
	}
	store.records = append([]JobRecord(nil), data.Jobs...)
	return store, nil
}

func (s *JobStore) Records() []JobRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]JobRecord(nil), s.records...)
}

func (s *JobStore) Replace(records []JobRecord) error {
	if len(records) > maxStoredJobs {
		return errors.New("too many local file jobs")
	}
	for _, record := range records {
		if err := validateJobRecord(record); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data := jobData{Jobs: append([]JobRecord(nil), records...)}
	plaintext, err := json.Marshal(data)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	encrypted := encryptedJobFile{
		Version: jobStoreVersion, Salt: base64.RawStdEncoding.EncodeToString(s.salt),
		Nonce: nonceString(nonce), Ciphertext: nonceString(aead.Seal(nil, nonce, plaintext, jobStoreAAD)),
	}
	encoded, err := json.MarshalIndent(encrypted, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".file-jobs-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace encrypted file job store: %w", err)
	}
	s.records = data.Jobs
	return nil
}

func validateJobRecord(record JobRecord) error {
	if record.TransferID == "" || record.RoomID == "" || record.Manifest.TransferID != record.TransferID {
		return errors.New("invalid file job identity")
	}
	if err := ValidateManifest(record.Manifest); err != nil {
		return err
	}
	if record.AccessToken != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(record.AccessToken)
		if err != nil || len(decoded) != 32 {
			return errors.New("invalid file job access token")
		}
	}
	if record.CompletedBytes < 0 || record.CompletedBytes > record.Manifest.Size || record.CompletedChunks < 0 || record.CompletedChunks > record.Manifest.TotalChunks {
		return errors.New("invalid file job progress")
	}
	switch record.Direction {
	case "outgoing":
		if !filepath.IsAbs(record.SourcePath) || record.Destination != "" {
			return errors.New("invalid outgoing file job path")
		}
	case "incoming":
		if !filepath.IsAbs(record.Destination) || record.SourcePath != "" {
			return errors.New("invalid incoming file job path")
		}
	default:
		return errors.New("invalid file job direction")
	}
	switch record.Status {
	case "accepting", "waiting", "accepted", "transferring", "paused", "failed", "completed", "cancel_pending", "cancelled":
	default:
		return errors.New("invalid file job status")
	}
	return nil
}

func deriveJobStoreKey(devicePrivateKey, salt []byte) ([]byte, error) {
	reader := hkdf.New(sha256.New, devicePrivateKey, salt, []byte("virtual-lan-file-job-key-v1"))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, err
	}
	return key, nil
}

func nonceString(value []byte) string { return base64.RawStdEncoding.EncodeToString(value) }
