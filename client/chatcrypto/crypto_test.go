package chatcrypto

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestEncryptDecryptsForEveryRecipientAndRejectsTampering(t *testing.T) {
	alice := testPrivateKey(t)
	bob := testPrivateKey(t)
	recipients := map[string]string{
		"alice": base64.RawStdEncoding.EncodeToString(alice.PublicKey().Bytes()),
		"bob":   base64.RawStdEncoding.EncodeToString(bob.PublicKey().Bytes()),
	}
	envelope, err := Encrypt("room-1", "alice", "client-msg-1", 3, "hello encrypted room", recipients)
	if err != nil {
		t.Fatal(err)
	}
	for recipientID, privateKey := range map[string]*ecdh.PrivateKey{"alice": alice, "bob": bob} {
		plaintext, err := Decrypt(privateKey, recipientID, "room-1", "alice", "client-msg-1", envelope)
		if err != nil || plaintext != "hello encrypted room" {
			t.Fatalf("recipient=%s plaintext=%q err=%v", recipientID, plaintext, err)
		}
	}
	if _, err := Decrypt(testPrivateKey(t), "charlie", "room-1", "alice", "client-msg-1", envelope); err == nil {
		t.Fatal("recipient without a wrapped key decrypted the message")
	}
	tampered := envelope
	raw, _ := base64.RawStdEncoding.DecodeString(tampered.Ciphertext)
	raw[0] ^= 0xff
	tampered.Ciphertext = base64.RawStdEncoding.EncodeToString(raw)
	if _, err := Decrypt(bob, "bob", "room-1", "alice", "client-msg-1", tampered); err == nil {
		t.Fatal("tampered ciphertext was accepted")
	}
}

func TestEveryMessageRotatesKeysAndBindsEpochAndContext(t *testing.T) {
	alice := testPrivateKey(t)
	recipients := map[string]string{"alice": base64.RawStdEncoding.EncodeToString(alice.PublicKey().Bytes())}
	first, err := Encrypt("room-1", "alice", "client-msg-1", 7, "same text", recipients)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Encrypt("room-1", "alice", "client-msg-2", 7, "same text", recipients)
	if err != nil {
		t.Fatal(err)
	}
	if first.EphemeralPublicKey == second.EphemeralPublicKey || first.Ciphertext == second.Ciphertext {
		t.Fatal("message encryption material was reused")
	}
	changedEpoch := first
	changedEpoch.KeyEpoch++
	if _, err := Decrypt(alice, "alice", "room-1", "alice", "client-msg-1", changedEpoch); err == nil {
		t.Fatal("envelope decrypted under another key epoch")
	}
	if _, err := Decrypt(alice, "alice", "room-2", "alice", "client-msg-1", first); err == nil {
		t.Fatal("envelope decrypted in another room")
	}
}

func testPrivateKey(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
