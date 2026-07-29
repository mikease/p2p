package protocol

import "time"

const (
	// GlobalNetworkID is the single account-level mesh joined by every signed-in
	// device. Rooms remain social/chat permission groups and never select the
	// virtual adapter or its address space.
	GlobalNetworkID                   = "mesh-global"
	GlobalNetworkAccessVersion uint64 = 1
	NetworkPolicyAll                  = "all"
	NetworkPolicySocial               = "social"
	NetworkPolicyAccount              = "account"
	PeerPathP2P                       = "p2p"
	PeerPathUDPRelay                  = "udp_relay"
	PeerPathWSSRelay                  = "wss_relay"
	PeerPathOffline                   = "offline"
	MaxRoomLength                     = 128
	MaxNodeIDLength                   = 128
	MaxNameLength                     = 64
	MaxCandidates                     = 64
	MaxCandidateAddrLength            = 128
)

// Candidate is an address at which a node might be reachable directly.
type Candidate struct {
	Type string `json:"type"`
	Addr string `json:"addr"`
}

// Peer is the coordinator's current view of a room member.
type Peer struct {
	NodeID     string      `json:"node_id"`
	Name       string      `json:"name"`
	PublicKey  string      `json:"public_key"`
	VirtualIP  string      `json:"virtual_ip"`
	Candidates []Candidate `json:"candidates"`
	UpdatedAt  time.Time   `json:"updated_at"`
}

// HeartbeatRequest joins a room and refreshes a node's endpoint set.
type HeartbeatRequest struct {
	Room       string      `json:"room"`
	NodeID     string      `json:"node_id"`
	Name       string      `json:"name"`
	PublicKey  string      `json:"public_key"`
	Candidates []Candidate `json:"candidates"`
}

// HeartbeatResponse is a snapshot of the other live room members.
type HeartbeatResponse struct {
	VirtualIP string `json:"virtual_ip"`
	Network   string `json:"network"`
	Policy    string `json:"policy,omitempty"`
	Peers     []Peer `json:"peers"`
}

// ClientStatus is atomically written by the network core for the local desktop
// process. It contains virtual-LAN routing data but no credentials.
type ClientStatus struct {
	RoomID            string            `json:"room_id"`
	NodeID            string            `json:"node_id"`
	VirtualIP         string            `json:"virtual_ip"`
	Network           string            `json:"network"`
	Peers             []Peer            `json:"peers"`
	DirectPeers       []string          `json:"direct_peers"`
	DirectEndpoints   map[string]string `json:"direct_endpoints,omitempty"`
	PeerPaths         map[string]string `json:"peer_paths,omitempty"`
	RelayAvailable    bool              `json:"relay_available"`
	UDPRelayReady     bool              `json:"udp_relay_ready"`
	WSSRelayReady     bool              `json:"wss_relay_ready"`
	NetworkPolicy     string            `json:"network_policy,omitempty"`
	MinecraftLANReady bool              `json:"minecraft_lan_ready"`
	TunReady          bool              `json:"tun_ready"`
	TunError          string            `json:"tun_error,omitempty"`
	UpdatedAt         time.Time         `json:"updated_at"`
}
