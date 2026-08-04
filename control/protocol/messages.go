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
	PeerPathQUICRelay                 = "quic_relay"
	PeerPathWSSRelay                  = "wss_relay"
	PeerPathOffline                   = "offline"
	MaxRoomLength                     = 128
	MaxNodeIDLength                   = 128
	MaxNameLength                     = 64
	MaxCandidates                     = 64
	MaxCandidateAddrLength            = 128
	MaxICECandidateLength             = 1024
	MaxICECredentialLength            = 256
)

// Candidate is an address at which a node might be reachable directly.
type Candidate struct {
	Type string `json:"type"`
	Addr string `json:"addr"`
}

// ICESession is a target-scoped RFC ICE offer. The coordinator returns only
// the offer addressed to the requesting node and never exposes other targets.
type ICESession struct {
	Generation string   `json:"generation"`
	Ufrag      string   `json:"ufrag"`
	Password   string   `json:"password"`
	Candidates []string `json:"candidates"`
}

// Peer is the coordinator's current view of a room member.
type Peer struct {
	NodeID     string                `json:"node_id"`
	Name       string                `json:"name"`
	PublicKey  string                `json:"public_key"`
	VirtualIP  string                `json:"virtual_ip"`
	Candidates []Candidate           `json:"candidates"`
	UpdatedAt  time.Time             `json:"updated_at"`
	ICE        *ICESession           `json:"ice,omitempty"`
	ICEOffers  map[string]ICESession `json:"-"`
}

// HeartbeatRequest joins a room and refreshes a node's endpoint set.
type HeartbeatRequest struct {
	Room       string                `json:"room"`
	NodeID     string                `json:"node_id"`
	Name       string                `json:"name"`
	PublicKey  string                `json:"public_key"`
	Candidates []Candidate           `json:"candidates"`
	ICEOffers  map[string]ICESession `json:"ice_offers,omitempty"`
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
	RoomID            string              `json:"room_id"`
	NodeID            string              `json:"node_id"`
	VirtualIP         string              `json:"virtual_ip"`
	Network           string              `json:"network"`
	Peers             []Peer              `json:"peers"`
	DirectPeers       []string            `json:"direct_peers"`
	DirectEndpoints   map[string]string   `json:"direct_endpoints,omitempty"`
	DirectPaths       []DirectPathStatus  `json:"direct_paths,omitempty"`
	ICEPaths          []ICEPathStatus     `json:"ice_paths,omitempty"`
	PeerPaths         map[string]string   `json:"peer_paths,omitempty"`
	RelayAvailable    bool                `json:"relay_available"`
	UDPRelayReady     bool                `json:"udp_relay_ready"`
	QUICRelayReady    bool                `json:"quic_relay_ready"`
	WSSRelayReady     bool                `json:"wss_relay_ready"`
	SelectedRelay     string              `json:"selected_relay,omitempty"`
	RelayPaths        []RelayPathStatus   `json:"relay_paths,omitempty"`
	Candidates        []Candidate         `json:"candidates,omitempty"`
	MessagesSent      uint64              `json:"messages_sent"`
	MessagesReceived  uint64              `json:"messages_received"`
	PortMapping       PortMappingStatus   `json:"port_mapping"`
	NetworkPolicy     string              `json:"network_policy,omitempty"`
	MinecraftLANReady bool                `json:"minecraft_lan_ready"`
	GameProfiles      []GameProfileStatus `json:"game_profiles,omitempty"`
	TunReady          bool                `json:"tun_ready"`
	TunError          string              `json:"tun_error,omitempty"`
	UpdatedAt         time.Time           `json:"updated_at"`
}

type GameProfileStatus struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Ready       bool             `json:"ready"`
	Routes      []string         `json:"routes,omitempty"`
	Ports       []GamePortStatus `json:"ports,omitempty"`
}

type GamePortStatus struct {
	Protocol string `json:"protocol"`
	From     uint16 `json:"from"`
	To       uint16 `json:"to"`
	Purpose  string `json:"purpose"`
}

type ICEPathStatus struct {
	PeerID          string `json:"peer_id"`
	State           string `json:"state"`
	LocalCandidate  string `json:"local_candidate,omitempty"`
	RemoteCandidate string `json:"remote_candidate,omitempty"`
	Controlling     bool   `json:"controlling"`
	Error           string `json:"error,omitempty"`
}

// DirectPathStatus is one authenticated candidate-pair route. Selected marks
// the nominated path currently used ahead of relays.
type DirectPathStatus struct {
	PeerID        string    `json:"peer_id"`
	Endpoint      string    `json:"endpoint"`
	CandidateType string    `json:"candidate_type"`
	IPv6          bool      `json:"ipv6"`
	RTTMillis     int64     `json:"rtt_ms"`
	JitterMillis  int64     `json:"jitter_ms"`
	Loss          float64   `json:"loss"`
	Score         float64   `json:"score"`
	Selected      bool      `json:"selected"`
	LastSeen      time.Time `json:"last_seen,omitempty"`
}

// PortMappingStatus describes optional router-assisted UDP reachability.
// It is diagnostic only: a failed or unsupported mapping never means the
// encrypted network itself is unavailable.
type PortMappingStatus struct {
	Enabled   bool      `json:"enabled"`
	Supported bool      `json:"supported"`
	Protocols []string  `json:"protocols,omitempty"`
	Method    string    `json:"method,omitempty"`
	External  string    `json:"external,omitempty"`
	GoodUntil time.Time `json:"good_until,omitempty"`
	LastProbe time.Time `json:"last_probe,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type RelayPathStatus struct {
	ID        string  `json:"id"`
	Region    string  `json:"region,omitempty"`
	Transport string  `json:"transport"`
	Address   string  `json:"address"`
	Available bool    `json:"available"`
	RTTMillis int64   `json:"rtt_ms"`
	JitterMS  int64   `json:"jitter_ms"`
	Loss      float64 `json:"loss"`
	Score     float64 `json:"score"`
	Selected  bool    `json:"selected"`
}
