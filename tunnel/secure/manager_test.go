package secure

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
)

func TestEncryptedRoundTripAndReplayProtection(t *testing.T) {
	aliceKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	alice, err := New(aliceKey, "alice", "room")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := New(bobKey, "bob", "room")
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.UpdatePeer("bob", encodePublic(bobKey)); err != nil {
		t.Fatal(err)
	}
	if err := bob.UpdatePeer("alice", encodePublic(aliceKey)); err != nil {
		t.Fatal(err)
	}
	sealed, err := alice.Seal("bob", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := bob.Open("alice", sealed)
	if err != nil || string(plain) != "hello" {
		t.Fatalf("open: %q, %v", plain, err)
	}
	if _, err := bob.Open("alice", sealed); !errors.Is(err, ErrReplay) {
		t.Fatalf("expected replay rejection, got %v", err)
	}
}

func TestRejectsTamperingAndWrongRoom(t *testing.T) {
	aliceKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	bobKey, _ := ecdh.X25519().GenerateKey(rand.Reader)
	alice, _ := New(aliceKey, "alice", "room")
	bob, _ := New(bobKey, "bob", "other-room")
	_ = alice.UpdatePeer("bob", encodePublic(bobKey))
	_ = bob.UpdatePeer("alice", encodePublic(aliceKey))
	sealed, _ := alice.Seal("bob", []byte("hello"))
	sealed[len(sealed)-1] ^= 1
	if _, err := bob.Open("alice", sealed); err == nil {
		t.Fatal("tampered or cross-room packet was accepted")
	}
}

func encodePublic(key *ecdh.PrivateKey) string {
	return base64.RawStdEncoding.EncodeToString(key.PublicKey().Bytes())
}
