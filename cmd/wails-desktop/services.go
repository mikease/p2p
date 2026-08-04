package main

import (
	"net/http"
	"net/url"
	"time"
)

type SettingsService struct{ gateway *Gateway }

func (s *SettingsService) Bootstrap() (string, error) {
	return s.gateway.Call(http.MethodGet, "/api/bootstrap", "")
}
func (s *SettingsService) Preflight() (string, error) {
	return s.gateway.Call(http.MethodGet, "/api/preflight", "")
}
func (s *SettingsService) CheckCoordinator(coordinatorURL string) (string, error) {
	query := url.Values{"url": {coordinatorURL}}
	return s.gateway.Call(http.MethodGet, "/api/coordinator/check?"+query.Encode(), "")
}
func (s *SettingsService) Setup(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/setup", payload)
}
func (s *SettingsService) ResetPassword(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/password/reset", payload)
}
func (s *SettingsService) Logout() (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/logout", "{}")
}
func (s *SettingsService) RemoveDevice(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/devices/remove", payload)
}
func (s *SettingsService) Firewall() (string, error) {
	return s.gateway.Call(http.MethodGet, "/api/firewall", "")
}
func (s *SettingsService) RepairFirewall() (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/firewall/repair", "{}")
}
func (s *SettingsService) Update() (string, error) {
	return s.gateway.Call(http.MethodGet, "/api/update", "")
}
func (s *SettingsService) CheckUpdate() (string, error) {
	return s.gateway.CallWithTimeout(http.MethodPost, "/api/update/check", "{}", 6*time.Minute)
}
func (s *SettingsService) InstallUpdate() (string, error) {
	return s.gateway.CallWithTimeout(http.MethodPost, "/api/update/install", "{}", 30*time.Second)
}

type RoomService struct{ gateway *Gateway }

func (s *RoomService) Create(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms", payload)
}
func (s *RoomService) Join(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/join", payload)
}
func (s *RoomService) Invite(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/invite", payload)
}
func (s *RoomService) RemoveMember(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/remove-member", payload)
}
func (s *RoomService) Leave(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/leave", payload)
}
func (s *RoomService) Messages(roomID string, since int) (string, error) {
	query := url.Values{"room_id": {roomID}, "since": {itoa(since)}}
	return s.gateway.Call(http.MethodGet, "/api/rooms/messages?"+query.Encode(), "")
}
func (s *RoomService) SendMessage(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/message", payload)
}
func (s *RoomService) MarkRead(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/rooms/read", payload)
}

type PeerService struct{ gateway *Gateway }

func (s *PeerService) Search(query string) (string, error) {
	values := url.Values{"q": {query}}
	return s.gateway.Call(http.MethodGet, "/api/users?"+values.Encode(), "")
}
func (s *PeerService) Request(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/friends/request", payload)
}
func (s *PeerService) Accept(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/friends/accept", payload)
}
func (s *PeerService) Remove(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/friends/remove", payload)
}
func (s *PeerService) RemoveRequest(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/friends/request/remove", payload)
}

type DiscoveryService struct{ gateway *Gateway }

func (s *DiscoveryService) Snapshot() (string, error) {
	return s.gateway.Call(http.MethodGet, "/api/bootstrap", "")
}

type TunnelService struct{ gateway *Gateway }

func (s *TunnelService) Connect(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/network/connect", payload)
}
func (s *TunnelService) Disconnect() (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/network/disconnect", "{}")
}
func (s *TunnelService) Repair() (string, error) {
	return s.gateway.CallWithTimeout(http.MethodPost, "/api/network/repair", "{}", 35*time.Second)
}

type FileTransferService struct{ gateway *Gateway }

func (s *FileTransferService) List(roomID string) (string, error) {
	values := url.Values{"room_id": {roomID}}
	return s.gateway.Call(http.MethodGet, "/api/files?"+values.Encode(), "")
}
func (s *FileTransferService) Pick(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/pick", payload)
}
func (s *FileTransferService) Propose(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/propose", payload)
}
func (s *FileTransferService) Accept(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/accept", payload)
}
func (s *FileTransferService) Reject(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/reject", payload)
}
func (s *FileTransferService) Pause(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/pause", payload)
}
func (s *FileTransferService) Resume(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/resume", payload)
}
func (s *FileTransferService) Cancel(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/files/cancel", payload)
}

type VoiceService struct{ gateway *Gateway }

func (s *VoiceService) Signal(payload string) (string, error) {
	return s.gateway.Call(http.MethodPost, "/api/voice/signal", payload)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var buffer [24]byte
	index := len(buffer)
	for value > 0 {
		index--
		buffer[index] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		index--
		buffer[index] = '-'
	}
	return string(buffer[index:])
}
