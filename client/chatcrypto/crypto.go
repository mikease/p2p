// Package chatcrypto implements room-message end-to-end encryption. The
// coordinator only receives a ciphertext and one wrapped content key for each
// current room member.
package chatcrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/hkdf"
	"virtual-lan/control/protocol"
)

const MaxPlaintextBytes = 2000

var (
	ErrInvalidEnvelope  = errors.New("invalid encrypted chat envelope")
	ErrRecipientMissing = errors.New("encrypted chat key is not available for this device")
)

// Encrypt creates a new content key and ephemeral X25519 key for one message.
func Encrypt(roomID, senderID, clientID string, keyEpoch uint64, plaintext string, recipients map[string]string) (protocol.ChatEnvelope, error) {
	plaintext = strings.TrimSpace(plaintext)
	if roomID == "" || senderID == "" || clientID == "" || keyEpoch == 0 || plaintext == "" || len(plaintext) > MaxPlaintextBytes || !utf8.ValidString(plaintext) || strings.ContainsRune(plaintext, 0) || len(recipients) == 0 {
		return protocol.ChatEnvelope{}, ErrInvalidEnvelope
	}
	ephemeral, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return protocol.ChatEnvelope{}, err
	}
	contentKey := make([]byte, 32)
	if _, err := rand.Read(contentKey); err != nil {
		return protocol.ChatEnvelope{}, err
	}
	contentAEAD, err := newAEAD(contentKey)
	if err != nil {
		return protocol.ChatEnvelope{}, err
	}
	contentNonce := make([]byte, contentAEAD.NonceSize())
	if _, err := rand.Read(contentNonce); err != nil {
		return protocol.ChatEnvelope{}, err
	}
	ephemeralPublic := base64.RawStdEncoding.EncodeToString(ephemeral.PublicKey().Bytes())
	envelope := protocol.ChatEnvelope{
		Version: protocol.ChatEncryptionVersion, Algorithm: protocol.ChatEncryptionAlgorithm,
		KeyEpoch: keyEpoch, EphemeralPublicKey: ephemeralPublic,
		Nonce:       base64.RawStdEncoding.EncodeToString(contentNonce),
		Ciphertext:  base64.RawStdEncoding.EncodeToString(contentAEAD.Seal(nil, contentNonce, []byte(plaintext), messageAAD(roomID, senderID, clientID, keyEpoch))),
		WrappedKeys: make(map[string]protocol.WrappedChatKey, len(recipients)),
	}
	for recipientID, encodedPublicKey := range recipients {
		if recipientID == "" {
			return protocol.ChatEnvelope{}, ErrInvalidEnvelope
		}
		publicKey, err := decodePublicKey(encodedPublicKey)
		if err != nil {
			return protocol.ChatEnvelope{}, fmt.Errorf("recipient %s public key: %w", recipientID, err)
		}
		sharedSecret, err := ephemeral.ECDH(publicKey)
		if err != nil {
			return protocol.ChatEnvelope{}, err
		}
		wrappingKey, err := deriveKey(sharedSecret, wrapInfo(roomID, senderID, recipientID, clientID, keyEpoch, ephemeralPublic))
		if err != nil {
			return protocol.ChatEnvelope{}, err
		}
		wrappingAEAD, err := newAEAD(wrappingKey)
		if err != nil {
			return protocol.ChatEnvelope{}, err
		}
		wrapNonce := make([]byte, wrappingAEAD.NonceSize())
		if _, err := rand.Read(wrapNonce); err != nil {
			return protocol.ChatEnvelope{}, err
		}
		envelope.WrappedKeys[recipientID] = protocol.WrappedChatKey{
			Nonce:      base64.RawStdEncoding.EncodeToString(wrapNonce),
			Ciphertext: base64.RawStdEncoding.EncodeToString(wrappingAEAD.Seal(nil, wrapNonce, contentKey, wrapAAD(roomID, senderID, recipientID, clientID, keyEpoch, ephemeralPublic))),
		}
	}
	return envelope, nil
}

// Decrypt unwraps the caller's content key and authenticates the message
// context supplied by the authenticated coordinator response.
func Decrypt(privateKey *ecdh.PrivateKey, recipientID, roomID, senderID, clientID string, envelope protocol.ChatEnvelope) (string, error) {
	if privateKey == nil || recipientID == "" || roomID == "" || senderID == "" || clientID == "" {
		return "", ErrInvalidEnvelope
	}
	if err := ValidateEnvelopeShape(envelope); err != nil {
		return "", err
	}
	wrapped, ok := envelope.WrappedKeys[recipientID]
	if !ok {
		return "", ErrRecipientMissing
	}
	ephemeralPublic, err := decodePublicKey(envelope.EphemeralPublicKey)
	if err != nil {
		return "", ErrInvalidEnvelope
	}
	sharedSecret, err := privateKey.ECDH(ephemeralPublic)
	if err != nil {
		return "", ErrInvalidEnvelope
	}
	wrappingKey, err := deriveKey(sharedSecret, wrapInfo(roomID, senderID, recipientID, clientID, envelope.KeyEpoch, envelope.EphemeralPublicKey))
	if err != nil {
		return "", err
	}
	wrappingAEAD, err := newAEAD(wrappingKey)
	if err != nil {
		return "", err
	}
	wrapNonce, err := base64.RawStdEncoding.DecodeString(wrapped.Nonce)
	if err != nil || len(wrapNonce) != wrappingAEAD.NonceSize() {
		return "", ErrInvalidEnvelope
	}
	wrappedCiphertext, err := base64.RawStdEncoding.DecodeString(wrapped.Ciphertext)
	if err != nil {
		return "", ErrInvalidEnvelope
	}
	contentKey, err := wrappingAEAD.Open(nil, wrapNonce, wrappedCiphertext, wrapAAD(roomID, senderID, recipientID, clientID, envelope.KeyEpoch, envelope.EphemeralPublicKey))
	if err != nil || len(contentKey) != 32 {
		return "", ErrInvalidEnvelope
	}
	contentAEAD, err := newAEAD(contentKey)
	if err != nil {
		return "", err
	}
	contentNonce, err := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(contentNonce) != contentAEAD.NonceSize() {
		return "", ErrInvalidEnvelope
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return "", ErrInvalidEnvelope
	}
	plaintext, err := contentAEAD.Open(nil, contentNonce, ciphertext, messageAAD(roomID, senderID, clientID, envelope.KeyEpoch))
	if err != nil || len(plaintext) == 0 || len(plaintext) > MaxPlaintextBytes || !utf8.Valid(plaintext) || strings.ContainsRune(string(plaintext), 0) {
		return "", ErrInvalidEnvelope
	}
	return string(plaintext), nil
}

// ValidateEnvelopeShape performs context-free size and algorithm checks. Room
// membership and epoch checks remain the coordinator's responsibility.
func ValidateEnvelopeShape(envelope protocol.ChatEnvelope) error {
	if envelope.Version != protocol.ChatEncryptionVersion || envelope.Algorithm != protocol.ChatEncryptionAlgorithm || envelope.KeyEpoch == 0 || len(envelope.WrappedKeys) == 0 {
		return ErrInvalidEnvelope
	}
	publicKey, err := base64.RawStdEncoding.DecodeString(envelope.EphemeralPublicKey)
	if err != nil || len(publicKey) != 32 {
		return ErrInvalidEnvelope
	}
	nonce, err := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != 12 {
		return ErrInvalidEnvelope
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) <= 16 || len(ciphertext) > MaxPlaintextBytes+16 {
		return ErrInvalidEnvelope
	}
	for recipientID, wrapped := range envelope.WrappedKeys {
		if recipientID == "" {
			return ErrInvalidEnvelope
		}
		wrapNonce, nonceErr := base64.RawStdEncoding.DecodeString(wrapped.Nonce)
		wrappedCiphertext, ciphertextErr := base64.RawStdEncoding.DecodeString(wrapped.Ciphertext)
		if nonceErr != nil || len(wrapNonce) != 12 || ciphertextErr != nil || len(wrappedCiphertext) != 48 {
			return ErrInvalidEnvelope
		}
	}
	return nil
}

func decodePublicKey(encoded string) (*ecdh.PublicKey, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	key, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	return key, nil
}

func deriveKey(sharedSecret []byte, info string) ([]byte, error) {
	reader := hkdf.New(sha256.New, sharedSecret, []byte("virtual-lan-chat-hkdf-v1"), []byte(info))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, err
	}
	return key, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func messageAAD(roomID, senderID, clientID string, epoch uint64) []byte {
	return []byte(strings.Join([]string{"virtual-lan-chat-message-v1", roomID, senderID, clientID, strconv.FormatUint(epoch, 10)}, "\x00"))
}

func wrapInfo(roomID, senderID, recipientID, clientID string, epoch uint64, ephemeralPublic string) string {
	return strings.Join([]string{"virtual-lan-chat-wrap-key-v1", roomID, senderID, recipientID, clientID, strconv.FormatUint(epoch, 10), ephemeralPublic}, "\x00")
}

func wrapAAD(roomID, senderID, recipientID, clientID string, epoch uint64, ephemeralPublic string) []byte {
	return []byte(wrapInfo(roomID, senderID, recipientID, clientID, epoch, ephemeralPublic))
}
