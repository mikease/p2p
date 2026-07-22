package chatcrypto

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
	"sort"
	"sync"

	"golang.org/x/crypto/hkdf"
	"virtual-lan/control/social"
)

const localHistoryVersion = 1

type encryptedHistoryFile struct {
	Version    int    `json:"version"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type historyData struct {
	Rooms map[string][]social.ChatMessageView `json:"rooms"`
}

// HistoryStore keeps decrypted messages only in memory and encrypts the whole
// on-disk cache with a key derived from the device's private identity.
type HistoryStore struct {
	mu   sync.Mutex
	path string
	key  []byte
	salt []byte
	data historyData
}

func OpenHistory(path string, devicePrivateKey []byte) (*HistoryStore, error) {
	if path == "" || len(devicePrivateKey) != 32 {
		return nil, errors.New("invalid local history configuration")
	}
	store := &HistoryStore{path: path, data: historyData{Rooms: make(map[string][]social.ChatMessageView)}}
	encoded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		store.salt = make([]byte, 32)
		if _, err := rand.Read(store.salt); err != nil {
			return nil, err
		}
		store.key, err = deriveHistoryKey(devicePrivateKey, store.salt)
		return store, err
	}
	if err != nil {
		return nil, err
	}
	var encrypted encryptedHistoryFile
	if err := json.Unmarshal(encoded, &encrypted); err != nil || encrypted.Version != localHistoryVersion {
		return nil, errors.New("decode encrypted local chat history")
	}
	store.salt, err = base64.RawStdEncoding.DecodeString(encrypted.Salt)
	if err != nil || len(store.salt) != 32 {
		return nil, errors.New("decode local chat history salt")
	}
	store.key, err = deriveHistoryKey(devicePrivateKey, store.salt)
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
		return nil, errors.New("decode encrypted local chat history payload")
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte("virtual-lan-local-chat-history-v1"))
	if err != nil {
		return nil, errors.New("decrypt local chat history")
	}
	if err := json.Unmarshal(plaintext, &store.data); err != nil {
		return nil, errors.New("decode local chat history")
	}
	if store.data.Rooms == nil {
		store.data.Rooms = make(map[string][]social.ChatMessageView)
	}
	return store, nil
}

func (s *HistoryStore) Merge(messages []social.ChatMessageView) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, message := range messages {
		if message.ID == "" || message.RoomID == "" || message.Text == "" || message.DecryptionFailed {
			continue
		}
		message.Envelope = nil
		existing := s.data.Rooms[message.RoomID]
		found := false
		for index := range existing {
			if existing[index].ID == message.ID {
				existing[index] = message
				found = true
				changed = true
				break
			}
		}
		if !found {
			existing = append(existing, message)
			changed = true
		}
		sort.Slice(existing, func(i, j int) bool { return existing[i].Sequence < existing[j].Sequence })
		if len(existing) > 1000 {
			existing = append([]social.ChatMessageView(nil), existing[len(existing)-1000:]...)
		}
		s.data.Rooms[message.RoomID] = existing
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

func (s *HistoryStore) List(roomID string, after uint64, limit int) []social.ChatMessageView {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	messages := s.data.Rooms[roomID]
	start := 0
	if after > 0 {
		for start < len(messages) && messages[start].Sequence <= after {
			start++
		}
	} else if len(messages) > limit {
		start = len(messages) - limit
	}
	end := start + limit
	if end > len(messages) {
		end = len(messages)
	}
	return append([]social.ChatMessageView(nil), messages[start:end]...)
}

func (s *HistoryStore) saveLocked() error {
	plaintext, err := json.Marshal(s.data)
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
	encrypted := encryptedHistoryFile{
		Version: localHistoryVersion, Salt: base64.RawStdEncoding.EncodeToString(s.salt),
		Nonce:      base64.RawStdEncoding.EncodeToString(nonce),
		Ciphertext: base64.RawStdEncoding.EncodeToString(aead.Seal(nil, nonce, plaintext, []byte("virtual-lan-local-chat-history-v1"))),
	}
	encoded, err := json.MarshalIndent(encrypted, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".chat-history-*.tmp")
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
		return fmt.Errorf("replace encrypted local chat history: %w", err)
	}
	return nil
}

func deriveHistoryKey(devicePrivateKey, salt []byte) ([]byte, error) {
	reader := hkdf.New(sha256.New, devicePrivateKey, salt, []byte("virtual-lan-local-chat-history-key-v1"))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, err
	}
	return key, nil
}
