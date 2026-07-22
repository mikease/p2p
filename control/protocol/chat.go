package protocol

const (
	ChatEncryptionVersion   = 1
	ChatEncryptionAlgorithm = "X25519-HKDF-SHA256-AES-256-GCM"
)

// WrappedChatKey contains one recipient-specific encrypted copy of the
// per-message content key. The coordinator can route it but cannot unwrap it.
type WrappedChatKey struct {
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// ChatEnvelope is the end-to-end encrypted payload persisted by the
// coordinator. A fresh ephemeral X25519 key and content key are used for every
// message, while KeyEpoch changes whenever room membership changes.
type ChatEnvelope struct {
	Version            int                       `json:"version"`
	Algorithm          string                    `json:"algorithm"`
	KeyEpoch           uint64                    `json:"key_epoch"`
	EphemeralPublicKey string                    `json:"ephemeral_public_key"`
	Nonce              string                    `json:"nonce"`
	Ciphertext         string                    `json:"ciphertext"`
	WrappedKeys        map[string]WrappedChatKey `json:"wrapped_keys"`
}
