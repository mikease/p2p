// Package voicecrypto protects short-lived WebRTC signaling between two room
// members. Media is separately protected by WebRTC DTLS-SRTP and the existing
// WireGuard virtual network.
package voicecrypto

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
	"strings"

	"golang.org/x/crypto/hkdf"
	"virtual-lan/control/protocol"
)

var ErrInvalidEnvelope = errors.New("invalid encrypted voice signal")

// Encrypt authenticates the signal context and encrypts payload for exactly
// one recipient using the two registered device identities.
func Encrypt(privateKey *ecdh.PrivateKey, recipientPublicKey, roomID, senderID, recipientID, callID, signalID, kind string, payload []byte) (protocol.VoiceEnvelope, error) {
	if privateKey == nil || !validContext(roomID, senderID, recipientID, callID, signalID, kind) || len(payload) == 0 || len(payload) > protocol.MaxVoiceSignalBytes {
		return protocol.VoiceEnvelope{}, ErrInvalidEnvelope
	}
	publicKey, err := decodePublicKey(recipientPublicKey)
	if err != nil {
		return protocol.VoiceEnvelope{}, err
	}
	shared, err := privateKey.ECDH(publicKey)
	if err != nil {
		return protocol.VoiceEnvelope{}, ErrInvalidEnvelope
	}
	aead, err := signalAEAD(shared, roomID, senderID, recipientID)
	if err != nil {
		return protocol.VoiceEnvelope{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return protocol.VoiceEnvelope{}, err
	}
	aad := signalAAD(roomID, senderID, recipientID, callID, signalID, kind)
	return protocol.VoiceEnvelope{
		Version: protocol.VoiceEncryptionVersion, Algorithm: protocol.VoiceEncryptionAlgorithm,
		Nonce:      base64.RawStdEncoding.EncodeToString(nonce),
		Ciphertext: base64.RawStdEncoding.EncodeToString(aead.Seal(nil, nonce, payload, aad)),
	}, nil
}

// Decrypt verifies that the coordinator-provided sender and call context has
// not been changed, then opens the signal with this device identity.
func Decrypt(privateKey *ecdh.PrivateKey, senderPublicKey, roomID, senderID, recipientID, callID, signalID, kind string, envelope protocol.VoiceEnvelope) ([]byte, error) {
	if privateKey == nil || !validContext(roomID, senderID, recipientID, callID, signalID, kind) || ValidateEnvelopeShape(envelope) != nil {
		return nil, ErrInvalidEnvelope
	}
	publicKey, err := decodePublicKey(senderPublicKey)
	if err != nil {
		return nil, err
	}
	shared, err := privateKey.ECDH(publicKey)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	aead, err := signalAEAD(shared, roomID, senderID, recipientID)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != aead.NonceSize() {
		return nil, ErrInvalidEnvelope
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, signalAAD(roomID, senderID, recipientID, callID, signalID, kind))
	if err != nil || len(plaintext) == 0 || len(plaintext) > protocol.MaxVoiceSignalBytes {
		return nil, ErrInvalidEnvelope
	}
	return plaintext, nil
}

func ValidateEnvelopeShape(envelope protocol.VoiceEnvelope) error {
	if envelope.Version != protocol.VoiceEncryptionVersion || envelope.Algorithm != protocol.VoiceEncryptionAlgorithm {
		return ErrInvalidEnvelope
	}
	nonce, nonceErr := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	ciphertext, ciphertextErr := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if nonceErr != nil || len(nonce) != 12 || ciphertextErr != nil || len(ciphertext) <= 16 || len(ciphertext) > protocol.MaxVoiceSignalBytes+16 {
		return ErrInvalidEnvelope
	}
	return nil
}

func validContext(roomID, senderID, recipientID, callID, signalID, kind string) bool {
	if roomID == "" || senderID == "" || recipientID == "" || senderID == recipientID || callID == "" || signalID == "" {
		return false
	}
	switch kind {
	case "invite", "accept", "reject", "busy", "hangup":
		return true
	default:
		return false
	}
}

func decodePublicKey(encoded string) (*ecdh.PublicKey, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidEnvelope
	}
	key, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	return key, nil
}

func signalAEAD(shared []byte, roomID, senderID, recipientID string) (cipher.AEAD, error) {
	info := strings.Join([]string{"virtual-lan-voice-key-v1", roomID, senderID, recipientID}, "\x00")
	reader := hkdf.New(sha256.New, shared, []byte("virtual-lan-voice-hkdf-v1"), []byte(info))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, fmt.Errorf("derive voice key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func signalAAD(roomID, senderID, recipientID, callID, signalID, kind string) []byte {
	return []byte(strings.Join([]string{"virtual-lan-voice-signal-v1", roomID, senderID, recipientID, callID, signalID, kind}, "\x00"))
}
