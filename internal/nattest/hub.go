package nattest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"

	"virtual-lan/control/protocol"
)

const observationTTL = 12 * time.Second

type Hub struct {
	mu           sync.Mutex
	runID        string
	expected     []string
	expectedSet  map[string]bool
	scenarios    []Scenario
	index        int
	generation   uint64
	startedAt    time.Time
	scenarioAt   time.Time
	observations map[string]Observation
	lastSeen     map[string]time.Time
	results      []ScenarioResult
	done         bool
}

func NewHub(expected []string, scenarios []Scenario, now time.Time) (*Hub, error) {
	if len(expected) < 2 {
		return nil, fmt.Errorf("at least two expected agents are required")
	}
	set := make(map[string]bool, len(expected))
	clean := make([]string, 0, len(expected))
	for _, id := range expected {
		if id == "" || set[id] {
			return nil, fmt.Errorf("agent IDs must be non-empty and unique")
		}
		set[id] = true
		clean = append(clean, id)
	}
	if len(scenarios) == 0 {
		return nil, fmt.Errorf("at least one scenario is required")
	}
	for _, scenario := range scenarios {
		if scenario.Name == "" || scenario.Duration <= 0 {
			return nil, fmt.Errorf("scenario name and duration are required")
		}
	}
	sort.Strings(clean)
	return &Hub{
		runID: randomID(), expected: clean, expectedSet: set, scenarios: append([]Scenario(nil), scenarios...),
		generation: 1, startedAt: now, observations: make(map[string]Observation), lastSeen: make(map[string]time.Time),
	}, nil
}

func (h *Hub) Update(observation Observation, now time.Time) (Command, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.expectedSet[observation.AgentID] {
		return Command{}, fmt.Errorf("agent %q is not part of this run", observation.AgentID)
	}
	observation.UpdatedAt = now.UTC()
	h.observations[observation.AgentID] = cloneObservation(observation)
	h.lastSeen[observation.AgentID] = now.UTC()
	h.advanceLocked(now)
	return h.commandLocked(), nil
}

func (h *Hub) Report(now time.Time) Report {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.advanceLocked(now)
	report := Report{
		RunID: h.runID, ExpectedAgents: append([]string(nil), h.expected...), StartedAt: h.startedAt,
		Generation: h.generation, Results: append([]ScenarioResult(nil), h.results...), Done: h.done,
		LastSeen: make(map[string]time.Time, len(h.lastSeen)),
	}
	for id, seen := range h.lastSeen {
		report.LastSeen[id] = seen
		if now.Sub(seen) <= observationTTL {
			report.OnlineAgents = append(report.OnlineAgents, id)
		}
	}
	sort.Strings(report.OnlineAgents)
	if h.done {
		report.FinishedAt = h.finishedAtLocked()
	} else {
		current := h.scenarios[h.index]
		report.Current = &current
	}
	return report
}

func (h *Hub) advanceLocked(now time.Time) {
	if h.done {
		return
	}
	if !h.allReadyLocked(now) {
		h.scenarioAt = time.Time{}
		return
	}
	if h.scenarioAt.IsZero() {
		h.scenarioAt = now.UTC()
		return
	}
	if now.Sub(h.scenarioAt) < h.scenarios[h.index].Duration {
		return
	}
	h.results = append(h.results, h.evaluateLocked(now))
	h.index++
	h.scenarioAt = time.Time{}
	if h.index >= len(h.scenarios) {
		h.done = true
		return
	}
	h.generation++
}

func (h *Hub) allReadyLocked(now time.Time) bool {
	for _, id := range h.expected {
		observation, ok := h.observations[id]
		if !ok || observation.Generation != h.generation || !observation.ClientRunning || observation.ClientStatus.NodeID == "" ||
			observation.ClientStatus.UpdatedAt.IsZero() || now.Sub(observation.ClientStatus.UpdatedAt) > observationTTL || now.Sub(h.lastSeen[id]) > observationTTL {
			return false
		}
	}
	return true
}

func (h *Hub) commandLocked() Command {
	command := Command{RunID: h.runID, Generation: h.generation, Done: h.done}
	if !h.done {
		scenario := h.scenarios[h.index]
		command.Scenario = &scenario
	}
	return command
}

func (h *Hub) evaluateLocked(now time.Time) ScenarioResult {
	scenario := h.scenarios[h.index]
	result := ScenarioResult{Scenario: scenario, StartedAt: h.scenarioAt, FinishedAt: now.UTC(), Passed: true}
	nodeByAgent := make(map[string]string, len(h.expected))
	for _, id := range h.expected {
		observation := cloneObservation(h.observations[id])
		result.Agents = append(result.Agents, observation)
		nodeByAgent[id] = observation.ClientStatus.NodeID
		result.addCheck(Check{AgentID: id, Name: "client_running", Passed: observation.ClientRunning && observation.Error == "", Detail: observation.Error})
		result.addCheck(Check{AgentID: id, Name: "status_fresh", Passed: !observation.ClientStatus.UpdatedAt.IsZero() && now.Sub(observation.ClientStatus.UpdatedAt) <= observationTTL, Detail: observation.ClientStatus.UpdatedAt.String()})
		result.addCheck(Check{AgentID: id, Name: "candidates", Passed: len(observation.ClientStatus.Candidates) > 0, Detail: fmt.Sprintf("count=%d", len(observation.ClientStatus.Candidates))})
		result.addCheck(Check{AgentID: id, Name: "encrypted_messages", Passed: observation.ClientStatus.MessagesSent > 0 && observation.ClientStatus.MessagesReceived > 0, Detail: fmt.Sprintf("sent=%d received=%d", observation.ClientStatus.MessagesSent, observation.ClientStatus.MessagesReceived)})
		if scenario.RequireTUN {
			result.addCheck(Check{AgentID: id, Name: "tun_ready", Passed: observation.ClientStatus.TunReady, Detail: observation.ClientStatus.TunError})
		}
	}
	for _, sourceAgent := range h.expected {
		observation := h.observations[sourceAgent]
		for _, targetAgent := range h.expected {
			if sourceAgent == targetAgent {
				continue
			}
			targetNode := nodeByAgent[targetAgent]
			path := observation.ClientStatus.PeerPaths[targetNode]
			pathOK := path != "" && path != protocol.PeerPathOffline
			if scenario.RequireDirect {
				pathOK = path == protocol.PeerPathP2P
			}
			if scenario.DisableDirect {
				pathOK = path == protocol.PeerPathUDPRelay || path == protocol.PeerPathQUICRelay || path == protocol.PeerPathWSSRelay
			}
			result.addCheck(Check{AgentID: sourceAgent, PeerID: targetAgent, Name: "transport_path", Passed: pathOK, Detail: path})
			if scenario.RequireTUN {
				ping := observation.Pings[targetNode]
				result.addCheck(Check{AgentID: sourceAgent, PeerID: targetAgent, Name: "virtual_ip_ping", Passed: ping.Success, Detail: ping.VirtualIP + " " + ping.Error})
			}
		}
	}
	return result
}

func (r *ScenarioResult) addCheck(check Check) {
	r.Checks = append(r.Checks, check)
	if !check.Passed {
		r.Passed = false
	}
}

func (h *Hub) finishedAtLocked() time.Time {
	if len(h.results) == 0 {
		return time.Time{}
	}
	return h.results[len(h.results)-1].FinishedAt
}

func cloneObservation(value Observation) Observation {
	value.ClientStatus.Peers = append([]protocol.Peer(nil), value.ClientStatus.Peers...)
	value.ClientStatus.DirectPeers = append([]string(nil), value.ClientStatus.DirectPeers...)
	value.ClientStatus.Candidates = append([]protocol.Candidate(nil), value.ClientStatus.Candidates...)
	value.ClientStatus.RelayPaths = append([]protocol.RelayPathStatus(nil), value.ClientStatus.RelayPaths...)
	value.ClientStatus.PeerPaths = cloneStringMap(value.ClientStatus.PeerPaths)
	value.ClientStatus.DirectEndpoints = cloneStringMap(value.ClientStatus.DirectEndpoints)
	value.Pings = clonePings(value.Pings)
	return value
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func clonePings(source map[string]PingResult) map[string]PingResult {
	if source == nil {
		return nil
	}
	result := make(map[string]PingResult, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func randomID() string {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}
