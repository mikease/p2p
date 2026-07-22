// Package ticket issues and verifies short-lived room credentials for the
// coordinator and relay data plane.
package ticket

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"virtual-lan/control/protocol"
)

var (
	ErrInvalid  = errors.New("invalid room ticket")
	ErrExpired  = errors.New("room ticket expired")
	ErrScope    = errors.New("room ticket scope mismatch")
	ErrDisabled = errors.New("room tickets are not configured")
)

const ticketVersion = 1

type Claims struct {
	Version        int    `json:"v"`
	ID             string `json:"jti"`
	RoomID         string `json:"r"`
	NodeID         string `json:"n"`
	UserID         string `json:"u"`
	AccessVersion  uint64 `json:"av"`
	AccountVersion uint64 `json:"uv"`
	IssuedAt       int64  `json:"iat"`
	ExpiresAt      int64  `json:"exp"`
}

type Signed struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Manager struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

func New(secret string, ttl time.Duration) (*Manager, error) {
	if len(secret) < 32 {
		return nil, errors.New("ticket secret must contain at least 32 characters")
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return nil, errors.New("ticket TTL must be between one minute and 24 hours")
	}
	return &Manager{secret: []byte(secret), ttl: ttl, now: time.Now}, nil
}

func (m *Manager) Issue(roomID, nodeID, userID string) (Signed, error) {
	return m.IssueAuthorized(roomID, nodeID, userID, 1, 1)
}

// IssueVersioned creates a ticket bound to one concrete membership grant.
// Rejoining a room receives a new version, so a ticket from an earlier grant
// cannot become valid again.
func (m *Manager) IssueVersioned(roomID, nodeID, userID string, accessVersion uint64) (Signed, error) {
	return m.IssueAuthorized(roomID, nodeID, userID, accessVersion, 1)
}

// IssueAuthorized binds a ticket to both a room-membership grant and the
// account security version. Revoking all sessions increments the latter and
// invalidates every outstanding data-plane ticket for that account.
func (m *Manager) IssueAuthorized(roomID, nodeID, userID string, accessVersion, accountVersion uint64) (Signed, error) {
	if !validIdentity(roomID, protocol.MaxRoomLength) || !validIdentity(nodeID, protocol.MaxNodeIDLength) || !validIdentity(userID, 128) {
		return Signed{}, ErrInvalid
	}
	if accessVersion == 0 || accountVersion == 0 {
		return Signed{}, ErrInvalid
	}
	ticketIDBytes := make([]byte, 16)
	if _, err := rand.Read(ticketIDBytes); err != nil {
		return Signed{}, fmt.Errorf("generate ticket ID: %w", err)
	}
	now := m.now().UTC().Truncate(time.Second)
	expiresAt := now.Add(m.ttl)
	claims := Claims{
		Version: ticketVersion, ID: base64.RawURLEncoding.EncodeToString(ticketIDBytes),
		RoomID: roomID, NodeID: nodeID, UserID: userID,
		AccessVersion: accessVersion, AccountVersion: accountVersion,
		IssuedAt: now.Unix(), ExpiresAt: expiresAt.Unix(),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return Signed{}, err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payload)
	signature := m.sign(encodedPayload)
	return Signed{Token: encodedPayload + "." + base64.RawURLEncoding.EncodeToString(signature), ExpiresAt: expiresAt}, nil
}

func (m *Manager) Verify(tokenValue, roomID, nodeID string) (Claims, error) {
	if len(tokenValue) == 0 || len(tokenValue) > 2048 {
		return Claims{}, ErrInvalid
	}
	parts := strings.Split(tokenValue, ".")
	if len(parts) != 2 {
		return Claims{}, ErrInvalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(signature) != sha256.Size || !hmac.Equal(signature, m.sign(parts[0])) {
		return Claims{}, ErrInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) > 1024 {
		return Claims{}, ErrInvalid
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Claims{}, ErrInvalid
	}
	maxLifetimeSeconds := int64((m.ttl + time.Second) / time.Second)
	if claims.Version != ticketVersion || !validIdentity(claims.ID, 64) || !validIdentity(claims.RoomID, protocol.MaxRoomLength) ||
		!validIdentity(claims.NodeID, protocol.MaxNodeIDLength) || !validIdentity(claims.UserID, 128) ||
		claims.AccessVersion == 0 || claims.AccountVersion == 0 || claims.IssuedAt <= 0 || claims.ExpiresAt <= claims.IssuedAt || claims.ExpiresAt-claims.IssuedAt > maxLifetimeSeconds {
		return Claims{}, ErrInvalid
	}
	now := m.now().UTC()
	if claims.IssuedAt > now.Add(time.Minute).Unix() {
		return Claims{}, ErrInvalid
	}
	if claims.ExpiresAt <= now.Unix() {
		return Claims{}, ErrExpired
	}
	if claims.RoomID != roomID || claims.NodeID != nodeID {
		return Claims{}, ErrScope
	}
	return claims, nil
}

func (m *Manager) sign(payload string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func validIdentity(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && !strings.ContainsAny(value, "\x00\r\n")
}

func Bearer(header string) (string, error) {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return "", fmt.Errorf("%w: missing bearer credential", ErrInvalid)
	}
	value := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if value == "" {
		return "", ErrInvalid
	}
	return value, nil
}
