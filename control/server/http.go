package server

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"

	"virtual-lan/control/audit"
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
)

type HTTP struct {
	Store                *Store
	Token                string
	InternalToken        string
	AdminToken           string
	Logger               *log.Logger
	Audit                *audit.Logger
	Social               *social.API
	Tickets              *ticket.Manager
	NetworkPolicy        string
	IntrospectionLimiter *RateLimiter
}

func (h *HTTP) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("POST /v1/heartbeat", h.heartbeat)
	if h.Tickets != nil && h.Social != nil {
		mux.HandleFunc("POST /v1/tickets/introspect", h.introspectTicket)
	}
	if h.Social != nil {
		h.Social.Register(mux)
	}
	if h.Social != nil && h.AdminToken != "" {
		mux.HandleFunc("POST /v1/admin/users/{username}/disable", h.disableUser)
		mux.HandleFunc("POST /v1/admin/users/{username}/enable", h.enableUser)
		mux.HandleFunc("POST /v1/admin/users/{username}/revoke-sessions", h.revokeUserSessions)
	}
	return mux
}

func (h *HTTP) heartbeat(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()
	var req protocol.HeartbeatRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	publicKey, keyErr := base64.RawStdEncoding.DecodeString(req.PublicKey)
	if req.Room == "" || req.NodeID == "" || len(req.Room) > protocol.MaxRoomLength || len(req.NodeID) > protocol.MaxNodeIDLength ||
		len(req.Name) > protocol.MaxNameLength ||
		strings.ContainsAny(req.Room, "\x00\r\n") || strings.ContainsAny(req.NodeID, "\x00\r\n") ||
		strings.ContainsAny(req.Name, "\x00\r\n") || len(req.Candidates) > protocol.MaxCandidates || !validCandidates(req.Candidates) ||
		!validICEOffers(req.NodeID, req.ICEOffers) ||
		keyErr != nil || len(publicKey) != 32 {
		http.Error(w, "invalid heartbeat", http.StatusBadRequest)
		return
	}
	authorizedUserID := ""
	if h.Tickets != nil {
		credential, err := ticket.Bearer(r.Header.Get("Authorization"))
		if err != nil {
			h.recordAudit(audit.Event{Action: "heartbeat_authorize", Outcome: "denied", RoomID: req.Room, NodeID: req.NodeID, Remote: requestRemote(r), Detail: "missing_ticket"})
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		claims, err := h.Tickets.Verify(credential, req.Room, req.NodeID)
		if err != nil {
			h.recordAudit(audit.Event{Action: "heartbeat_authorize", Outcome: "denied", RoomID: req.Room, NodeID: req.NodeID, Remote: requestRemote(r), Detail: "invalid_ticket"})
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if h.Social != nil {
			if err := h.Social.Store.AuthorizeNetworkIdentity(claims.UserID, claims.RoomID, claims.NodeID, claims.AccessVersion, claims.AccountVersion, req.PublicKey); err != nil {
				h.recordAudit(audit.Event{Action: "heartbeat_authorize", Outcome: "denied", ActorID: claims.UserID, RoomID: claims.RoomID, NodeID: claims.NodeID, Remote: requestRemote(r), Detail: "revoked_or_identity_mismatch"})
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		authorizedUserID = claims.UserID
	} else if h.Token != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(h.Token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	result, err := h.Store.Heartbeat(req)
	if err != nil {
		if errors.Is(err, ErrPublicKeyConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if errors.Is(err, ErrAddressPoolExhausted) {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "coordinator error", http.StatusInternalServerError)
		return
	}
	if req.Room == protocol.GlobalNetworkID && h.Social != nil && authorizedUserID != "" {
		policy := h.NetworkPolicy
		if policy == "" {
			policy = protocol.NetworkPolicyAll
		}
		devices, directoryErr := h.Social.Store.AuthorizedNetworkDevices(authorizedUserID, policy)
		if directoryErr != nil {
			http.Error(w, "coordinator policy error", http.StatusInternalServerError)
			return
		}
		result.Peers = h.authorizedGlobalPeers(req.NodeID, result.Peers, devices)
		result.Policy = policy
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(result); err != nil && h.Logger != nil {
		h.Logger.Printf("encode response: %v", err)
	}
}

func validICEOffers(localNodeID string, offers map[string]protocol.ICESession) bool {
	if len(offers) > protocol.MaxCandidates {
		return false
	}
	for target, offer := range offers {
		if target == "" || target == localNodeID || len(target) > protocol.MaxNodeIDLength || strings.ContainsAny(target, "\x00\r\n") ||
			offer.Generation == "" || len(offer.Generation) > protocol.MaxICECredentialLength ||
			offer.Ufrag == "" || len(offer.Ufrag) > protocol.MaxICECredentialLength ||
			offer.Password == "" || len(offer.Password) > protocol.MaxICECredentialLength ||
			len(offer.Candidates) > protocol.MaxCandidates {
			return false
		}
		for _, candidate := range offer.Candidates {
			if candidate == "" || len(candidate) > protocol.MaxICECandidateLength || strings.ContainsAny(candidate, "\x00\r\n") {
				return false
			}
		}
	}
	return true
}

func (h *HTTP) authorizedGlobalPeers(localNodeID string, live []protocol.Peer, devices []social.NetworkDevice) []protocol.Peer {
	liveByNode := make(map[string]protocol.Peer, len(live))
	for _, peer := range live {
		liveByNode[peer.NodeID] = peer
	}
	peers := make([]protocol.Peer, 0, len(devices))
	for _, device := range devices {
		if device.NodeID == "" || device.NodeID == localNodeID {
			continue
		}
		if peer, online := liveByNode[device.NodeID]; online {
			if device.PublicKey != "" && peer.PublicKey != device.PublicKey {
				continue
			}
			peer.Name = device.Name
			peers = append(peers, peer)
			continue
		}
		if device.PublicKey == "" {
			continue
		}
		virtualIP, allocated := h.Store.LeaseAddress(protocol.GlobalNetworkID, device.NodeID)
		if !allocated {
			continue
		}
		peers = append(peers, protocol.Peer{NodeID: device.NodeID, Name: device.Name, PublicKey: device.PublicKey, VirtualIP: virtualIP})
	}
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Name == peers[j].Name {
			return peers[i].NodeID < peers[j].NodeID
		}
		return peers[i].Name < peers[j].Name
	})
	return peers
}

func (h *HTTP) introspectTicket(w http.ResponseWriter, r *http.Request) {
	remote := requestRemote(r)
	internalAuthorized := h.InternalToken != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Virtual-LAN-Internal-Token")), []byte(h.InternalToken)) == 1
	rateKey := "untrusted:" + remote
	if internalAuthorized {
		rateKey = "trusted:" + remote
	}
	if h.IntrospectionLimiter != nil && !h.IntrospectionLimiter.Allow(rateKey) {
		h.recordAudit(audit.Event{Action: "ticket_introspect", Outcome: "rate_limited", Remote: remote})
		w.Header().Set("Retry-After", "1")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if !internalAuthorized {
		h.recordAudit(audit.Event{Action: "ticket_introspect", Outcome: "denied", Remote: remote, Detail: "invalid_internal_token"})
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	credential, err := ticket.Bearer(r.Header.Get("Authorization"))
	if err != nil {
		h.recordAudit(audit.Event{Action: "ticket_introspect", Outcome: "denied", Remote: remote, Detail: "missing_ticket"})
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	defer r.Body.Close()
	var request struct {
		RoomID string `json:"room_id"`
		NodeID string `json:"node_id"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	claims, err := h.Tickets.Verify(credential, request.RoomID, request.NodeID)
	if err != nil || h.Social.Store.AuthorizeTicket(claims.UserID, claims.RoomID, claims.NodeID, claims.AccessVersion, claims.AccountVersion) != nil {
		event := audit.Event{Action: "ticket_introspect", Outcome: "denied", RoomID: request.RoomID, NodeID: request.NodeID, Remote: remote, Detail: "invalid_or_revoked_ticket"}
		if err == nil {
			event.ActorID = claims.UserID
		}
		h.recordAudit(event)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *HTTP) disableUser(w http.ResponseWriter, r *http.Request) {
	h.changeUserDisabled(w, r, true)
}

func (h *HTTP) enableUser(w http.ResponseWriter, r *http.Request) {
	h.changeUserDisabled(w, r, false)
}

func (h *HTTP) changeUserDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	action := "account_enable"
	if disabled {
		action = "account_disable"
	}
	if !h.authorizeAdmin(r, action) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	status, err := h.Social.Store.SetUserDisabled(r.PathValue("username"), disabled)
	if err != nil {
		h.recordAudit(audit.Event{Action: action, Outcome: "failed", Remote: requestRemote(r), Detail: err.Error()})
		if errors.Is(err, social.ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, "account update failed", http.StatusInternalServerError)
		return
	}
	h.recordAudit(audit.Event{Action: action, Outcome: "success", TargetID: status.UserID, Remote: requestRemote(r)})
	writeHTTPJSON(w, http.StatusOK, status)
}

func (h *HTTP) revokeUserSessions(w http.ResponseWriter, r *http.Request) {
	const action = "account_revoke_sessions"
	if !h.authorizeAdmin(r, action) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	status, err := h.Social.Store.RevokeUserSessions(r.PathValue("username"))
	if err != nil {
		h.recordAudit(audit.Event{Action: action, Outcome: "failed", Remote: requestRemote(r), Detail: err.Error()})
		if errors.Is(err, social.ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, "session revocation failed", http.StatusInternalServerError)
		return
	}
	h.recordAudit(audit.Event{Action: action, Outcome: "success", TargetID: status.UserID, Remote: requestRemote(r), Detail: "revoked_sessions"})
	writeHTTPJSON(w, http.StatusOK, status)
}

func (h *HTTP) authorizeAdmin(r *http.Request, action string) bool {
	allowed := h.AdminToken != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Virtual-LAN-Admin-Token")), []byte(h.AdminToken)) == 1
	if !allowed {
		h.recordAudit(audit.Event{Action: action, Outcome: "denied", Remote: requestRemote(r), Detail: "invalid_admin_token"})
	}
	return allowed
}

func (h *HTTP) recordAudit(event audit.Event) {
	if h.Audit == nil {
		return
	}
	if err := h.Audit.Record(event); err != nil && h.Logger != nil {
		h.Logger.Printf("write security audit: %v", err)
	}
}

func requestRemote(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func writeHTTPJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func validCandidates(values []protocol.Candidate) bool {
	for _, candidate := range values {
		if candidate.Type != "host" && candidate.Type != "srflx" && candidate.Type != "mapped" {
			return false
		}
		if candidate.Addr == "" || len(candidate.Addr) > protocol.MaxCandidateAddrLength {
			return false
		}
		addr, err := netip.ParseAddrPort(candidate.Addr)
		if err != nil || addr.Port() == 0 || addr.Addr().IsUnspecified() || addr.Addr().IsMulticast() {
			return false
		}
	}
	return true
}
