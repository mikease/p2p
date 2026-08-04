// Package icetransport provides target-scoped, standards-compliant RFC ICE
// sessions. Each peer gets an independent checklist and credentials; the
// existing encrypted UDP puncher and relays remain compatibility fallbacks.
package icetransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	ice "github.com/pion/ice/v4"
	pionstun "github.com/pion/stun/v3"
	"virtual-lan/control/protocol"
)

type Config struct {
	NodeID          string
	STUNServers     []string
	IncludeLoopback bool
	OnPacket        func(peerID string, datagram []byte)
	OnChange        func()
	Logf            func(string, ...any)
}

type Status struct {
	PeerID          string
	State           string
	LocalCandidate  string
	RemoteCandidate string
	Controlling     bool
	Error           string
}

type session struct {
	peerID           string
	agent            *ice.Agent
	offer            protocol.ICESession
	remoteGeneration string
	remoteSeen       map[string]bool
	conn             *ice.Conn
	connected        bool
	connecting       bool
	state            string
	localCandidate   string
	remoteCandidate  string
	lastError        string
	controlling      bool
}

type Manager struct {
	ctx      context.Context
	cancel   context.CancelFunc
	config   Config
	urls     []*pionstun.URI
	mu       sync.RWMutex
	sessions map[string]*session
	closed   bool
}

func New(parent context.Context, config Config) (*Manager, error) {
	if strings.TrimSpace(config.NodeID) == "" {
		return nil, errors.New("ICE node ID is required")
	}
	urls, err := parseSTUNURLs(config.STUNServers)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	return &Manager{ctx: ctx, cancel: cancel, config: config, urls: urls, sessions: make(map[string]*session)}, nil
}

// UpdatePeers creates local offers, applies remote trickle candidates and
// closes sessions for peers no longer online.
func (m *Manager) UpdatePeers(peers []protocol.Peer) {
	live := make(map[string]protocol.Peer, len(peers))
	for _, peer := range peers {
		if peer.NodeID != "" && peer.NodeID != m.config.NodeID && !peer.UpdatedAt.IsZero() {
			live[peer.NodeID] = peer
		}
	}
	for peerID := range live {
		if err := m.ensure(peerID); err != nil {
			m.setError(peerID, err)
		}
	}
	for peerID, peer := range live {
		if peer.ICE != nil {
			m.applyRemote(peerID, *peer.ICE)
		}
	}
	m.mu.Lock()
	var stale []*session
	for peerID, current := range m.sessions {
		if _, ok := live[peerID]; !ok {
			delete(m.sessions, peerID)
			stale = append(stale, current)
		}
	}
	m.mu.Unlock()
	for _, current := range stale {
		_ = current.agent.Close()
	}
	if len(stale) > 0 {
		m.changed()
	}
}

func (m *Manager) ensure(peerID string) error {
	m.mu.RLock()
	_, exists := m.sessions[peerID]
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return errors.New("ICE manager is closed")
	}
	if exists {
		return nil
	}

	options := []ice.AgentOption{
		ice.WithUrls(m.urls),
		ice.WithNetworkTypes([]ice.NetworkType{ice.NetworkTypeUDP4, ice.NetworkTypeUDP6}),
		ice.WithCandidateTypes([]ice.CandidateType{ice.CandidateTypeHost, ice.CandidateTypeServerReflexive}),
		ice.WithMulticastDNSMode(ice.MulticastDNSModeDisabled),
		ice.WithContinualGatheringPolicy(ice.GatherContinually),
		ice.WithDisconnectedTimeout(15 * time.Second),
		ice.WithFailedTimeout(30 * time.Second),
		ice.WithKeepaliveInterval(2 * time.Second),
	}
	if m.config.IncludeLoopback {
		options = append(options, ice.WithIncludeLoopback())
	}
	agent, err := ice.NewAgentWithOptions(options...)
	if err != nil {
		return fmt.Errorf("create ICE agent for %s: %w", peerID, err)
	}
	ufrag, password, err := agent.GetLocalUserCredentials()
	if err != nil {
		_ = agent.Close()
		return fmt.Errorf("get ICE credentials for %s: %w", peerID, err)
	}
	current := &session{
		peerID: peerID, agent: agent, remoteSeen: make(map[string]bool), state: "gathering",
		controlling: m.config.NodeID < peerID,
		offer:       protocol.ICESession{Generation: ufrag, Ufrag: ufrag, Password: password},
	}
	m.mu.Lock()
	if m.closed || m.sessions[peerID] != nil {
		m.mu.Unlock()
		_ = agent.Close()
		return nil
	}
	m.sessions[peerID] = current
	m.mu.Unlock()

	_ = agent.OnCandidate(func(candidate ice.Candidate) {
		if candidate == nil {
			m.setStateIfCurrent(current, "gathered", "")
			return
		}
		m.mu.Lock()
		if m.sessions[peerID] == current {
			raw := candidate.Marshal()
			if !contains(current.offer.Candidates, raw) && len(current.offer.Candidates) < protocol.MaxCandidates {
				current.offer.Candidates = append(current.offer.Candidates, raw)
			}
		}
		m.mu.Unlock()
		m.changed()
	})
	_ = agent.OnConnectionStateChange(func(state ice.ConnectionState) {
		m.mu.Lock()
		if m.sessions[peerID] == current {
			current.state = strings.ToLower(state.String())
			if state == ice.ConnectionStateDisconnected || state == ice.ConnectionStateFailed || state == ice.ConnectionStateClosed {
				current.connected = false
			}
		}
		m.mu.Unlock()
		m.changed()
	})
	_ = agent.OnSelectedCandidatePairChange(func(local, remote ice.Candidate) {
		m.mu.Lock()
		if m.sessions[peerID] == current {
			current.localCandidate = candidateEndpoint(local)
			current.remoteCandidate = candidateEndpoint(remote)
		}
		m.mu.Unlock()
		m.changed()
	})
	if err := agent.GatherCandidates(); err != nil {
		_ = agent.Close()
		m.mu.Lock()
		if m.sessions[peerID] == current {
			delete(m.sessions, peerID)
		}
		m.mu.Unlock()
		return fmt.Errorf("gather ICE candidates for %s: %w", peerID, err)
	}
	m.changed()
	return nil
}

func (m *Manager) applyRemote(peerID string, remote protocol.ICESession) {
	m.mu.Lock()
	current := m.sessions[peerID]
	if current == nil || remote.Generation == "" {
		m.mu.Unlock()
		return
	}
	if current.remoteGeneration != "" && current.remoteGeneration != remote.Generation {
		m.mu.Unlock()
		m.restart(peerID)
		return
	}
	current.remoteGeneration = remote.Generation
	var additions []string
	for _, raw := range remote.Candidates {
		if !current.remoteSeen[raw] {
			current.remoteSeen[raw] = true
			additions = append(additions, raw)
		}
	}
	agent := current.agent
	shouldConnect := !current.connecting && !current.connected && remote.Ufrag != "" && remote.Password != "" && len(remote.Candidates) > 0
	if shouldConnect {
		current.connecting = true
		current.state = "checking"
	}
	m.mu.Unlock()

	for _, raw := range additions {
		candidate, err := ice.UnmarshalCandidate(raw)
		if err != nil {
			m.setError(peerID, fmt.Errorf("decode remote ICE candidate: %w", err))
			continue
		}
		if err := agent.AddRemoteCandidate(candidate); err != nil {
			m.setError(peerID, fmt.Errorf("add remote ICE candidate: %w", err))
		}
	}
	if shouldConnect {
		go m.connect(current, remote)
	}
}

func (m *Manager) connect(current *session, remote protocol.ICESession) {
	ctx, cancel := context.WithTimeout(m.ctx, 35*time.Second)
	defer cancel()
	var conn *ice.Conn
	var err error
	if current.controlling {
		conn, err = current.agent.Dial(ctx, remote.Ufrag, remote.Password)
	} else {
		conn, err = current.agent.Accept(ctx, remote.Ufrag, remote.Password)
	}
	if err != nil {
		m.mu.Lock()
		if m.sessions[current.peerID] == current {
			current.connecting = false
			current.state = "failed"
			current.lastError = err.Error()
		}
		m.mu.Unlock()
		m.changed()
		return
	}
	m.mu.Lock()
	if m.sessions[current.peerID] != current || m.closed {
		m.mu.Unlock()
		_ = conn.Close()
		return
	}
	current.conn = conn
	current.connected = true
	current.connecting = false
	current.state = "connected"
	current.lastError = ""
	m.mu.Unlock()
	m.changed()
	if m.config.Logf != nil {
		m.config.Logf("ICE path connected: peer=%s controlling=%t", current.peerID, current.controlling)
	}
	m.readLoop(current, conn)
}

func (m *Manager) readLoop(current *session, conn *ice.Conn) {
	buffer := make([]byte, 64<<10)
	for {
		n, err := conn.Read(buffer)
		if err != nil {
			if !errors.Is(err, io.EOF) && m.ctx.Err() == nil {
				m.setError(current.peerID, fmt.Errorf("read ICE path: %w", err))
			}
			return
		}
		if n > 0 && m.config.OnPacket != nil {
			m.config.OnPacket(current.peerID, append([]byte(nil), buffer[:n]...))
		}
	}
}

func (m *Manager) Send(peerID string, datagram []byte) error {
	m.mu.RLock()
	current := m.sessions[peerID]
	if current == nil || !current.connected || current.conn == nil {
		m.mu.RUnlock()
		return errors.New("ICE path is not connected")
	}
	conn := current.conn
	m.mu.RUnlock()
	_, err := conn.Write(datagram)
	return err
}

func (m *Manager) Connected(peerID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	current := m.sessions[peerID]
	return current != nil && current.connected && current.conn != nil
}

func (m *Manager) Endpoint(peerID string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	current := m.sessions[peerID]
	if current == nil || !current.connected || current.remoteCandidate == "" {
		return "", false
	}
	return current.remoteCandidate, true
}

func (m *Manager) Offers() map[string]protocol.ICESession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make(map[string]protocol.ICESession, len(m.sessions))
	for peerID, current := range m.sessions {
		offer := current.offer
		offer.Candidates = append([]string(nil), offer.Candidates...)
		result[peerID] = offer
	}
	return result
}

func (m *Manager) Status() []Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]Status, 0, len(m.sessions))
	for _, current := range m.sessions {
		result = append(result, Status{
			PeerID: current.peerID, State: current.state, LocalCandidate: current.localCandidate,
			RemoteCandidate: current.remoteCandidate, Controlling: current.controlling, Error: current.lastError,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].PeerID < result[j].PeerID })
	return result
}

func (m *Manager) Close() error {
	m.cancel()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	values := make([]*session, 0, len(m.sessions))
	for _, current := range m.sessions {
		values = append(values, current)
	}
	m.sessions = make(map[string]*session)
	m.mu.Unlock()
	var first error
	for _, current := range values {
		if err := current.agent.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (m *Manager) restart(peerID string) {
	m.mu.Lock()
	current := m.sessions[peerID]
	delete(m.sessions, peerID)
	m.mu.Unlock()
	if current != nil {
		_ = current.agent.Close()
	}
	if err := m.ensure(peerID); err != nil {
		m.setError(peerID, err)
	}
}

func (m *Manager) setStateIfCurrent(current *session, state, message string) {
	m.mu.Lock()
	if m.sessions[current.peerID] == current {
		current.state = state
		if message != "" {
			current.lastError = message
		}
	}
	m.mu.Unlock()
	m.changed()
}

func (m *Manager) setError(peerID string, err error) {
	m.mu.Lock()
	if current := m.sessions[peerID]; current != nil {
		current.lastError = err.Error()
	}
	m.mu.Unlock()
	if m.config.Logf != nil {
		m.config.Logf("ICE error: peer=%s error=%v", peerID, err)
	}
	m.changed()
}

func (m *Manager) changed() {
	if m.config.OnChange != nil {
		m.config.OnChange()
	}
}

func parseSTUNURLs(values []string) ([]*pionstun.URI, error) {
	result := make([]*pionstun.URI, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !strings.Contains(value, "://") {
			value = "stun:" + value
		}
		uri, err := pionstun.ParseURI(value)
		if err != nil {
			return nil, fmt.Errorf("parse ICE server %q: %w", value, err)
		}
		result = append(result, uri)
	}
	return result, nil
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func candidateEndpoint(candidate ice.Candidate) string {
	if candidate == nil {
		return ""
	}
	host := strings.TrimPrefix(strings.TrimSuffix(candidate.Address(), "]"), "[")
	return net.JoinHostPort(host, strconv.Itoa(candidate.Port()))
}
