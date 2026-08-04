// Package nattest provides a bounded, outbound-only orchestration protocol
// for real-machine cross-NAT tests. Agents can only start the configured
// Virtual LAN client in predefined scenarios; the hub cannot execute an
// arbitrary command on a remote machine.
package nattest

import (
	"time"

	"virtual-lan/control/protocol"
)

const (
	ScenarioDirectPreferred = "direct-preferred"
	ScenarioRelayOnly       = "relay-only"
)

type Scenario struct {
	Name          string        `json:"name"`
	Duration      time.Duration `json:"duration"`
	DisableDirect bool          `json:"disable_direct"`
	RequireDirect bool          `json:"require_direct"`
	RequireTUN    bool          `json:"require_tun"`
}

func DefaultScenarios(duration time.Duration, requireTUN bool) []Scenario {
	if duration <= 0 {
		duration = 45 * time.Second
	}
	return []Scenario{
		{Name: ScenarioDirectPreferred, Duration: duration, RequireDirect: true, RequireTUN: requireTUN},
		{Name: ScenarioRelayOnly, Duration: duration, DisableDirect: true, RequireTUN: requireTUN},
	}
}

type Command struct {
	RunID      string    `json:"run_id"`
	Generation uint64    `json:"generation"`
	Scenario   *Scenario `json:"scenario,omitempty"`
	Done       bool      `json:"done"`
}

type PingResult struct {
	VirtualIP string `json:"virtual_ip"`
	Success   bool   `json:"success"`
	Error     string `json:"error,omitempty"`
}

type Observation struct {
	AgentID       string                `json:"agent_id"`
	Hostname      string                `json:"hostname"`
	Generation    uint64                `json:"generation"`
	ClientRunning bool                  `json:"client_running"`
	ClientStatus  protocol.ClientStatus `json:"client_status"`
	Pings         map[string]PingResult `json:"pings,omitempty"`
	Error         string                `json:"error,omitempty"`
	UpdatedAt     time.Time             `json:"updated_at"`
}

type HeartbeatRequest struct {
	Observation Observation `json:"observation"`
}

type HeartbeatResponse struct {
	Command Command `json:"command"`
}

type Check struct {
	AgentID string `json:"agent_id"`
	PeerID  string `json:"peer_id,omitempty"`
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Detail  string `json:"detail"`
}

type ScenarioResult struct {
	Scenario   Scenario      `json:"scenario"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt time.Time     `json:"finished_at"`
	Passed     bool          `json:"passed"`
	Checks     []Check       `json:"checks"`
	Agents     []Observation `json:"agents"`
}

type Report struct {
	RunID          string               `json:"run_id"`
	ExpectedAgents []string             `json:"expected_agents"`
	StartedAt      time.Time            `json:"started_at"`
	FinishedAt     time.Time            `json:"finished_at,omitempty"`
	Current        *Scenario            `json:"current,omitempty"`
	Generation     uint64               `json:"generation"`
	OnlineAgents   []string             `json:"online_agents"`
	Results        []ScenarioResult     `json:"results"`
	LastSeen       map[string]time.Time `json:"last_seen"`
	Done           bool                 `json:"done"`
}
