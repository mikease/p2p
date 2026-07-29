// Package social provides the user, friend, and room model used by the
// desktop application. Network packet coordination remains in control/server.
package social

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"virtual-lan/control/protocol"
)

var (
	ErrUnauthorized           = errors.New("unauthorized")
	ErrAccountDisabled        = errors.New("account is disabled")
	ErrInvalidInput           = errors.New("invalid input")
	ErrUsernameTaken          = errors.New("username is already taken")
	ErrDeviceRegistered       = errors.New("device is already registered")
	ErrUserNotFound           = errors.New("user not found")
	ErrRequestNotFound        = errors.New("friend request not found")
	ErrFriendNotFound         = errors.New("friendship not found")
	ErrAlreadyFriends         = errors.New("users are already friends")
	ErrRequestExists          = errors.New("friend request already exists")
	ErrRoomNotFound           = errors.New("room not found")
	ErrRoomMemberMissing      = errors.New("room member not found")
	ErrRoomAccessDenied       = errors.New("room access denied")
	ErrFriendRequired         = errors.New("room invitations require an accepted friend")
	ErrAlreadyRoomMember      = errors.New("user is already a room member")
	ErrMessageRateLimited     = errors.New("message rate limit exceeded")
	ErrFileTransferMissing    = errors.New("file transfer not found")
	ErrFileTransferConflict   = errors.New("file transfer state conflict")
	ErrVoiceRecipientOffline  = errors.New("voice call recipient is offline")
	ErrVoiceSignalRateLimited = errors.New("voice signal rate limit exceeded")
)

var (
	usernamePattern  = regexp.MustCompile(`^[a-z0-9_]{3,24}$`)
	clientIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fileTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	voiceIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
)

const (
	maxRoomMessages = 1000
	maxMessageBytes = 2000
	FileChunkSize   = 1 << 20
	MaxFileSize     = 4 << 30
)

type User struct {
	ID              string            `json:"id"`
	Username        string            `json:"username"`
	DisplayName     string            `json:"display_name"`
	DeviceID        string            `json:"device_id"`
	DevicePublicKey string            `json:"device_public_key,omitempty"`
	Devices         map[string]Device `json:"devices,omitempty"`
	Disabled        bool              `json:"disabled,omitempty"`
	SecurityVersion uint64            `json:"security_version"`
	CredentialHash  string            `json:"credential_hash"`
	PasswordHash    string            `json:"password_hash,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
}

// Device is one independently authenticated installation belonging to a user.
// The legacy DeviceID/DevicePublicKey/CredentialHash fields above are retained
// for backward-compatible state loading and mirror the first registered device.
type Device struct {
	ID             string    `json:"id"`
	PublicKey      string    `json:"public_key"`
	CredentialHash string    `json:"credential_hash"`
	CreatedAt      time.Time `json:"created_at"`
}

type DeviceView struct {
	ID        string    `json:"id"`
	PublicKey string    `json:"public_key"`
	CreatedAt time.Time `json:"created_at"`
	Current   bool      `json:"current"`
}

// NetworkDevice is the minimum device directory information needed by the
// coordinator to build an authorized global-mesh peer snapshot. Credentials
// and account secrets are deliberately never exposed.
type NetworkDevice struct {
	UserID    string
	NodeID    string
	Name      string
	PublicKey string
}

type UserView struct {
	ID          string    `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Online      bool      `json:"online"`
	CreatedAt   time.Time `json:"created_at"`
}

type Friendship struct {
	First     string    `json:"first"`
	Second    string    `json:"second"`
	CreatedAt time.Time `json:"created_at"`
}

type FriendRequest struct {
	ID        string    `json:"id"`
	FromID    string    `json:"from_id"`
	ToID      string    `json:"to_id"`
	CreatedAt time.Time `json:"created_at"`
}

type FriendRequestView struct {
	ID        string    `json:"id"`
	User      UserView  `json:"user"`
	CreatedAt time.Time `json:"created_at"`
}

type RoomMember struct {
	UserID        string    `json:"user_id"`
	Role          string    `json:"role"`
	AccessVersion uint64    `json:"access_version"`
	JoinedAt      time.Time `json:"joined_at"`
}

type Room struct {
	ID                  string                `json:"id"`
	Name                string                `json:"name"`
	OwnerID             string                `json:"owner_id"`
	InviteCode          string                `json:"invite_code"`
	Members             map[string]RoomMember `json:"members"`
	AccessVersions      map[string]uint64     `json:"access_versions"`
	Messages            []ChatMessage         `json:"messages,omitempty"`
	ReadSequences       map[string]uint64     `json:"read_sequences,omitempty"`
	NextMessageSequence uint64                `json:"next_message_sequence,omitempty"`
	ChatKeyEpoch        uint64                `json:"chat_key_epoch,omitempty"`
	CreatedAt           time.Time             `json:"created_at"`
}

type ChatMessage struct {
	ID        string                 `json:"id"`
	RoomID    string                 `json:"room_id"`
	SenderID  string                 `json:"sender_id"`
	ClientID  string                 `json:"client_id"`
	Text      string                 `json:"text,omitempty"`
	Envelope  *protocol.ChatEnvelope `json:"envelope,omitempty"`
	Sequence  uint64                 `json:"sequence"`
	CreatedAt time.Time              `json:"created_at"`
}

type ChatMessageView struct {
	ID               string                 `json:"id"`
	RoomID           string                 `json:"room_id"`
	Sender           UserView               `json:"sender"`
	ClientID         string                 `json:"client_id"`
	Text             string                 `json:"text,omitempty"`
	Envelope         *protocol.ChatEnvelope `json:"envelope,omitempty"`
	Encrypted        bool                   `json:"encrypted,omitempty"`
	DecryptionFailed bool                   `json:"decryption_failed,omitempty"`
	Sequence         uint64                 `json:"sequence"`
	CreatedAt        time.Time              `json:"created_at"`
}

type ChatHistory struct {
	Messages       []ChatMessageView `json:"messages"`
	LatestSequence uint64            `json:"latest_sequence"`
	ReadSequence   uint64            `json:"read_sequence"`
	UnreadCount    int               `json:"unread_count"`
	LocalOnly      bool              `json:"local_only,omitempty"`
}

type RoomMemberView struct {
	User            UserView  `json:"user"`
	Role            string    `json:"role"`
	DeviceID        string    `json:"device_id"`
	DevicePublicKey string    `json:"device_public_key"`
	JoinedAt        time.Time `json:"joined_at"`
}

type RoomView struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	OwnerID      string           `json:"owner_id"`
	InviteCode   string           `json:"invite_code"`
	Members      []RoomMemberView `json:"members"`
	UnreadCount  int              `json:"unread_count"`
	ChatKeyEpoch uint64           `json:"chat_key_epoch"`
	CreatedAt    time.Time        `json:"created_at"`
}

type Snapshot struct {
	Me       UserView            `json:"me"`
	Friends  []UserView          `json:"friends"`
	Incoming []FriendRequestView `json:"incoming"`
	Outgoing []FriendRequestView `json:"outgoing"`
	Rooms    []RoomView          `json:"rooms"`
}

type FileTransfer struct {
	ID              string    `json:"id"`
	RoomID          string    `json:"room_id"`
	SenderID        string    `json:"sender_id"`
	RecipientID     string    `json:"recipient_id"`
	SenderNodeID    string    `json:"sender_node_id"`
	RecipientNodeID string    `json:"recipient_node_id,omitempty"`
	FileName        string    `json:"file_name"`
	Size            int64     `json:"size"`
	SHA256          string    `json:"sha256"`
	ChunkSize       int64     `json:"chunk_size"`
	TotalChunks     int       `json:"total_chunks"`
	SenderPort      int       `json:"sender_port"`
	AccessToken     string    `json:"access_token"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type FileTransferView struct {
	ID              string    `json:"id"`
	RoomID          string    `json:"room_id"`
	Sender          UserView  `json:"sender"`
	Recipient       UserView  `json:"recipient"`
	SenderNodeID    string    `json:"sender_node_id"`
	RecipientNodeID string    `json:"recipient_node_id"`
	FileName        string    `json:"file_name"`
	Size            int64     `json:"size"`
	SHA256          string    `json:"sha256"`
	ChunkSize       int64     `json:"chunk_size"`
	TotalChunks     int       `json:"total_chunks"`
	SenderPort      int       `json:"sender_port"`
	AccessToken     string    `json:"access_token"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type FileProposal struct {
	RecipientID  string `json:"recipient_id"`
	SenderNodeID string `json:"sender_node_id"`
	FileName     string `json:"file_name"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	ChunkSize    int64  `json:"chunk_size"`
	SenderPort   int    `json:"sender_port"`
	AccessToken  string `json:"access_token"`
}

type VoiceSignalView struct {
	ID                    string                  `json:"id"`
	CallID                string                  `json:"call_id"`
	RoomID                string                  `json:"room_id"`
	Kind                  string                  `json:"kind"`
	Sender                UserView                `json:"sender"`
	SenderDeviceID        string                  `json:"sender_device_id"`
	SenderDevicePublicKey string                  `json:"sender_device_public_key,omitempty"`
	RecipientID           string                  `json:"recipient_id"`
	RecipientDeviceID     string                  `json:"recipient_device_id"`
	Envelope              *protocol.VoiceEnvelope `json:"envelope,omitempty"`
	Payload               json.RawMessage         `json:"payload,omitempty"`
	CreatedAt             time.Time               `json:"created_at"`
}

type persistentState struct {
	Users          map[string]*User          `json:"users"`
	Usernames      map[string]string         `json:"usernames"`
	Sessions       map[string]string         `json:"sessions"`
	SessionDevices map[string]string         `json:"session_devices,omitempty"`
	Friendships    map[string]Friendship     `json:"friendships"`
	Requests       map[string]*FriendRequest `json:"requests"`
	Rooms          map[string]*Room          `json:"rooms"`
	Invites        map[string]string         `json:"invites"`
	FileTransfers  map[string]*FileTransfer  `json:"file_transfers,omitempty"`
}

type Store struct {
	mu               sync.Mutex
	path             string
	state            persistentState
	lastSeen         map[string]time.Time
	lastSeenDevices  map[string]time.Time
	messageTimes     map[string][]time.Time
	voiceSignalTimes map[string][]time.Time
	now              func() time.Time
}

func NewStore(path string) (*Store, error) {
	s := &Store{path: path, lastSeen: make(map[string]time.Time), lastSeenDevices: make(map[string]time.Time), messageTimes: make(map[string][]time.Time), voiceSignalTimes: make(map[string][]time.Time), now: time.Now}
	s.state = emptyState()
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read social state: %w", err)
	}
	if err := json.Unmarshal(data, &s.state); err != nil {
		return nil, fmt.Errorf("decode social state: %w", err)
	}
	s.normalize()
	return s, nil
}

func emptyState() persistentState {
	return persistentState{
		Users: make(map[string]*User), Usernames: make(map[string]string),
		Sessions: make(map[string]string), SessionDevices: make(map[string]string), Friendships: make(map[string]Friendship),
		Requests: make(map[string]*FriendRequest), Rooms: make(map[string]*Room),
		Invites:       make(map[string]string),
		FileTransfers: make(map[string]*FileTransfer),
	}
}

func (s *Store) normalize() {
	if s.state.Users == nil {
		s.state.Users = make(map[string]*User)
	}
	if s.state.Usernames == nil {
		s.state.Usernames = make(map[string]string)
	}
	if s.state.Sessions == nil {
		s.state.Sessions = make(map[string]string)
	}
	if s.state.SessionDevices == nil {
		s.state.SessionDevices = make(map[string]string)
	}
	if s.state.Friendships == nil {
		s.state.Friendships = make(map[string]Friendship)
	}
	if s.state.Requests == nil {
		s.state.Requests = make(map[string]*FriendRequest)
	}
	if s.state.Rooms == nil {
		s.state.Rooms = make(map[string]*Room)
	}
	if s.state.Invites == nil {
		s.state.Invites = make(map[string]string)
	}
	if s.state.FileTransfers == nil {
		s.state.FileTransfers = make(map[string]*FileTransfer)
	}
	for _, room := range s.state.Rooms {
		if room.Members == nil {
			room.Members = make(map[string]RoomMember)
		}
		if room.AccessVersions == nil {
			room.AccessVersions = make(map[string]uint64)
		}
		if room.ReadSequences == nil {
			room.ReadSequences = make(map[string]uint64)
		}
		if room.ChatKeyEpoch == 0 {
			room.ChatKeyEpoch = 1
		}
		for userID, member := range room.Members {
			version := member.AccessVersion
			if version == 0 {
				version = room.AccessVersions[userID]
			}
			if version == 0 {
				version = 1
			}
			member.AccessVersion = version
			room.Members[userID] = member
			if room.AccessVersions[userID] < version {
				room.AccessVersions[userID] = version
			}
		}
		for index := range room.Messages {
			if room.Messages[index].Sequence == 0 {
				room.NextMessageSequence++
				room.Messages[index].Sequence = room.NextMessageSequence
			}
			if room.NextMessageSequence < room.Messages[index].Sequence {
				room.NextMessageSequence = room.Messages[index].Sequence
			}
		}
		if len(room.Messages) > maxRoomMessages {
			room.Messages = append([]ChatMessage(nil), room.Messages[len(room.Messages)-maxRoomMessages:]...)
		}
	}
	for _, user := range s.state.Users {
		if user.SecurityVersion == 0 {
			user.SecurityVersion = 1
		}
		if user.Devices == nil {
			user.Devices = make(map[string]Device)
		}
		if user.DeviceID != "" && user.Devices[user.DeviceID].ID == "" {
			user.Devices[user.DeviceID] = Device{ID: user.DeviceID, PublicKey: user.DevicePublicKey, CredentialHash: user.CredentialHash, CreatedAt: user.CreatedAt}
		}
	}
}

type RegisterRequest struct {
	Username        string `json:"username"`
	DisplayName     string `json:"display_name"`
	DeviceID        string `json:"device_id"`
	DevicePublicKey string `json:"device_public_key"`
	Credential      string `json:"credential"`
	Password        string `json:"password,omitempty"`
}

type LoginRequest struct {
	Username        string `json:"username"`
	Credential      string `json:"credential"`
	DeviceID        string `json:"device_id"`
	DevicePublicKey string `json:"device_public_key"`
	Password        string `json:"password,omitempty"`
}

type PasswordResetRequest struct {
	Username        string `json:"username"`
	Credential      string `json:"credential"`
	DeviceID        string `json:"device_id"`
	DevicePublicKey string `json:"device_public_key"`
	NewPassword     string `json:"new_password"`
}

type Session struct {
	Token string   `json:"token"`
	User  UserView `json:"user"`
}

type DataPlaneGrant struct {
	AccessVersion  uint64
	AccountVersion uint64
}

type AccountStatus struct {
	UserID          string `json:"user_id"`
	Username        string `json:"username"`
	Disabled        bool   `json:"disabled"`
	RevokedSessions int    `json:"revoked_sessions"`
	SecurityVersion uint64 `json:"security_version"`
}

func (s *Store) Register(req RegisterRequest) (Session, error) {
	username := strings.ToLower(strings.TrimSpace(req.Username))
	displayName := strings.TrimSpace(req.DisplayName)
	credentialHash, err := validateRegistration(username, displayName, req.DeviceID, req.DevicePublicKey, req.Credential)
	if err != nil {
		return Session{}, err
	}
	passwordHash, err := hashPassword(req.Password)
	if err != nil {
		return Session{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.Usernames[username]; exists {
		return Session{}, ErrUsernameTaken
	}
	for _, user := range s.state.Users {
		if _, exists := user.Devices[req.DeviceID]; exists || user.DeviceID == req.DeviceID {
			return Session{}, ErrDeviceRegistered
		}
	}
	now := s.now()
	userID, err := randomID("usr_", 12)
	if err != nil {
		return Session{}, err
	}
	user := &User{
		ID: userID, Username: username, DisplayName: displayName, DeviceID: req.DeviceID,
		DevicePublicKey: req.DevicePublicKey, SecurityVersion: 1,
		CredentialHash: credentialHash, PasswordHash: passwordHash, CreatedAt: now,
		Devices: map[string]Device{req.DeviceID: {ID: req.DeviceID, PublicKey: req.DevicePublicKey, CredentialHash: credentialHash, CreatedAt: now}},
	}
	s.state.Users[userID] = user
	s.state.Usernames[username] = userID
	token, err := s.issueSessionLocked(userID, req.DeviceID)
	if err != nil {
		delete(s.state.Users, userID)
		delete(s.state.Usernames, username)
		return Session{}, err
	}
	s.lastSeen[userID] = now
	s.lastSeenDevices[devicePresenceKey(userID, req.DeviceID)] = now
	if err := s.saveLocked(); err != nil {
		hash := tokenHash(token)
		delete(s.state.Sessions, hash)
		delete(s.state.SessionDevices, hash)
		delete(s.state.Users, userID)
		delete(s.state.Usernames, username)
		delete(s.lastSeen, userID)
		delete(s.lastSeenDevices, devicePresenceKey(userID, req.DeviceID))
		return Session{}, err
	}
	return Session{Token: token, User: s.userViewLocked(userID, now)}, nil
}

func (s *Store) Login(req LoginRequest) (Session, error) {
	username := strings.ToLower(strings.TrimSpace(req.Username))
	credentialHash, err := hashCredential(req.Credential)
	if err != nil {
		return Session{}, ErrUnauthorized
	}
	if !validDevicePublicKey(req.DevicePublicKey) || req.DeviceID == "" {
		return Session{}, ErrUnauthorized
	}
	s.mu.Lock()
	userID := s.state.Usernames[username]
	user := s.state.Users[userID]
	if user == nil {
		s.mu.Unlock()
		return Session{}, ErrUnauthorized
	}
	if user.Disabled {
		s.mu.Unlock()
		return Session{}, ErrAccountDisabled
	}
	userSnapshot := *user
	deviceSnapshot, deviceExists := userDevice(user, req.DeviceID)
	s.mu.Unlock()
	if deviceExists && deviceSnapshot.PublicKey != "" && subtle.ConstantTimeCompare([]byte(deviceSnapshot.PublicKey), []byte(req.DevicePublicKey)) != 1 {
		return Session{}, ErrUnauthorized
	}
	credentialMatches := deviceExists && subtle.ConstantTimeCompare([]byte(deviceSnapshot.CredentialHash), []byte(credentialHash)) == 1
	migratedPasswordHash := ""
	if req.Password == "" {
		if !credentialMatches {
			return Session{}, ErrUnauthorized
		}
	} else if userSnapshot.PasswordHash == "" {
		// Accounts created by older clients can opt into password login only
		// after their existing device credential has also been verified.
		if !credentialMatches {
			return Session{}, ErrUnauthorized
		}
		passwordHash, hashErr := hashPassword(req.Password)
		if hashErr != nil {
			return Session{}, ErrUnauthorized
		}
		migratedPasswordHash = passwordHash
	} else {
		if !validPassword(req.Password) || bcrypt.CompareHashAndPassword([]byte(userSnapshot.PasswordHash), []byte(req.Password)) != nil {
			return Session{}, ErrUnauthorized
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	user = s.state.Users[userID]
	if user == nil || user.Disabled || user.PasswordHash != userSnapshot.PasswordHash {
		return Session{}, ErrUnauthorized
	}
	originalUser := cloneUser(user)
	previousSeen, hadPreviousSeen := s.lastSeen[userID]
	deviceSeenKey := devicePresenceKey(userID, req.DeviceID)
	previousDeviceSeen, hadPreviousDeviceSeen := s.lastSeenDevices[deviceSeenKey]
	device, exists := userDevice(user, req.DeviceID)
	if exists && device.PublicKey != "" && subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(req.DevicePublicKey)) != 1 {
		return Session{}, ErrUnauthorized
	}
	if (req.Password == "" || userSnapshot.PasswordHash == "") && (!exists || subtle.ConstantTimeCompare([]byte(device.CredentialHash), []byte(credentialHash)) != 1) {
		return Session{}, ErrUnauthorized
	}
	if !exists {
		if req.Password == "" || userSnapshot.PasswordHash == "" {
			return Session{}, ErrUnauthorized
		}
		for otherID, other := range s.state.Users {
			if otherID != userID {
				if _, taken := userDevice(other, req.DeviceID); taken {
					return Session{}, ErrDeviceRegistered
				}
			}
		}
		if user.Devices == nil {
			user.Devices = make(map[string]Device)
		}
		user.Devices[req.DeviceID] = Device{ID: req.DeviceID, PublicKey: req.DevicePublicKey, CredentialHash: credentialHash, CreatedAt: s.now()}
		exists = true
		device = user.Devices[req.DeviceID]
	}
	if migratedPasswordHash != "" {
		user.PasswordHash = migratedPasswordHash
	} else if req.Password != "" {
		// A verified password may restore a lost local data-plane credential,
		// while the pinned device identity prevents another machine taking over.
		device.CredentialHash = credentialHash
		user.Devices[req.DeviceID] = device
	}
	if device.PublicKey == "" {
		// Migrate accounts created before public-key pinning only after the
		// local credential or password has also been verified.
		device.PublicKey = req.DevicePublicKey
		user.Devices[req.DeviceID] = device
	}
	token, err := s.issueSessionLocked(userID, req.DeviceID)
	if err != nil {
		s.state.Users[userID] = originalUser
		return Session{}, err
	}
	now := s.now()
	s.lastSeen[userID] = now
	s.lastSeenDevices[deviceSeenKey] = now
	if err := s.saveLocked(); err != nil {
		hash := tokenHash(token)
		delete(s.state.Sessions, hash)
		delete(s.state.SessionDevices, hash)
		s.state.Users[userID] = originalUser
		if hadPreviousSeen {
			s.lastSeen[userID] = previousSeen
		} else {
			delete(s.lastSeen, userID)
		}
		if hadPreviousDeviceSeen {
			s.lastSeenDevices[deviceSeenKey] = previousDeviceSeen
		} else {
			delete(s.lastSeenDevices, deviceSeenKey)
		}
		return Session{}, err
	}
	return Session{Token: token, User: s.userViewLocked(userID, now)}, nil
}

// ResetPassword allows an already-bound device to replace a forgotten
// password by proving possession of both its pinned identity key and its local
// high-entropy credential. Every existing session and room ticket is revoked.
func (s *Store) ResetPassword(req PasswordResetRequest) (AccountStatus, error) {
	username := strings.ToLower(strings.TrimSpace(req.Username))
	credentialHash, err := hashCredential(req.Credential)
	if err != nil || req.DeviceID == "" || !validDevicePublicKey(req.DevicePublicKey) {
		return AccountStatus{}, ErrUnauthorized
	}
	passwordHash, err := hashPassword(req.NewPassword)
	if err != nil || passwordHash == "" {
		return AccountStatus{}, ErrInvalidInput
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	userID := s.state.Usernames[username]
	user := s.state.Users[userID]
	if user == nil {
		return AccountStatus{}, ErrUnauthorized
	}
	if user.Disabled {
		return AccountStatus{}, ErrAccountDisabled
	}
	device, exists := userDevice(user, req.DeviceID)
	if !exists || subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(req.DevicePublicKey)) != 1 || subtle.ConstantTimeCompare([]byte(device.CredentialHash), []byte(credentialHash)) != 1 {
		return AccountStatus{}, ErrUnauthorized
	}

	originalUser := cloneUser(user)
	originalSessions := cloneStringMap(s.state.Sessions)
	originalSessionDevices := cloneStringMap(s.state.SessionDevices)
	user.PasswordHash = passwordHash
	user.SecurityVersion = nextSecurityVersion(user.SecurityVersion)
	revoked := s.revokeUserSessionsLocked(user.ID)
	if err := s.saveLocked(); err != nil {
		s.state.Users[userID] = originalUser
		s.state.Sessions = originalSessions
		s.state.SessionDevices = originalSessionDevices
		return AccountStatus{}, err
	}
	delete(s.lastSeen, user.ID)
	for key := range s.lastSeenDevices {
		if strings.HasPrefix(key, user.ID+"\x00") {
			delete(s.lastSeenDevices, key)
		}
	}
	return AccountStatus{
		UserID: user.ID, Username: user.Username, Disabled: user.Disabled,
		RevokedSessions: revoked, SecurityVersion: user.SecurityVersion,
	}, nil
}

func validateRegistration(username, displayName, deviceID, devicePublicKey, credential string) (string, error) {
	if !usernamePattern.MatchString(username) || len(displayName) < 1 || len(displayName) > 32 || len(deviceID) < 3 || len(deviceID) > 128 || strings.ContainsAny(deviceID, "\x00\r\n") || !validDevicePublicKey(devicePublicKey) {
		return "", ErrInvalidInput
	}
	hash, err := hashCredential(credential)
	if err != nil {
		return "", ErrInvalidInput
	}
	return hash, nil
}

func validDevicePublicKey(encoded string) bool {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	return err == nil && len(raw) == 32
}

func userDevice(user *User, deviceID string) (Device, bool) {
	if user == nil {
		return Device{}, false
	}
	if device, ok := user.Devices[deviceID]; ok {
		return device, true
	}
	if len(user.Devices) == 0 && user.DeviceID == deviceID {
		return Device{ID: user.DeviceID, PublicKey: user.DevicePublicKey, CredentialHash: user.CredentialHash, CreatedAt: user.CreatedAt}, true
	}
	return Device{}, false
}

func devicePresenceKey(userID, deviceID string) string {
	return userID + "\x00" + deviceID
}

func cloneUser(user *User) *User {
	if user == nil {
		return nil
	}
	clone := *user
	clone.Devices = make(map[string]Device, len(user.Devices))
	for id, device := range user.Devices {
		clone.Devices[id] = device
	}
	return &clone
}

func cloneStringMap(source map[string]string) map[string]string {
	clone := make(map[string]string, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

func (s *Store) ListDevices(actorID, currentDeviceID string) ([]DeviceView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	if user == nil || user.Disabled {
		return nil, ErrUnauthorized
	}
	result := make([]DeviceView, 0, len(user.Devices))
	for _, device := range user.Devices {
		result = append(result, DeviceView{ID: device.ID, PublicKey: device.PublicKey, CreatedAt: device.CreatedAt, Current: device.ID == currentDeviceID})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.Before(result[j].CreatedAt) })
	return result, nil
}

func (s *Store) RemoveDevice(actorID, currentDeviceID, targetDeviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	if user == nil || user.Disabled {
		return ErrUnauthorized
	}
	if targetDeviceID == "" || targetDeviceID == currentDeviceID || len(user.Devices) <= 1 {
		return ErrInvalidInput
	}
	if _, exists := user.Devices[targetDeviceID]; !exists {
		return ErrInvalidInput
	}
	previousUser := cloneUser(user)
	previousSessions := cloneStringMap(s.state.Sessions)
	previousSessionDevices := cloneStringMap(s.state.SessionDevices)
	previousEpochs := make(map[string]uint64)
	delete(user.Devices, targetDeviceID)
	for tokenHash, sessionUserID := range s.state.Sessions {
		boundDeviceID := s.state.SessionDevices[tokenHash]
		legacyTargetSession := boundDeviceID == "" && previousUser.DeviceID == targetDeviceID
		if sessionUserID == actorID && (boundDeviceID == targetDeviceID || legacyTargetSession) {
			delete(s.state.Sessions, tokenHash)
			delete(s.state.SessionDevices, tokenHash)
		}
	}
	user.SecurityVersion = nextSecurityVersion(user.SecurityVersion)
	for _, room := range s.state.Rooms {
		if _, member := room.Members[actorID]; member {
			previousEpochs[room.ID] = room.ChatKeyEpoch
			s.rotateChatKeyLocked(room)
		}
	}
	if err := s.saveLocked(); err != nil {
		s.state.Users[actorID] = previousUser
		s.state.Sessions = previousSessions
		s.state.SessionDevices = previousSessionDevices
		for roomID, epoch := range previousEpochs {
			if room := s.state.Rooms[roomID]; room != nil {
				room.ChatKeyEpoch = epoch
			}
		}
		return err
	}
	delete(s.lastSeenDevices, devicePresenceKey(actorID, targetDeviceID))
	return nil
}

func hashCredential(encoded string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) < 32 {
		return "", ErrInvalidInput
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func validPassword(password string) bool {
	length := len([]byte(password))
	return length >= 8 && length <= 64 && !strings.ContainsAny(password, "\x00\r\n")
}

func hashPassword(password string) (string, error) {
	if password == "" {
		// Preserve compatibility with accounts created by older trusted clients.
		return "", nil
	}
	if !validPassword(password) {
		return "", ErrInvalidInput
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", ErrInvalidInput
	}
	return string(hash), nil
}

func (s *Store) issueSessionLocked(userID, deviceID string) (string, error) {
	token, err := randomToken(32)
	if err != nil {
		return "", err
	}
	hash := tokenHash(token)
	s.state.Sessions[hash] = userID
	s.state.SessionDevices[hash] = deviceID
	return token, nil
}

func (s *Store) Authenticate(token string) (string, error) {
	userID, _, err := s.AuthenticateDevice(token)
	return userID, err
}

func (s *Store) AuthenticateDevice(token string) (string, string, error) {
	if token == "" {
		return "", "", ErrUnauthorized
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := tokenHash(token)
	userID := s.state.Sessions[hash]
	user := s.state.Users[userID]
	if user == nil || user.Disabled {
		return "", "", ErrUnauthorized
	}
	deviceID := s.state.SessionDevices[hash]
	if deviceID == "" {
		deviceID = user.DeviceID
	}
	if _, exists := userDevice(user, deviceID); !exists {
		return "", "", ErrUnauthorized
	}
	now := s.now()
	s.lastSeen[userID] = now
	s.lastSeenDevices[devicePresenceKey(userID, deviceID)] = now
	return userID, deviceID, nil
}

func (s *Store) SearchUsers(actorID, query string) []UserView {
	s.mu.Lock()
	defer s.mu.Unlock()
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return []UserView{}
	}
	now := s.now()
	users := make([]UserView, 0)
	for id, user := range s.state.Users {
		if id == actorID || user.Disabled {
			continue
		}
		if strings.Contains(user.Username, query) || strings.Contains(strings.ToLower(user.DisplayName), query) {
			users = append(users, s.userViewLocked(id, now))
		}
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Username < users[j].Username })
	if len(users) > 20 {
		users = users[:20]
	}
	return users
}

func (s *Store) RequestFriend(actorID, username string) (FriendRequestView, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	s.mu.Lock()
	defer s.mu.Unlock()
	targetID := s.state.Usernames[username]
	if targetID == "" || targetID == actorID || s.state.Users[targetID] == nil || s.state.Users[targetID].Disabled {
		return FriendRequestView{}, ErrUserNotFound
	}
	if s.areFriendsLocked(actorID, targetID) {
		return FriendRequestView{}, ErrAlreadyFriends
	}
	for _, request := range s.state.Requests {
		if (request.FromID == actorID && request.ToID == targetID) || (request.FromID == targetID && request.ToID == actorID) {
			return FriendRequestView{}, ErrRequestExists
		}
	}
	id, err := randomID("frq_", 10)
	if err != nil {
		return FriendRequestView{}, err
	}
	now := s.now()
	request := &FriendRequest{ID: id, FromID: actorID, ToID: targetID, CreatedAt: now}
	s.state.Requests[id] = request
	if err := s.saveLocked(); err != nil {
		return FriendRequestView{}, err
	}
	return FriendRequestView{ID: id, User: s.userViewLocked(targetID, now), CreatedAt: now}, nil
}

func (s *Store) AcceptFriend(actorID, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.state.Requests[requestID]
	if request == nil || request.ToID != actorID {
		return ErrRequestNotFound
	}
	now := s.now()
	first, second := orderedPair(request.FromID, request.ToID)
	s.state.Friendships[pairKey(first, second)] = Friendship{First: first, Second: second, CreatedAt: now}
	delete(s.state.Requests, requestID)
	return s.saveLocked()
}

// RemoveFriend deletes an accepted friendship for both users. Shared room
// membership is deliberately preserved; room access is managed separately.
func (s *Store) RemoveFriend(actorID, targetID string) error {
	if actorID == "" || targetID == "" || actorID == targetID {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	first, second := orderedPair(actorID, targetID)
	key := pairKey(first, second)
	if _, exists := s.state.Friendships[key]; !exists {
		return ErrFriendNotFound
	}
	delete(s.state.Friendships, key)
	return s.saveLocked()
}

// DeleteFriendRequest lets the sender cancel or the recipient reject a
// pending request without exposing either user's other requests.
func (s *Store) DeleteFriendRequest(actorID, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.state.Requests[requestID]
	if request == nil || (request.FromID != actorID && request.ToID != actorID) {
		return ErrRequestNotFound
	}
	delete(s.state.Requests, requestID)
	return s.saveLocked()
}

func (s *Store) CreateRoom(actorID, name string) (RoomView, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 40 {
		return RoomView{}, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Users[actorID] == nil || s.state.Users[actorID].Disabled {
		return RoomView{}, ErrUnauthorized
	}
	id, err := randomID("room_", 12)
	if err != nil {
		return RoomView{}, err
	}
	inviteCode, err := s.inviteCodeLocked()
	if err != nil {
		return RoomView{}, err
	}
	now := s.now()
	room := &Room{
		ID: id, Name: name, OwnerID: actorID, InviteCode: inviteCode,
		Members:        map[string]RoomMember{actorID: {UserID: actorID, Role: "owner", AccessVersion: 1, JoinedAt: now}},
		AccessVersions: map[string]uint64{actorID: 1}, ReadSequences: map[string]uint64{actorID: 0}, ChatKeyEpoch: 1, CreatedAt: now,
	}
	s.state.Rooms[id] = room
	s.state.Invites[inviteCode] = id
	if err := s.saveLocked(); err != nil {
		return RoomView{}, err
	}
	return s.roomViewLocked(room, now), nil
}

func (s *Store) JoinRoom(actorID, inviteCode string) (RoomView, error) {
	inviteCode = strings.ToUpper(strings.TrimSpace(inviteCode))
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.state.Rooms[s.state.Invites[inviteCode]]
	if room == nil || s.state.Users[actorID] == nil || s.state.Users[actorID].Disabled {
		return RoomView{}, ErrRoomNotFound
	}
	if _, exists := room.Members[actorID]; exists {
		return RoomView{}, ErrAlreadyRoomMember
	}
	now := s.now()
	room.Members[actorID] = RoomMember{UserID: actorID, Role: "member", AccessVersion: s.nextAccessVersionLocked(room, actorID), JoinedAt: now}
	room.ReadSequences[actorID] = room.NextMessageSequence
	s.rotateChatKeyLocked(room)
	if err := s.saveLocked(); err != nil {
		return RoomView{}, err
	}
	return s.roomViewLocked(room, now), nil
}

func (s *Store) InviteFriend(actorID, roomID, targetID string) (RoomView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.state.Rooms[roomID]
	if room == nil {
		return RoomView{}, ErrRoomNotFound
	}
	if room.OwnerID != actorID {
		return RoomView{}, ErrRoomAccessDenied
	}
	if s.state.Users[targetID] == nil || s.state.Users[targetID].Disabled {
		return RoomView{}, ErrUserNotFound
	}
	if !s.areFriendsLocked(actorID, targetID) {
		return RoomView{}, ErrFriendRequired
	}
	if _, exists := room.Members[targetID]; exists {
		return RoomView{}, ErrAlreadyRoomMember
	}
	now := s.now()
	room.Members[targetID] = RoomMember{UserID: targetID, Role: "member", AccessVersion: s.nextAccessVersionLocked(room, targetID), JoinedAt: now}
	room.ReadSequences[targetID] = room.NextMessageSequence
	s.rotateChatKeyLocked(room)
	if err := s.saveLocked(); err != nil {
		return RoomView{}, err
	}
	return s.roomViewLocked(room, now), nil
}

// LeaveOrDeleteRoom removes a member from a room. The owner deleting the room
// revokes every membership and invite; regular members only revoke their own
// access. The returned value is true when the whole room was deleted.
func (s *Store) LeaveOrDeleteRoom(actorID, roomID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.state.Rooms[roomID]
	if room == nil {
		return false, ErrRoomNotFound
	}
	if _, exists := room.Members[actorID]; !exists {
		return false, ErrRoomAccessDenied
	}
	if room.OwnerID == actorID {
		delete(s.state.Invites, room.InviteCode)
		delete(s.state.Rooms, roomID)
		for transferID, transfer := range s.state.FileTransfers {
			if transfer.RoomID == roomID {
				delete(s.state.FileTransfers, transferID)
			}
		}
		return true, s.saveLocked()
	}
	delete(room.Members, actorID)
	delete(room.ReadSequences, actorID)
	for transferID, transfer := range s.state.FileTransfers {
		if transfer.RoomID == roomID && (transfer.SenderID == actorID || transfer.RecipientID == actorID) {
			delete(s.state.FileTransfers, transferID)
		}
	}
	s.rotateChatKeyLocked(room)
	return false, s.saveLocked()
}

func (s *Store) Snapshot(actorID string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Users[actorID] == nil || s.state.Users[actorID].Disabled {
		return Snapshot{}, ErrUnauthorized
	}
	now := s.now()
	s.lastSeen[actorID] = now
	result := Snapshot{Me: s.userViewLocked(actorID, now), Friends: []UserView{}, Incoming: []FriendRequestView{}, Outgoing: []FriendRequestView{}, Rooms: []RoomView{}}
	for _, friendship := range s.state.Friendships {
		friendID := ""
		if friendship.First == actorID {
			friendID = friendship.Second
		}
		if friendship.Second == actorID {
			friendID = friendship.First
		}
		if friendID != "" {
			result.Friends = append(result.Friends, s.userViewLocked(friendID, now))
		}
	}
	for _, request := range s.state.Requests {
		if request.ToID == actorID {
			result.Incoming = append(result.Incoming, FriendRequestView{ID: request.ID, User: s.userViewLocked(request.FromID, now), CreatedAt: request.CreatedAt})
		}
		if request.FromID == actorID {
			result.Outgoing = append(result.Outgoing, FriendRequestView{ID: request.ID, User: s.userViewLocked(request.ToID, now), CreatedAt: request.CreatedAt})
		}
	}
	for _, room := range s.state.Rooms {
		if _, member := room.Members[actorID]; member {
			view := s.roomViewLocked(room, now)
			view.UnreadCount = s.unreadCountLocked(room, actorID)
			result.Rooms = append(result.Rooms, view)
		}
	}
	sort.Slice(result.Friends, func(i, j int) bool { return result.Friends[i].Username < result.Friends[j].Username })
	sort.Slice(result.Incoming, func(i, j int) bool { return result.Incoming[i].CreatedAt.Before(result.Incoming[j].CreatedAt) })
	sort.Slice(result.Outgoing, func(i, j int) bool { return result.Outgoing[i].CreatedAt.Before(result.Outgoing[j].CreatedAt) })
	sort.Slice(result.Rooms, func(i, j int) bool { return result.Rooms[i].CreatedAt.Before(result.Rooms[j].CreatedAt) })
	return result, nil
}

// RoomDeviceAccess verifies membership and returns the current grant version
// that must be embedded in newly issued data-plane tickets.
func (s *Store) RoomDeviceAccess(actorID, roomID, nodeID string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roomDeviceAccessLocked(actorID, roomID, nodeID)
}

// RoomDeviceAccessWithIdentity pins legacy accounts only after checking their
// device credential, then requires the same public key for every later ticket.
func (s *Store) RoomDeviceAccessWithIdentity(actorID, roomID, nodeID, publicKey, credential string) (DataPlaneGrant, error) {
	if !validDevicePublicKey(publicKey) {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	version, err := s.roomDeviceAccessLocked(actorID, roomID, nodeID)
	if err != nil {
		return DataPlaneGrant{}, err
	}
	user := s.state.Users[actorID]
	device, exists := userDevice(user, nodeID)
	if !exists {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	if device.PublicKey == "" {
		credentialHash, hashErr := hashCredential(credential)
		if hashErr != nil || subtle.ConstantTimeCompare([]byte(device.CredentialHash), []byte(credentialHash)) != 1 {
			return DataPlaneGrant{}, ErrRoomAccessDenied
		}
		device.PublicKey = publicKey
		if user.Devices == nil {
			user.Devices = make(map[string]Device)
		}
		user.Devices[nodeID] = device
		if err := s.saveLocked(); err != nil {
			return DataPlaneGrant{}, err
		}
	} else if subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(publicKey)) != 1 {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	return DataPlaneGrant{AccessVersion: version, AccountVersion: user.SecurityVersion}, nil
}

// GlobalNetworkDeviceAccessWithIdentity authorizes a registered device for the
// account-level mesh. It intentionally does not require room membership:
// rooms are chat and sharing permission groups, not separate virtual networks.
func (s *Store) GlobalNetworkDeviceAccessWithIdentity(actorID, nodeID, publicKey, credential string) (DataPlaneGrant, error) {
	if !validDevicePublicKey(publicKey) {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	if user == nil || user.Disabled {
		return DataPlaneGrant{}, ErrUnauthorized
	}
	device, exists := userDevice(user, nodeID)
	if !exists {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	if device.PublicKey == "" {
		credentialHash, hashErr := hashCredential(credential)
		if hashErr != nil || subtle.ConstantTimeCompare([]byte(device.CredentialHash), []byte(credentialHash)) != 1 {
			return DataPlaneGrant{}, ErrRoomAccessDenied
		}
		device.PublicKey = publicKey
		if user.Devices == nil {
			user.Devices = make(map[string]Device)
		}
		user.Devices[nodeID] = device
		if err := s.saveLocked(); err != nil {
			return DataPlaneGrant{}, err
		}
	} else if subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(publicKey)) != 1 {
		return DataPlaneGrant{}, ErrRoomAccessDenied
	}
	return DataPlaneGrant{AccessVersion: protocol.GlobalNetworkAccessVersion, AccountVersion: user.SecurityVersion}, nil
}

// AuthorizedNetworkDevices returns every device the actor may reach under the
// deployment policy. The relation is symmetric: accepted friends and members
// of a shared room can see each other, while all devices owned by the same
// account always remain reachable.
func (s *Store) AuthorizedNetworkDevices(actorID, policy string) ([]NetworkDevice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	actor := s.state.Users[actorID]
	if actor == nil || actor.Disabled {
		return nil, ErrUnauthorized
	}
	if policy == "" {
		policy = protocol.NetworkPolicyAll
	}
	if policy != protocol.NetworkPolicyAll && policy != protocol.NetworkPolicySocial && policy != protocol.NetworkPolicyAccount {
		return nil, ErrInvalidInput
	}
	allowedUser := func(targetID string) bool {
		if targetID == actorID {
			return true
		}
		switch policy {
		case protocol.NetworkPolicyAll:
			return true
		case protocol.NetworkPolicyAccount:
			return false
		default:
			if s.areFriendsLocked(actorID, targetID) {
				return true
			}
			for _, room := range s.state.Rooms {
				if _, actorMember := room.Members[actorID]; actorMember {
					if _, targetMember := room.Members[targetID]; targetMember {
						return true
					}
				}
			}
			return false
		}
	}
	devices := make([]NetworkDevice, 0)
	for userID, user := range s.state.Users {
		if user == nil || user.Disabled || !allowedUser(userID) {
			continue
		}
		name := strings.TrimSpace(user.DisplayName)
		if name == "" {
			name = user.Username
		}
		for nodeID, device := range user.Devices {
			if device.ID == "" {
				device.ID = nodeID
			}
			if device.ID == "" {
				continue
			}
			devices = append(devices, NetworkDevice{UserID: userID, NodeID: device.ID, Name: name, PublicKey: device.PublicKey})
		}
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Name == devices[j].Name {
			return devices[i].NodeID < devices[j].NodeID
		}
		return devices[i].Name < devices[j].Name
	})
	return devices, nil
}

func (s *Store) roomDeviceAccessLocked(actorID, roomID, nodeID string) (uint64, error) {
	user := s.state.Users[actorID]
	if user == nil || user.Disabled {
		return 0, ErrUnauthorized
	}
	room := s.state.Rooms[roomID]
	if room == nil {
		return 0, ErrRoomNotFound
	}
	member, exists := room.Members[actorID]
	if _, deviceExists := userDevice(user, nodeID); !exists || !deviceExists || member.AccessVersion == 0 {
		return 0, ErrRoomAccessDenied
	}
	return member.AccessVersion, nil
}

func (s *Store) AuthorizeRoomDevice(actorID, roomID, nodeID string) error {
	_, err := s.RoomDeviceAccess(actorID, roomID, nodeID)
	return err
}

// AuthorizeTicket checks live room membership. It deliberately runs after
// cryptographic ticket verification so removing a member revokes an otherwise
// unexpired ticket immediately.
func (s *Store) AuthorizeTicket(userID, roomID, nodeID string, accessVersion, accountVersion uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorizeTicketLocked(userID, roomID, nodeID, accessVersion, accountVersion, "")
}

// AuthorizeNetworkIdentity additionally pins a heartbeat to the X25519 public
// key recorded for the account's device.
func (s *Store) AuthorizeNetworkIdentity(userID, roomID, nodeID string, accessVersion, accountVersion uint64, publicKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorizeTicketLocked(userID, roomID, nodeID, accessVersion, accountVersion, publicKey)
}

// SendRoomMessage persists one idempotent room message. The client-generated
// ID lets a desktop safely retry after losing the HTTP response.
func (s *Store) SendRoomMessage(actorID, roomID, clientID string, envelope protocol.ChatEnvelope) (ChatMessageView, bool, []string, error) {
	if !clientIDPattern.MatchString(clientID) {
		return ChatMessageView{}, false, nil, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	room := s.state.Rooms[roomID]
	if user == nil || user.Disabled {
		return ChatMessageView{}, false, nil, ErrUnauthorized
	}
	if room == nil {
		return ChatMessageView{}, false, nil, ErrRoomNotFound
	}
	if _, member := room.Members[actorID]; !member {
		return ChatMessageView{}, false, nil, ErrRoomAccessDenied
	}
	for index := len(room.Messages) - 1; index >= 0; index-- {
		message := room.Messages[index]
		if message.SenderID == actorID && message.ClientID == clientID {
			return s.chatMessageViewLocked(message, s.now()), false, nil, nil
		}
	}
	if err := s.validateChatEnvelopeLocked(room, envelope); err != nil {
		return ChatMessageView{}, false, nil, err
	}
	now := s.now()
	cutoff := now.Add(-10 * time.Second)
	times := s.messageTimes[actorID]
	firstLive := 0
	for firstLive < len(times) && times[firstLive].Before(cutoff) {
		firstLive++
	}
	times = append([]time.Time(nil), times[firstLive:]...)
	if len(times) >= 20 {
		s.messageTimes[actorID] = times
		return ChatMessageView{}, false, nil, ErrMessageRateLimited
	}
	messageID, err := randomID("msg_", 12)
	if err != nil {
		return ChatMessageView{}, false, nil, err
	}
	room.NextMessageSequence++
	if room.NextMessageSequence == 0 {
		room.NextMessageSequence = 1
	}
	message := ChatMessage{
		ID: messageID, RoomID: roomID, SenderID: actorID, ClientID: clientID,
		Envelope: &envelope, Sequence: room.NextMessageSequence, CreatedAt: now,
	}
	room.Messages = append(room.Messages, message)
	if len(room.Messages) > maxRoomMessages {
		room.Messages = append([]ChatMessage(nil), room.Messages[len(room.Messages)-maxRoomMessages:]...)
	}
	if room.ReadSequences == nil {
		room.ReadSequences = make(map[string]uint64)
	}
	room.ReadSequences[actorID] = message.Sequence
	s.messageTimes[actorID] = append(times, now)
	if err := s.saveLocked(); err != nil {
		return ChatMessageView{}, false, nil, err
	}
	recipients := make([]string, 0, len(room.Members))
	for userID := range room.Members {
		if memberUser := s.state.Users[userID]; memberUser != nil && !memberUser.Disabled {
			recipients = append(recipients, userID)
		}
	}
	sort.Strings(recipients)
	return s.chatMessageViewLocked(message, now), true, recipients, nil
}

func (s *Store) ListRoomMessages(actorID, roomID string, after uint64, hasAfter bool, limit int) (ChatHistory, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	room := s.state.Rooms[roomID]
	if user == nil || user.Disabled {
		return ChatHistory{}, ErrUnauthorized
	}
	if room == nil {
		return ChatHistory{}, ErrRoomNotFound
	}
	if _, member := room.Members[actorID]; !member {
		return ChatHistory{}, ErrRoomAccessDenied
	}
	start := 0
	if hasAfter {
		for start < len(room.Messages) && room.Messages[start].Sequence <= after {
			start++
		}
	} else if len(room.Messages) > limit {
		start = len(room.Messages) - limit
	}
	end := start + limit
	if end > len(room.Messages) {
		end = len(room.Messages)
	}
	now := s.now()
	history := ChatHistory{
		Messages: make([]ChatMessageView, 0, end-start), LatestSequence: room.NextMessageSequence,
		ReadSequence: room.ReadSequences[actorID], UnreadCount: s.unreadCountLocked(room, actorID),
	}
	for _, message := range room.Messages[start:end] {
		history.Messages = append(history.Messages, s.chatMessageViewLocked(message, now))
	}
	return history, nil
}

func (s *Store) MarkRoomRead(actorID, roomID string, sequence uint64) (ChatHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	room := s.state.Rooms[roomID]
	if user == nil || user.Disabled {
		return ChatHistory{}, ErrUnauthorized
	}
	if room == nil {
		return ChatHistory{}, ErrRoomNotFound
	}
	if _, member := room.Members[actorID]; !member {
		return ChatHistory{}, ErrRoomAccessDenied
	}
	if sequence > room.NextMessageSequence {
		return ChatHistory{}, ErrInvalidInput
	}
	if room.ReadSequences == nil {
		room.ReadSequences = make(map[string]uint64)
	}
	if sequence > room.ReadSequences[actorID] {
		room.ReadSequences[actorID] = sequence
		if err := s.saveLocked(); err != nil {
			return ChatHistory{}, err
		}
	}
	return ChatHistory{
		Messages: []ChatMessageView{}, LatestSequence: room.NextMessageSequence,
		ReadSequence: room.ReadSequences[actorID], UnreadCount: s.unreadCountLocked(room, actorID),
	}, nil
}

// RelayVoiceSignal authorizes and rate-limits an ephemeral, encrypted WebRTC
// signaling message. It deliberately does not persist calls, SDP, or media.
func (s *Store) RelayVoiceSignal(actorID, senderDeviceID, roomID, recipientID, recipientDeviceID, callID, signalID, kind string, envelope protocol.VoiceEnvelope) (VoiceSignalView, error) {
	if !voiceIDPattern.MatchString(callID) || !voiceIDPattern.MatchString(signalID) || !validVoiceKind(kind) || validateVoiceEnvelope(envelope) != nil || actorID == recipientID {
		return VoiceSignalView{}, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	actor := s.state.Users[actorID]
	recipient := s.state.Users[recipientID]
	room := s.state.Rooms[roomID]
	if actor == nil || actor.Disabled {
		return VoiceSignalView{}, ErrUnauthorized
	}
	if room == nil {
		return VoiceSignalView{}, ErrRoomNotFound
	}
	if _, exists := room.Members[actorID]; !exists {
		return VoiceSignalView{}, ErrRoomAccessDenied
	}
	if recipient == nil || recipient.Disabled {
		return VoiceSignalView{}, ErrUserNotFound
	}
	if _, exists := room.Members[recipientID]; !exists {
		return VoiceSignalView{}, ErrRoomAccessDenied
	}
	senderDevice, senderExists := userDevice(actor, senderDeviceID)
	recipientDevice, recipientExists := userDevice(recipient, recipientDeviceID)
	if !senderExists || !recipientExists || senderDevice.PublicKey == "" || recipientDevice.PublicKey == "" {
		return VoiceSignalView{}, ErrRoomAccessDenied
	}
	seen := s.lastSeenDevices[devicePresenceKey(recipientID, recipientDeviceID)]
	// WebSocket presence refreshes every 20 seconds, so voice ringing uses a
	// slightly wider window than the lobby badge to avoid a periodic false
	// offline result between keepalives.
	if seen.IsZero() || now.Sub(seen) >= 30*time.Second {
		return VoiceSignalView{}, ErrVoiceRecipientOffline
	}
	cutoff := now.Add(-10 * time.Second)
	times := s.voiceSignalTimes[actorID]
	firstLive := 0
	for firstLive < len(times) && times[firstLive].Before(cutoff) {
		firstLive++
	}
	times = append([]time.Time(nil), times[firstLive:]...)
	if len(times) >= 30 {
		s.voiceSignalTimes[actorID] = times
		return VoiceSignalView{}, ErrVoiceSignalRateLimited
	}
	s.voiceSignalTimes[actorID] = append(times, now)
	return VoiceSignalView{
		ID: signalID, CallID: callID, RoomID: roomID, Kind: kind,
		Sender: s.userViewLocked(actorID, now), SenderDeviceID: senderDeviceID, SenderDevicePublicKey: senderDevice.PublicKey,
		RecipientID: recipientID, RecipientDeviceID: recipientDeviceID, Envelope: &envelope, CreatedAt: now,
	}, nil
}

func validVoiceKind(kind string) bool {
	switch kind {
	case "invite", "accept", "reject", "busy", "hangup":
		return true
	default:
		return false
	}
}

func validateVoiceEnvelope(envelope protocol.VoiceEnvelope) error {
	if envelope.Version != protocol.VoiceEncryptionVersion || envelope.Algorithm != protocol.VoiceEncryptionAlgorithm {
		return ErrInvalidInput
	}
	nonce, nonceErr := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	ciphertext, ciphertextErr := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if nonceErr != nil || len(nonce) != 12 || ciphertextErr != nil || len(ciphertext) <= 16 || len(ciphertext) > protocol.MaxVoiceSignalBytes+16 {
		return ErrInvalidInput
	}
	return nil
}

func (s *Store) chatMessageViewLocked(message ChatMessage, now time.Time) ChatMessageView {
	return ChatMessageView{
		ID: message.ID, RoomID: message.RoomID, Sender: s.userViewLocked(message.SenderID, now),
		ClientID: message.ClientID, Text: message.Text, Envelope: message.Envelope, Encrypted: message.Envelope != nil,
		Sequence: message.Sequence, CreatedAt: message.CreatedAt,
	}
}

func (s *Store) validateChatEnvelopeLocked(room *Room, envelope protocol.ChatEnvelope) error {
	if envelope.Version != protocol.ChatEncryptionVersion || envelope.Algorithm != protocol.ChatEncryptionAlgorithm || envelope.KeyEpoch != room.ChatKeyEpoch {
		return ErrInvalidInput
	}
	publicKey, err := base64.RawStdEncoding.DecodeString(envelope.EphemeralPublicKey)
	if err != nil || len(publicKey) != 32 {
		return ErrInvalidInput
	}
	nonce, err := base64.RawStdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != 12 {
		return ErrInvalidInput
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) <= 16 || len(ciphertext) > maxMessageBytes+16 {
		return ErrInvalidInput
	}
	expectedDevices := make(map[string]struct{})
	legacyEligible := true
	for userID := range room.Members {
		user := s.state.Users[userID]
		if user == nil {
			return ErrInvalidInput
		}
		if len(user.Devices) == 0 {
			expectedDevices[user.DeviceID] = struct{}{}
		} else {
			if len(user.Devices) != 1 {
				legacyEligible = false
			}
			for deviceID := range user.Devices {
				expectedDevices[deviceID] = struct{}{}
			}
		}
	}
	// Accept old single-device envelopes during rolling upgrades.
	legacy := legacyEligible && len(envelope.WrappedKeys) == len(room.Members)
	if legacy {
		for userID := range room.Members {
			if _, exists := envelope.WrappedKeys[userID]; !exists {
				legacy = false
				break
			}
		}
	}
	expectedKeys := expectedDevices
	if legacy {
		expectedKeys = make(map[string]struct{}, len(room.Members))
		for userID := range room.Members {
			expectedKeys[userID] = struct{}{}
		}
	}
	if len(envelope.WrappedKeys) != len(expectedKeys) {
		return ErrInvalidInput
	}
	for deviceID := range expectedKeys {
		wrapped, exists := envelope.WrappedKeys[deviceID]
		if !exists {
			return ErrInvalidInput
		}
		wrapNonce, nonceErr := base64.RawStdEncoding.DecodeString(wrapped.Nonce)
		wrappedCiphertext, ciphertextErr := base64.RawStdEncoding.DecodeString(wrapped.Ciphertext)
		if nonceErr != nil || len(wrapNonce) != 12 || ciphertextErr != nil || len(wrappedCiphertext) != 48 {
			return ErrInvalidInput
		}
	}
	return nil
}

func (s *Store) unreadCountLocked(room *Room, userID string) int {
	read := room.ReadSequences[userID]
	if read >= room.NextMessageSequence {
		return 0
	}
	unread := room.NextMessageSequence - read
	if unread > maxRoomMessages {
		unread = maxRoomMessages
	}
	return int(unread)
}

// ProposeFile persists only transfer metadata. File bytes always travel over
// the virtual LAN after the recipient explicitly accepts the proposal.
func (s *Store) ProposeFile(actorID, roomID string, proposal FileProposal) (FileTransferView, []string, error) {
	proposal.FileName = strings.TrimSpace(proposal.FileName)
	if proposal.RecipientID == "" || proposal.RecipientID == actorID || proposal.SenderNodeID == "" || proposal.FileName != SanitizeFileName(proposal.FileName) || proposal.Size <= 0 || proposal.Size > MaxFileSize || !sha256Pattern.MatchString(proposal.SHA256) || proposal.ChunkSize != FileChunkSize || proposal.SenderPort < 1 || proposal.SenderPort > 65535 || !fileTokenPattern.MatchString(proposal.AccessToken) {
		return FileTransferView{}, nil, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sender := s.state.Users[actorID]
	recipient := s.state.Users[proposal.RecipientID]
	room := s.state.Rooms[roomID]
	if sender == nil || sender.Disabled {
		return FileTransferView{}, nil, ErrUnauthorized
	}
	if room == nil {
		return FileTransferView{}, nil, ErrRoomNotFound
	}
	if _, exists := room.Members[actorID]; !exists {
		return FileTransferView{}, nil, ErrRoomAccessDenied
	}
	if recipient == nil || recipient.Disabled {
		return FileTransferView{}, nil, ErrUserNotFound
	}
	_, senderDeviceExists := userDevice(sender, proposal.SenderNodeID)
	if _, exists := room.Members[proposal.RecipientID]; !exists || !senderDeviceExists {
		return FileTransferView{}, nil, ErrRoomAccessDenied
	}
	active := 0
	for _, transfer := range s.state.FileTransfers {
		if transfer.SenderID == actorID && transfer.Status != "rejected" && transfer.Status != "cancelled" && transfer.Status != "completed" {
			active++
		}
	}
	if active >= 20 {
		return FileTransferView{}, nil, ErrFileTransferConflict
	}
	id, err := randomID("file_", 12)
	if err != nil {
		return FileTransferView{}, nil, err
	}
	now := s.now().UTC()
	totalChunks := int((proposal.Size + proposal.ChunkSize - 1) / proposal.ChunkSize)
	transfer := &FileTransfer{
		ID: id, RoomID: roomID, SenderID: actorID, RecipientID: proposal.RecipientID,
		SenderNodeID: proposal.SenderNodeID, FileName: proposal.FileName, Size: proposal.Size,
		SHA256: proposal.SHA256, ChunkSize: proposal.ChunkSize, TotalChunks: totalChunks,
		SenderPort: proposal.SenderPort, AccessToken: proposal.AccessToken,
		Status: "proposed", CreatedAt: now, UpdatedAt: now,
	}
	s.state.FileTransfers[id] = transfer
	if err := s.saveLocked(); err != nil {
		delete(s.state.FileTransfers, id)
		return FileTransferView{}, nil, err
	}
	return s.fileTransferViewLocked(transfer, now), []string{proposal.RecipientID}, nil
}

func (s *Store) ListFileTransfers(actorID string) ([]FileTransferView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	if user == nil || user.Disabled {
		return nil, ErrUnauthorized
	}
	now := s.now().UTC()
	result := make([]FileTransferView, 0)
	for _, transfer := range s.state.FileTransfers {
		if transfer.SenderID != actorID && transfer.RecipientID != actorID {
			continue
		}
		room := s.state.Rooms[transfer.RoomID]
		if room == nil {
			continue
		}
		if _, member := room.Members[actorID]; !member {
			continue
		}
		result = append(result, s.fileTransferViewLocked(transfer, now))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	if len(result) > 200 {
		result = result[:200]
	}
	return result, nil
}

func (s *Store) UpdateFileTransfer(actorID, transferID, action string) (FileTransferView, []string, error) {
	return s.UpdateFileTransferForDevice(actorID, "", transferID, action)
}

func (s *Store) UpdateFileTransferForDevice(actorID, actorDeviceID, transferID, action string) (FileTransferView, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[actorID]
	transfer := s.state.FileTransfers[transferID]
	if user == nil || user.Disabled {
		return FileTransferView{}, nil, ErrUnauthorized
	}
	if transfer == nil {
		return FileTransferView{}, nil, ErrFileTransferMissing
	}
	room := s.state.Rooms[transfer.RoomID]
	if room == nil {
		return FileTransferView{}, nil, ErrRoomNotFound
	}
	if _, member := room.Members[actorID]; !member || (actorID != transfer.SenderID && actorID != transfer.RecipientID) {
		return FileTransferView{}, nil, ErrRoomAccessDenied
	}
	previousStatus := transfer.Status
	previousToken := transfer.AccessToken
	previousRecipientNodeID := transfer.RecipientNodeID
	previousUpdatedAt := transfer.UpdatedAt
	next := ""
	switch action {
	case "accept":
		if actorID != transfer.RecipientID || transfer.Status != "proposed" {
			return FileTransferView{}, nil, ErrFileTransferConflict
		}
		if actorDeviceID == "" {
			actorDeviceID = user.DeviceID
		}
		if _, exists := userDevice(user, actorDeviceID); !exists {
			return FileTransferView{}, nil, ErrRoomAccessDenied
		}
		transfer.RecipientNodeID = actorDeviceID
		next = "accepted"
	case "reject":
		if actorID != transfer.RecipientID || transfer.Status != "proposed" {
			return FileTransferView{}, nil, ErrFileTransferConflict
		}
		next = "rejected"
	case "cancel":
		if transfer.Status != "proposed" && transfer.Status != "accepted" {
			return FileTransferView{}, nil, ErrFileTransferConflict
		}
		next = "cancelled"
	case "complete":
		if actorID != transfer.RecipientID || transfer.Status != "accepted" {
			return FileTransferView{}, nil, ErrFileTransferConflict
		}
		next = "completed"
	default:
		return FileTransferView{}, nil, ErrInvalidInput
	}
	transfer.Status = next
	if next == "rejected" || next == "cancelled" || next == "completed" {
		transfer.AccessToken = ""
	}
	transfer.UpdatedAt = s.now().UTC()
	if err := s.saveLocked(); err != nil {
		transfer.Status = previousStatus
		transfer.AccessToken = previousToken
		transfer.RecipientNodeID = previousRecipientNodeID
		transfer.UpdatedAt = previousUpdatedAt
		return FileTransferView{}, nil, err
	}
	recipients := []string{transfer.SenderID}
	if transfer.RecipientID != transfer.SenderID {
		recipients = append(recipients, transfer.RecipientID)
	}
	return s.fileTransferViewLocked(transfer, transfer.UpdatedAt), recipients, nil
}

func (s *Store) fileTransferViewLocked(transfer *FileTransfer, now time.Time) FileTransferView {
	return FileTransferView{
		ID: transfer.ID, RoomID: transfer.RoomID,
		Sender: s.userViewLocked(transfer.SenderID, now), Recipient: s.userViewLocked(transfer.RecipientID, now),
		SenderNodeID: transfer.SenderNodeID, RecipientNodeID: transfer.RecipientNodeID, FileName: transfer.FileName, Size: transfer.Size,
		SHA256: transfer.SHA256, ChunkSize: transfer.ChunkSize, TotalChunks: transfer.TotalChunks,
		SenderPort: transfer.SenderPort, AccessToken: transfer.AccessToken, Status: transfer.Status,
		CreatedAt: transfer.CreatedAt, UpdatedAt: transfer.UpdatedAt,
	}
}

// SanitizeFileName returns a portable leaf name safe to show in a save dialog.
// Empty means the input must be rejected.
func SanitizeFileName(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
		name = name[slash+1:]
	}
	name = strings.Trim(name, " .")
	if name == "" || name == "." || name == ".." || len(name) > 240 || strings.ContainsAny(name, "<>:\"|?*\x00\r\n") {
		return ""
	}
	upper := strings.ToUpper(name)
	base := strings.TrimSuffix(upper, filepath.Ext(upper))
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || (len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9') {
		return ""
	}
	return name
}

func (s *Store) authorizeTicketLocked(userID, roomID, nodeID string, accessVersion, accountVersion uint64, publicKey string) error {
	user := s.state.Users[userID]
	if roomID == protocol.GlobalNetworkID {
		if user == nil || user.Disabled || accessVersion != protocol.GlobalNetworkAccessVersion || user.SecurityVersion != accountVersion {
			return ErrRoomAccessDenied
		}
		device, exists := userDevice(user, nodeID)
		if !exists {
			return ErrRoomAccessDenied
		}
		if publicKey != "" && (device.PublicKey == "" || subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(publicKey)) != 1) {
			return ErrRoomAccessDenied
		}
		return nil
	}
	room := s.state.Rooms[roomID]
	if user == nil || user.Disabled || room == nil {
		return ErrRoomAccessDenied
	}
	member, exists := room.Members[userID]
	device, deviceExists := userDevice(user, nodeID)
	if !exists || !deviceExists || member.AccessVersion != accessVersion || user.SecurityVersion != accountVersion {
		return ErrRoomAccessDenied
	}
	if publicKey != "" && (device.PublicKey == "" || subtle.ConstantTimeCompare([]byte(device.PublicKey), []byte(publicKey)) != 1) {
		return ErrRoomAccessDenied
	}
	return nil
}

// SetUserDisabled changes account availability, revokes every session, and
// advances the account version so outstanding room tickets stop working.
func (s *Store) SetUserDisabled(username string, disabled bool) (AccountStatus, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[s.state.Usernames[username]]
	if user == nil {
		return AccountStatus{}, ErrUserNotFound
	}
	revoked := 0
	if user.Disabled != disabled {
		user.Disabled = disabled
		user.SecurityVersion = nextSecurityVersion(user.SecurityVersion)
		revoked = s.revokeUserSessionsLocked(user.ID)
		delete(s.lastSeen, user.ID)
		if err := s.saveLocked(); err != nil {
			return AccountStatus{}, err
		}
	}
	return AccountStatus{
		UserID: user.ID, Username: user.Username, Disabled: user.Disabled,
		RevokedSessions: revoked, SecurityVersion: user.SecurityVersion,
	}, nil
}

// RevokeUserSessions invalidates both login sessions and outstanding
// data-plane tickets without disabling future login.
func (s *Store) RevokeUserSessions(username string) (AccountStatus, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	s.mu.Lock()
	defer s.mu.Unlock()
	user := s.state.Users[s.state.Usernames[username]]
	if user == nil {
		return AccountStatus{}, ErrUserNotFound
	}
	user.SecurityVersion = nextSecurityVersion(user.SecurityVersion)
	revoked := s.revokeUserSessionsLocked(user.ID)
	delete(s.lastSeen, user.ID)
	if err := s.saveLocked(); err != nil {
		return AccountStatus{}, err
	}
	return AccountStatus{
		UserID: user.ID, Username: user.Username, Disabled: user.Disabled,
		RevokedSessions: revoked, SecurityVersion: user.SecurityVersion,
	}, nil
}

func (s *Store) revokeUserSessionsLocked(userID string) int {
	revoked := 0
	for tokenHash, sessionUserID := range s.state.Sessions {
		if sessionUserID == userID {
			delete(s.state.Sessions, tokenHash)
			delete(s.state.SessionDevices, tokenHash)
			revoked++
		}
	}
	return revoked
}

func nextSecurityVersion(current uint64) uint64 {
	next := current + 1
	if next == 0 {
		return 1
	}
	return next
}

// RemoveRoomMember is owner-only and keeps the historical access counter so
// a later rejoin cannot reactivate tickets from the previous membership.
func (s *Store) RemoveRoomMember(actorID, roomID, targetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.state.Rooms[roomID]
	if room == nil {
		return ErrRoomNotFound
	}
	if room.OwnerID != actorID || targetID == room.OwnerID {
		return ErrRoomAccessDenied
	}
	if _, exists := room.Members[targetID]; !exists {
		return ErrRoomMemberMissing
	}
	delete(room.Members, targetID)
	delete(room.ReadSequences, targetID)
	s.rotateChatKeyLocked(room)
	return s.saveLocked()
}

func (s *Store) rotateChatKeyLocked(room *Room) {
	room.ChatKeyEpoch++
	if room.ChatKeyEpoch == 0 {
		room.ChatKeyEpoch = 1
	}
}

func (s *Store) nextAccessVersionLocked(room *Room, userID string) uint64 {
	if room.AccessVersions == nil {
		room.AccessVersions = make(map[string]uint64)
	}
	version := room.AccessVersions[userID] + 1
	if version == 0 {
		version = 1
	}
	room.AccessVersions[userID] = version
	return version
}

func (s *Store) userViewLocked(userID string, now time.Time) UserView {
	user := s.state.Users[userID]
	if user == nil {
		return UserView{}
	}
	seen := s.lastSeen[userID]
	if user.Disabled {
		seen = time.Time{}
	}
	return UserView{ID: user.ID, Username: user.Username, DisplayName: user.DisplayName, Online: !seen.IsZero() && now.Sub(seen) < 15*time.Second, CreatedAt: user.CreatedAt}
}

func (s *Store) roomViewLocked(room *Room, now time.Time) RoomView {
	view := RoomView{ID: room.ID, Name: room.Name, OwnerID: room.OwnerID, InviteCode: room.InviteCode, Members: make([]RoomMemberView, 0, len(room.Members)), ChatKeyEpoch: room.ChatKeyEpoch, CreatedAt: room.CreatedAt}
	for _, member := range room.Members {
		user := s.state.Users[member.UserID]
		if user == nil {
			continue
		}
		devices := user.Devices
		if len(devices) == 0 {
			devices = map[string]Device{user.DeviceID: {ID: user.DeviceID, PublicKey: user.DevicePublicKey}}
		}
		for _, device := range devices {
			view.Members = append(view.Members, RoomMemberView{User: s.userViewLocked(member.UserID, now), Role: member.Role, DeviceID: device.ID, DevicePublicKey: device.PublicKey, JoinedAt: member.JoinedAt})
		}
	}
	sort.Slice(view.Members, func(i, j int) bool {
		if view.Members[i].Role != view.Members[j].Role {
			return view.Members[i].Role == "owner"
		}
		return view.Members[i].User.Username < view.Members[j].User.Username
	})
	return view
}

func (s *Store) areFriendsLocked(first, second string) bool {
	first, second = orderedPair(first, second)
	_, ok := s.state.Friendships[pairKey(first, second)]
	return ok
}

func orderedPair(first, second string) (string, string) {
	if first > second {
		return second, first
	}
	return first, second
}

func pairKey(first, second string) string { return first + "\x00" + second }

func (s *Store) inviteCodeLocked() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	for attempt := 0; attempt < 10; attempt++ {
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		for index := range raw {
			raw[index] = alphabet[int(raw[index])%len(alphabet)]
		}
		code := string(raw)
		if s.state.Invites[code] == "" {
			return code, nil
		}
	}
	return "", errors.New("failed to allocate room invite code")
}

func randomID(prefix string, size int) (string, error) {
	token, err := randomToken(size)
	if err != nil {
		return "", err
	}
	return prefix + token, nil
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode social state: %w", err)
	}
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".social-state-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace social state: %w", err)
	}
	return nil
}
