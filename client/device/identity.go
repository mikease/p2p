// Package device manages the long-lived cryptographic identity of a client.
package device

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type identityFile struct {
	PrivateKey string `json:"private_key"`
}

// Identity owns a device's X25519 private key. The private key is generated
// locally and is never sent to the coordinator or relay.
type Identity struct {
	private *ecdh.PrivateKey
}

// Load reads an existing device identity without creating a replacement. It is
// used by account recovery, where silently creating a new key would make the
// server-side device proof fail and could confuse the user.
func Load(path string) (*Identity, error) {
	if path == "" {
		return nil, errors.New("identity path is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(data)
}

// LoadOrCreate reads an identity from path or atomically creates a new one.
func LoadOrCreate(path string) (*Identity, error) {
	if path == "" {
		return nil, errors.New("identity path is empty")
	}
	if identity, err := Load(path); err == nil {
		return identity, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	encoded, err := json.MarshalIndent(identityFile{
		PrivateKey: base64.RawStdEncoding.EncodeToString(private.Bytes()),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		return parse(data)
	}
	if err != nil {
		return nil, err
	}
	writeErr := func() error {
		defer f.Close()
		if _, err := f.Write(encoded); err != nil {
			return err
		}
		return f.Sync()
	}()
	if writeErr != nil {
		return nil, writeErr
	}
	return &Identity{private: private}, nil
}

func parse(data []byte) (*Identity, error) {
	var stored identityFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("decode identity: %w", err)
	}
	raw, err := base64.RawStdEncoding.DecodeString(stored.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("decode private key: %w", err)
	}
	private, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("load private key: %w", err)
	}
	return &Identity{private: private}, nil
}

func (i *Identity) PrivateKey() *ecdh.PrivateKey {
	return i.private
}

func (i *Identity) PublicKey() string {
	return base64.RawStdEncoding.EncodeToString(i.private.PublicKey().Bytes())
}

// NodeID is a compact, stable fingerprint of the public key.
func (i *Identity) NodeID() string {
	sum := sha256.Sum256(i.private.PublicKey().Bytes())
	return hex.EncodeToString(sum[:8])
}
