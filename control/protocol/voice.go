package protocol

const (
	VoiceEncryptionVersion   = 1
	VoiceEncryptionAlgorithm = "X25519-HKDF-SHA256-AES-256-GCM"
	MaxVoiceSignalBytes      = 32 << 10
)

// VoiceEnvelope contains one end-to-end encrypted WebRTC signaling payload.
// The coordinator routes the envelope but cannot read the SDP or call data.
type VoiceEnvelope struct {
	Version    int    `json:"version"`
	Algorithm  string `json:"algorithm"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}
