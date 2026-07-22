package voicecrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"virtual-lan/control/protocol"
)

func TestVoiceSignalRoundTripAndContextBinding(t *testing.T) {
	alice, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bob, _ := ecdh.X25519().GenerateKey(rand.Reader)
	charlie, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobPublic := base64.RawStdEncoding.EncodeToString(bob.PublicKey().Bytes())
	alicePublic := base64.RawStdEncoding.EncodeToString(alice.PublicKey().Bytes())
	payload := []byte(`{"type":"offer","sdp":"secret-sdp"}`)
	envelope, err := Encrypt(alice, bobPublic, "room-1", "alice", "bob", "call-1", "signal-1", "invite", payload)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Decrypt(bob, alicePublic, "room-1", "alice", "bob", "call-1", "signal-1", "invite", envelope)
	if err != nil || !bytes.Equal(opened, payload) {
		t.Fatalf("opened=%q err=%v", opened, err)
	}
	for name, attempt := range map[string]func() error{
		"wrong room": func() error {
			_, err := Decrypt(bob, alicePublic, "room-2", "alice", "bob", "call-1", "signal-1", "invite", envelope)
			return err
		},
		"wrong kind": func() error {
			_, err := Decrypt(bob, alicePublic, "room-1", "alice", "bob", "call-1", "signal-1", "accept", envelope)
			return err
		},
		"wrong device": func() error {
			_, err := Decrypt(charlie, alicePublic, "room-1", "alice", "bob", "call-1", "signal-1", "invite", envelope)
			return err
		},
	} {
		if err := attempt(); err == nil {
			t.Fatalf("%s unexpectedly decrypted", name)
		}
	}
}

func TestVoiceSignalRejectsTamperingAndOversize(t *testing.T) {
	alice, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bob, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobPublic := base64.RawStdEncoding.EncodeToString(bob.PublicKey().Bytes())
	alicePublic := base64.RawStdEncoding.EncodeToString(alice.PublicKey().Bytes())
	envelope, err := Encrypt(alice, bobPublic, "room-1", "alice", "bob", "call-1", "signal-1", "invite", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	envelope.Ciphertext = envelope.Ciphertext[:len(envelope.Ciphertext)-1] + "A"
	if _, err := Decrypt(bob, alicePublic, "room-1", "alice", "bob", "call-1", "signal-1", "invite", envelope); err == nil {
		t.Fatal("tampered envelope decrypted")
	}
	if _, err := Encrypt(alice, bobPublic, "room-1", "alice", "bob", "call-1", "signal-2", "invite", make([]byte, protocol.MaxVoiceSignalBytes+1)); err == nil {
		t.Fatal("oversized signal accepted")
	}
}
