package social

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/control/audit"
	"virtual-lan/control/protocol"
	"virtual-lan/control/ticket"
)

type API struct {
	Store           *Store
	DeploymentToken string
	AllowRegister   func(string) bool
	AllowLogin      func(string) bool
	Logger          *log.Logger
	Audit           *audit.Logger
	Tickets         *ticket.Manager
	Events          *EventHub
}

func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/social/register", a.register)
	mux.HandleFunc("POST /v1/social/login", a.login)
	mux.HandleFunc("POST /v1/social/password/reset", a.resetPassword)
	mux.HandleFunc("GET /v1/social/snapshot", a.auth(a.snapshot))
	mux.HandleFunc("GET /v1/social/devices", a.auth(a.listDevices))
	mux.HandleFunc("DELETE /v1/social/devices/{deviceID}", a.auth(a.removeDevice))
	mux.HandleFunc("GET /v1/social/users", a.auth(a.searchUsers))
	mux.HandleFunc("POST /v1/social/friend-requests", a.auth(a.requestFriend))
	mux.HandleFunc("POST /v1/social/friend-requests/{requestID}/accept", a.auth(a.acceptFriend))
	mux.HandleFunc("DELETE /v1/social/friend-requests/{requestID}", a.auth(a.deleteFriendRequest))
	mux.HandleFunc("DELETE /v1/social/friends/{userID}", a.auth(a.removeFriend))
	mux.HandleFunc("POST /v1/social/network/ticket", a.auth(a.issueNetworkTicket))
	mux.HandleFunc("POST /v1/social/rooms", a.auth(a.createRoom))
	mux.HandleFunc("POST /v1/social/rooms/join", a.auth(a.joinRoom))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/invite", a.auth(a.inviteFriend))
	mux.HandleFunc("DELETE /v1/social/rooms/{roomID}/members/{userID}", a.auth(a.removeRoomMember))
	mux.HandleFunc("DELETE /v1/social/rooms/{roomID}", a.auth(a.leaveOrDeleteRoom))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/ticket", a.auth(a.issueRoomTicket))
	mux.HandleFunc("GET /v1/social/rooms/{roomID}/messages", a.auth(a.listRoomMessages))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/messages", a.auth(a.sendRoomMessage))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/read", a.auth(a.markRoomRead))
	mux.HandleFunc("GET /v1/social/files", a.auth(a.listFileTransfers))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/files", a.auth(a.proposeFile))
	mux.HandleFunc("POST /v1/social/files/{transferID}/{action}", a.auth(a.updateFileTransfer))
	mux.HandleFunc("POST /v1/social/rooms/{roomID}/voice-signals", a.auth(a.relayVoiceSignal))
	mux.Handle("GET /v1/social/events", websocket.Handler(a.events))
}

func (a *API) listDevices(w http.ResponseWriter, r *http.Request, actorID string) {
	credential := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	_, deviceID, err := a.Store.AuthenticateDevice(credential)
	if err != nil {
		writeError(w, err)
		return
	}
	devices, err := a.Store.ListDevices(actorID, deviceID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

func (a *API) removeDevice(w http.ResponseWriter, r *http.Request, actorID string) {
	credential := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	_, currentDeviceID, err := a.Store.AuthenticateDevice(credential)
	if err != nil {
		writeError(w, err)
		return
	}
	if err := a.Store.RemoveDevice(actorID, currentDeviceID, r.PathValue("deviceID")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (a *API) register(w http.ResponseWriter, r *http.Request) {
	if a.AllowRegister != nil && !a.AllowRegister(authRateKey(r)) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "account registration rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	var request RegisterRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Password == "" && !a.authorizeDeployment(r) {
		writeError(w, ErrUnauthorized)
		return
	}
	session, err := a.Store.Register(request)
	if err != nil {
		a.recordAudit(audit.Event{Action: "account_register", Outcome: "failed", Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "account_register", Outcome: "success", TargetID: session.User.ID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusCreated, session)
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	if a.AllowLogin != nil && !a.AllowLogin(authRateKey(r)) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "account login rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	var request LoginRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Password == "" && !a.authorizeDeployment(r) {
		writeError(w, ErrUnauthorized)
		return
	}
	session, err := a.Store.Login(request)
	if err != nil {
		a.recordAudit(audit.Event{Action: "account_login", Outcome: "denied", Remote: r.RemoteAddr, Detail: "invalid_credentials_or_device"})
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "account_login", Outcome: "success", ActorID: session.User.ID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusOK, session)
}

func (a *API) resetPassword(w http.ResponseWriter, r *http.Request) {
	if a.AllowLogin != nil && !a.AllowLogin(authRateKey(r)) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "account recovery rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	var request PasswordResetRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	status, err := a.Store.ResetPassword(request)
	if err != nil {
		a.recordAudit(audit.Event{Action: "account_password_reset", Outcome: "denied", Remote: r.RemoteAddr, Detail: "invalid_device_proof_or_password"})
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "account_password_reset", Outcome: "success", ActorID: status.UserID, Remote: r.RemoteAddr, Detail: "sessions_revoked"})
	writeJSON(w, http.StatusOK, status)
}

func (a *API) snapshot(w http.ResponseWriter, _ *http.Request, actorID string) {
	snapshot, err := a.Store.Snapshot(actorID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (a *API) searchUsers(w http.ResponseWriter, r *http.Request, actorID string) {
	writeJSON(w, http.StatusOK, map[string]any{"users": a.Store.SearchUsers(actorID, r.URL.Query().Get("q"))})
}

func (a *API) requestFriend(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		Username string `json:"username"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	result, err := a.Store.RequestFriend(actorID, request.Username)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (a *API) acceptFriend(w http.ResponseWriter, r *http.Request, actorID string) {
	if err := a.Store.AcceptFriend(actorID, r.PathValue("requestID")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func (a *API) deleteFriendRequest(w http.ResponseWriter, r *http.Request, actorID string) {
	if err := a.Store.DeleteFriendRequest(actorID, r.PathValue("requestID")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (a *API) removeFriend(w http.ResponseWriter, r *http.Request, actorID string) {
	if err := a.Store.RemoveFriend(actorID, r.PathValue("userID")); err != nil {
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "friend_remove", Outcome: "success", ActorID: actorID, TargetID: r.PathValue("userID"), Remote: r.RemoteAddr})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (a *API) createRoom(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	room, err := a.Store.CreateRoom(actorID, request.Name)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, room)
}

func (a *API) joinRoom(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		InviteCode string `json:"invite_code"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	room, err := a.Store.JoinRoom(actorID, request.InviteCode)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, room)
}

func (a *API) inviteFriend(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		UserID string `json:"user_id"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	room, err := a.Store.InviteFriend(actorID, r.PathValue("roomID"), request.UserID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, room)
}

func (a *API) removeRoomMember(w http.ResponseWriter, r *http.Request, actorID string) {
	if err := a.Store.RemoveRoomMember(actorID, r.PathValue("roomID"), r.PathValue("userID")); err != nil {
		a.recordAudit(audit.Event{Action: "room_remove_member", Outcome: "failed", ActorID: actorID, TargetID: r.PathValue("userID"), RoomID: r.PathValue("roomID"), Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "room_remove_member", Outcome: "success", ActorID: actorID, TargetID: r.PathValue("userID"), RoomID: r.PathValue("roomID"), Remote: r.RemoteAddr})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (a *API) leaveOrDeleteRoom(w http.ResponseWriter, r *http.Request, actorID string) {
	roomID := r.PathValue("roomID")
	deleted, err := a.Store.LeaveOrDeleteRoom(actorID, roomID)
	if err != nil {
		a.recordAudit(audit.Event{Action: "room_leave_or_delete", Outcome: "failed", ActorID: actorID, RoomID: roomID, Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	action := "room_leave"
	if deleted {
		action = "room_delete"
	}
	a.recordAudit(audit.Event{Action: action, Outcome: "success", ActorID: actorID, RoomID: roomID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": deleted, "left": !deleted})
}

func (a *API) issueRoomTicket(w http.ResponseWriter, r *http.Request, actorID string) {
	if a.Tickets == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "room tickets are not configured"})
		return
	}
	var request struct {
		NodeID     string `json:"node_id"`
		PublicKey  string `json:"public_key"`
		Credential string `json:"credential"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	roomID := r.PathValue("roomID")
	grant, err := a.Store.RoomDeviceAccessWithIdentity(actorID, roomID, request.NodeID, request.PublicKey, request.Credential)
	if err != nil {
		a.recordAudit(audit.Event{Action: "ticket_issue", Outcome: "denied", ActorID: actorID, RoomID: roomID, NodeID: request.NodeID, Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	signed, err := a.Tickets.IssueAuthorized(roomID, request.NodeID, actorID, grant.AccessVersion, grant.AccountVersion)
	if err != nil {
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "ticket_issue", Outcome: "success", ActorID: actorID, RoomID: roomID, NodeID: request.NodeID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusCreated, signed)
}

func (a *API) issueNetworkTicket(w http.ResponseWriter, r *http.Request, actorID string) {
	if a.Tickets == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "network tickets are not configured"})
		return
	}
	var request struct {
		NodeID     string `json:"node_id"`
		PublicKey  string `json:"public_key"`
		Credential string `json:"credential"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	grant, err := a.Store.GlobalNetworkDeviceAccessWithIdentity(actorID, request.NodeID, request.PublicKey, request.Credential)
	if err != nil {
		a.recordAudit(audit.Event{Action: "network_ticket_issue", Outcome: "denied", ActorID: actorID, RoomID: protocol.GlobalNetworkID, NodeID: request.NodeID, Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	signed, err := a.Tickets.IssueAuthorized(protocol.GlobalNetworkID, request.NodeID, actorID, grant.AccessVersion, grant.AccountVersion)
	if err != nil {
		writeError(w, err)
		return
	}
	a.recordAudit(audit.Event{Action: "network_ticket_issue", Outcome: "success", ActorID: actorID, RoomID: protocol.GlobalNetworkID, NodeID: request.NodeID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusCreated, signed)
}

func (a *API) listRoomMessages(w http.ResponseWriter, r *http.Request, actorID string) {
	after := uint64(0)
	hasAfter := r.URL.Query().Has("after")
	if hasAfter {
		parsed, err := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		if err != nil {
			writeError(w, ErrInvalidInput)
			return
		}
		after = parsed
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeError(w, ErrInvalidInput)
			return
		}
		limit = parsed
	}
	history, err := a.Store.ListRoomMessages(actorID, r.PathValue("roomID"), after, hasAfter, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, history)
}

func (a *API) sendRoomMessage(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		ClientID string                `json:"client_id"`
		Envelope protocol.ChatEnvelope `json:"envelope"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	message, created, recipients, err := a.Store.SendRoomMessage(actorID, r.PathValue("roomID"), request.ClientID, request.Envelope)
	if err != nil {
		a.recordAudit(audit.Event{Action: "chat_send", Outcome: "denied", ActorID: actorID, RoomID: r.PathValue("roomID"), Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	if created && a.Events != nil {
		eventMessage := message
		a.Events.Publish(recipients, Event{
			ID: "evt_" + message.ID, Type: "chat_message", RoomID: message.RoomID,
			Message: &eventMessage, CreatedAt: message.CreatedAt,
		})
	}
	a.recordAudit(audit.Event{Action: "chat_send", Outcome: "success", ActorID: actorID, RoomID: message.RoomID, TargetID: message.ID, Remote: r.RemoteAddr})
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"message": message, "confirmed": true, "duplicate": !created})
}

func (a *API) markRoomRead(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		Sequence uint64 `json:"sequence"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	history, err := a.Store.MarkRoomRead(actorID, r.PathValue("roomID"), request.Sequence)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, history)
}

func (a *API) listFileTransfers(w http.ResponseWriter, _ *http.Request, actorID string) {
	transfers, err := a.Store.ListFileTransfers(actorID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"transfers": transfers})
}

func (a *API) proposeFile(w http.ResponseWriter, r *http.Request, actorID string) {
	var proposal FileProposal
	if !decodeJSON(w, r, &proposal) {
		return
	}
	transfer, recipients, err := a.Store.ProposeFile(actorID, r.PathValue("roomID"), proposal)
	if err != nil {
		a.recordAudit(audit.Event{Action: "file_propose", Outcome: "denied", ActorID: actorID, RoomID: r.PathValue("roomID"), Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	if a.Events != nil {
		eventTransfer := transfer
		a.Events.Publish(recipients, Event{ID: "evt_" + transfer.ID, Type: "file_offer", RoomID: transfer.RoomID, Transfer: &eventTransfer, CreatedAt: transfer.CreatedAt})
	}
	a.recordAudit(audit.Event{Action: "file_propose", Outcome: "success", ActorID: actorID, RoomID: transfer.RoomID, TargetID: transfer.ID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusCreated, transfer)
}

func (a *API) updateFileTransfer(w http.ResponseWriter, r *http.Request, actorID string) {
	action := r.PathValue("action")
	credential := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	_, actorDeviceID, authErr := a.Store.AuthenticateDevice(credential)
	if authErr != nil {
		writeError(w, authErr)
		return
	}
	transfer, recipients, err := a.Store.UpdateFileTransferForDevice(actorID, actorDeviceID, r.PathValue("transferID"), action)
	if err != nil {
		a.recordAudit(audit.Event{Action: "file_" + action, Outcome: "denied", ActorID: actorID, TargetID: r.PathValue("transferID"), Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	if a.Events != nil {
		eventTransfer := transfer
		a.Events.Publish(recipients, Event{ID: "evt_" + transfer.ID + "_" + transfer.Status, Type: "file_status", RoomID: transfer.RoomID, Transfer: &eventTransfer, CreatedAt: transfer.UpdatedAt})
	}
	a.recordAudit(audit.Event{Action: "file_" + action, Outcome: "success", ActorID: actorID, RoomID: transfer.RoomID, TargetID: transfer.ID, Remote: r.RemoteAddr})
	writeJSON(w, http.StatusOK, transfer)
}

func (a *API) relayVoiceSignal(w http.ResponseWriter, r *http.Request, actorID string) {
	var request struct {
		RecipientID       string                 `json:"recipient_id"`
		RecipientDeviceID string                 `json:"recipient_device_id"`
		CallID            string                 `json:"call_id"`
		SignalID          string                 `json:"signal_id"`
		Kind              string                 `json:"kind"`
		Envelope          protocol.VoiceEnvelope `json:"envelope"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	credential := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	_, senderDeviceID, authErr := a.Store.AuthenticateDevice(credential)
	if authErr != nil {
		writeError(w, authErr)
		return
	}
	signal, err := a.Store.RelayVoiceSignal(actorID, senderDeviceID, r.PathValue("roomID"), request.RecipientID, request.RecipientDeviceID, request.CallID, request.SignalID, request.Kind, request.Envelope)
	if err != nil {
		a.recordAudit(audit.Event{Action: "voice_signal", Outcome: "denied", ActorID: actorID, TargetID: request.RecipientID, RoomID: r.PathValue("roomID"), Remote: r.RemoteAddr, Detail: err.Error()})
		writeError(w, err)
		return
	}
	if a.Events != nil {
		eventSignal := signal
		a.Events.PublishDevice(request.RecipientID, signal.RecipientDeviceID, Event{ID: "evt_" + signal.ID, Type: "voice_signal", RoomID: signal.RoomID, Voice: &eventSignal, CreatedAt: signal.CreatedAt})
	}
	a.recordAudit(audit.Event{Action: "voice_signal", Outcome: "success", ActorID: actorID, TargetID: request.RecipientID, RoomID: signal.RoomID, Remote: r.RemoteAddr, Detail: signal.Kind})
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "signal_id": signal.ID, "recipient_device_id": signal.RecipientDeviceID})
}

func (a *API) events(connection *websocket.Conn) {
	if a.Events == nil {
		_ = connection.Close()
		return
	}
	credential, err := ticket.Bearer(connection.Request().Header.Get("Authorization"))
	if err != nil {
		_ = connection.Close()
		return
	}
	actorID, deviceID, err := a.Store.AuthenticateDevice(credential)
	if err != nil {
		_ = connection.Close()
		return
	}
	events, cancel := a.Events.SubscribeDevice(actorID, deviceID)
	defer cancel()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	connection.PayloadType = websocket.TextFrame
	for {
		var event Event
		select {
		case published, ok := <-events:
			if !ok {
				return
			}
			event = published
		case now := <-keepalive.C:
			event = Event{ID: "keepalive", Type: "keepalive", CreatedAt: now.UTC()}
		}
		if _, err := a.Store.Authenticate(credential); err != nil {
			return
		}
		_ = connection.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := websocket.JSON.Send(connection, event); err != nil {
			return
		}
	}
}

func (a *API) recordAudit(event audit.Event) {
	if a.Audit == nil {
		return
	}
	if err := a.Audit.Record(event); err != nil && a.Logger != nil {
		a.Logger.Printf("write security audit: %v", err)
	}
}

type authenticatedHandler func(http.ResponseWriter, *http.Request, string)

func (a *API) auth(next authenticatedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		actorID, err := a.Store.Authenticate(token)
		if err != nil {
			writeError(w, err)
			return
		}
		next(w, r, actorID)
	}
}

func (a *API) authorizeDeployment(r *http.Request) bool {
	if a.DeploymentToken == "" {
		return true
	}
	got := r.Header.Get("X-Virtual-LAN-Token")
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.DeploymentToken)) == 1
}

func authRateKey(r *http.Request) string {
	forwarded := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	if address := strings.TrimSpace(forwarded[len(forwarded)-1]); address != "" {
		return address
	}
	return r.RemoteAddr
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, ErrInvalidInput):
		status = http.StatusBadRequest
	case errors.Is(err, ErrUserNotFound), errors.Is(err, ErrRequestNotFound), errors.Is(err, ErrFriendNotFound), errors.Is(err, ErrRoomNotFound), errors.Is(err, ErrRoomMemberMissing), errors.Is(err, ErrFileTransferMissing):
		status = http.StatusNotFound
	case errors.Is(err, ErrRoomAccessDenied), errors.Is(err, ErrAccountDisabled):
		status = http.StatusForbidden
	case errors.Is(err, ErrMessageRateLimited), errors.Is(err, ErrVoiceSignalRateLimited):
		status = http.StatusTooManyRequests
	case errors.Is(err, ErrUsernameTaken), errors.Is(err, ErrDeviceRegistered), errors.Is(err, ErrAlreadyFriends), errors.Is(err, ErrRequestExists), errors.Is(err, ErrFriendRequired), errors.Is(err, ErrAlreadyRoomMember), errors.Is(err, ErrFileTransferConflict), errors.Is(err, ErrVoiceRecipientOffline):
		status = http.StatusConflict
	}
	message := err.Error()
	if status == http.StatusInternalServerError {
		message = "internal server error"
	}
	writeJSON(w, status, map[string]string{"error": message})
}
