// Package secure provides authenticated end-to-end encryption for control,
// diagnostic, and broadcast/multicast fanout payloads.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
)

const (
	formatVersion = 1
	nonceSize     = 12
	maxSeenNonces = 4096
)

var (
	ErrUnknownPeer = errors.New("unknown peer key")
	ErrReplay      = errors.New("replayed encrypted packet")
)

type peerSession struct {
	publicKey string
	aead      cipher.AEAD
	seen      map[[nonceSize]byte]struct{}
	seenOrder [][nonceSize]byte
}

// Manager derives a distinct room-bound AEAD key for every peer pair.
type Manager struct {
	mu       sync.Mutex
	private  *ecdh.PrivateKey
	public   string
	localID  string
	room     string
	prefix   [4]byte
	counter  uint64
	sessions map[string]*peerSession
}

func New(private *ecdh.PrivateKey, localID, room string) (*Manager, error) {
	if private == nil || localID == "" || room == "" {
		return nil, errors.New("private key, local ID, and room are required")
	}
	m := &Manager{
		private:  private,
		public:   base64.RawStdEncoding.EncodeToString(private.PublicKey().Bytes()),
		localID:  localID,
		room:     room,
		sessions: make(map[string]*peerSession),
	}
	if _, err := rand.Read(m.prefix[:]); err != nil {
		return nil, err
	}
	return m, nil
}

// UpdatePeer installs or replaces the public key used for a room peer.
func (m *Manager) UpdatePeer(peerID, encodedPublicKey string) error {
	if peerID == "" || peerID == m.localID {
		return errors.New("invalid peer ID")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if current := m.sessions[peerID]; current != nil && current.publicKey == encodedPublicKey {
		return nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(encodedPublicKey)
	if err != nil {
		return fmt.Errorf("decode peer public key: %w", err)
	}
	public, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return fmt.Errorf("load peer public key: %w", err)
	}
	shared, err := m.private.ECDH(public)
	if err != nil {
		return fmt.Errorf("derive peer secret: %w", err)
	}
	key := deriveKey(shared, m.room, m.public, encodedPublicKey)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	m.sessions[peerID] = &peerSession{
		publicKey: encodedPublicKey,
		aead:      aead,
		seen:      make(map[[nonceSize]byte]struct{}),
	}
	return nil
}

func (m *Manager) RemoveExcept(live map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for peerID := range m.sessions {
		if !live[peerID] {
			delete(m.sessions, peerID)
		}
	}
}

func (m *Manager) Seal(peerID string, plaintext []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[peerID]
	if session == nil {
		return nil, ErrUnknownPeer
	}
	if m.counter == math.MaxUint64 {
		return nil, errors.New("encryption nonce counter exhausted")
	}
	m.counter++
	var nonce [nonceSize]byte
	copy(nonce[:4], m.prefix[:])
	binary.BigEndian.PutUint64(nonce[4:], m.counter)
	out := make([]byte, 1+nonceSize)
	out[0] = formatVersion
	copy(out[1:], nonce[:])
	out = session.aead.Seal(out, nonce[:], plaintext, m.aad(m.localID, peerID))
	return out, nil
}

func (m *Manager) Open(peerID string, sealed []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[peerID]
	if session == nil {
		return nil, ErrUnknownPeer
	}
	if len(sealed) < 1+nonceSize || sealed[0] != formatVersion {
		return nil, errors.New("invalid encrypted packet")
	}
	var nonce [nonceSize]byte
	copy(nonce[:], sealed[1:1+nonceSize])
	if _, exists := session.seen[nonce]; exists {
		return nil, ErrReplay
	}
	plaintext, err := session.aead.Open(nil, nonce[:], sealed[1+nonceSize:], m.aad(peerID, m.localID))
	if err != nil {
		return nil, fmt.Errorf("authenticate packet: %w", err)
	}
	if len(session.seenOrder) == maxSeenNonces {
		delete(session.seen, session.seenOrder[0])
		copy(session.seenOrder, session.seenOrder[1:])
		session.seenOrder = session.seenOrder[:maxSeenNonces-1]
	}
	session.seen[nonce] = struct{}{}
	session.seenOrder = append(session.seenOrder, nonce)
	return plaintext, nil
}

func (m *Manager) aad(source, target string) []byte {
	return []byte("virtual-lan/data/v1\x00" + m.room + "\x00" + source + "\x00" + target)
}

func deriveKey(shared []byte, room, firstPublic, secondPublic string) []byte {
	keys := []string{firstPublic, secondPublic}
	sort.Strings(keys)
	salt := sha256.Sum256([]byte("virtual-lan/room/v1\x00" + room))
	extract := hmac.New(sha256.New, salt[:])
	_, _ = extract.Write(shared)
	prk := extract.Sum(nil)
	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write([]byte("peer-aead/v1\x00" + keys[0] + "\x00" + keys[1]))
	_, _ = expand.Write([]byte{1})
	return expand.Sum(nil)
}
