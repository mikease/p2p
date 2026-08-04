// Package relaypath models relay endpoints and selects a healthy path using
// measured round-trip time, jitter and probe loss. It is transport agnostic:
// UDP, QUIC datagrams and WebSocket relays share the same scoring policy.
package relaypath

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Transport string

const (
	TransportUDP  Transport = "udp"
	TransportQUIC Transport = "quic"
	TransportWSS  Transport = "wss"
)

const (
	defaultHealthyTTL = 12 * time.Second
	ewmaAlpha         = 0.25
	selectionMargin   = 10.0
	selectionRatio    = 0.15
)

type Endpoint struct {
	ID        string
	Region    string
	Transport Transport
	Address   string
	Priority  int
}

type Snapshot struct {
	Endpoint
	Available bool
	RTT       time.Duration
	Jitter    time.Duration
	Loss      float64
	Score     float64
	LastAck   time.Time
}

type endpointState struct {
	endpoint  Endpoint
	lastProbe time.Time
	lastAck   time.Time
	rtt       float64
	jitter    float64
	sent      uint64
	acked     uint64
}

type Manager struct {
	mu         sync.RWMutex
	states     map[string]*endpointState
	healthyTTL time.Duration
	selectedID string
}

func New(endpoints []Endpoint, healthyTTL time.Duration) *Manager {
	if healthyTTL <= 0 {
		healthyTTL = defaultHealthyTTL
	}
	m := &Manager{states: make(map[string]*endpointState, len(endpoints)), healthyTTL: healthyTTL}
	for _, endpoint := range endpoints {
		m.states[endpoint.ID] = &endpointState{endpoint: endpoint}
	}
	return m
}

func (m *Manager) Probe(id string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state := m.states[id]; state != nil {
		state.lastProbe = now
		state.sent++
	}
}

func (m *Manager) Ack(id string, now time.Time) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.states[id]
	if state == nil {
		return 0, false
	}
	state.lastAck = now
	state.acked++
	if state.lastProbe.IsZero() || now.Before(state.lastProbe) {
		return 0, true
	}
	sample := now.Sub(state.lastProbe)
	sampleNanos := float64(sample)
	if state.rtt == 0 {
		state.rtt = sampleNanos
	} else {
		delta := math.Abs(sampleNanos - state.rtt)
		if state.jitter == 0 {
			state.jitter = delta
		} else {
			state.jitter = ewmaAlpha*delta + (1-ewmaAlpha)*state.jitter
		}
		state.rtt = ewmaAlpha*sampleNanos + (1-ewmaAlpha)*state.rtt
	}
	return sample, true
}

func (m *Manager) Best(now time.Time, transports ...Transport) (Endpoint, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	allowed := make(map[Transport]bool, len(transports))
	for _, transport := range transports {
		allowed[transport] = true
	}
	snapshots := m.snapshotLocked(now)
	var best *Snapshot
	for _, snapshot := range snapshots {
		if snapshot.Available && (len(allowed) == 0 || allowed[snapshot.Transport]) {
			candidate := snapshot
			best = &candidate
			break
		}
	}
	if best == nil {
		if len(allowed) == 0 {
			m.selectedID = ""
		}
		return Endpoint{}, false
	}
	if len(allowed) == 0 && m.selectedID != "" && m.selectedID != best.ID {
		for _, snapshot := range snapshots {
			if snapshot.ID != m.selectedID || !snapshot.Available {
				continue
			}
			margin := math.Max(selectionMargin, best.Score*selectionRatio)
			if snapshot.Score <= best.Score+margin {
				current := snapshot
				best = &current
			}
			break
		}
	}
	if len(allowed) == 0 {
		m.selectedID = best.ID
	}
	return best.Endpoint, true
}

func (m *Manager) Snapshot(now time.Time) []Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked(now)
}

func (m *Manager) snapshotLocked(now time.Time) []Snapshot {
	result := make([]Snapshot, 0, len(m.states))
	for _, state := range m.states {
		loss := 0.0
		if state.sent > 0 {
			loss = 1 - float64(state.acked)/float64(state.sent)
			if loss < 0 {
				loss = 0
			}
		}
		available := !state.lastAck.IsZero() && now.Sub(state.lastAck) <= m.healthyTTL
		rtt := time.Duration(state.rtt)
		jitter := time.Duration(state.jitter)
		result = append(result, Snapshot{
			Endpoint: state.endpoint, Available: available, RTT: rtt, Jitter: jitter,
			Loss: loss, Score: score(state.endpoint, available, rtt, jitter, loss), LastAck: state.lastAck,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Score == result[j].Score {
			return result[i].ID < result[j].ID
		}
		return result[i].Score < result[j].Score
	})
	return result
}

func score(endpoint Endpoint, available bool, rtt, jitter time.Duration, loss float64) float64 {
	if !available {
		return math.Inf(1)
	}
	transportPenalty := 0.0
	switch endpoint.Transport {
	case TransportQUIC:
		transportPenalty = 5
	case TransportWSS:
		transportPenalty = 35
	}
	return float64(rtt)/float64(time.Millisecond) +
		2*float64(jitter)/float64(time.Millisecond) +
		loss*500 + transportPenalty + float64(endpoint.Priority)
}

// Parse accepts the old comma-separated host:port / wss:// form and the new
// explicit udp:// / quic:// form. Optional region, id and priority query
// parameters make one configuration portable across multiple deployments.
func Parse(value string) ([]Endpoint, error) {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})
	result := make([]Endpoint, 0, len(parts))
	seen := make(map[string]bool)
	for index, raw := range parts {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		endpoint, err := parseEndpoint(raw, index)
		if err != nil {
			return nil, err
		}
		key := string(endpoint.Transport) + "|" + strings.ToLower(endpoint.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, endpoint)
	}
	return result, nil
}

func parseEndpoint(raw string, index int) (Endpoint, error) {
	if !strings.Contains(raw, "://") {
		if _, _, err := net.SplitHostPort(raw); err != nil {
			return Endpoint{}, fmt.Errorf("invalid UDP relay %q: %w", raw, err)
		}
		return Endpoint{ID: fmt.Sprintf("udp-%d", index+1), Transport: TransportUDP, Address: raw}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return Endpoint{}, fmt.Errorf("invalid relay URL %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	transport := Transport(scheme)
	if scheme == "ws" {
		if !isLoopbackHost(u.Hostname()) {
			return Endpoint{}, fmt.Errorf("insecure WebSocket relay %q is allowed only on loopback", raw)
		}
		transport = TransportWSS
	}
	switch transport {
	case TransportUDP, TransportQUIC:
		if _, _, err := net.SplitHostPort(u.Host); err != nil {
			return Endpoint{}, fmt.Errorf("invalid %s relay %q: %w", transport, raw, err)
		}
	case TransportWSS:
		if u.Path == "" || u.Path == "/" {
			return Endpoint{}, fmt.Errorf("WSS relay %q requires a path", raw)
		}
	default:
		return Endpoint{}, fmt.Errorf("unsupported relay transport %q", u.Scheme)
	}
	priority := 0
	if value := u.Query().Get("priority"); value != "" {
		priority, err = strconv.Atoi(value)
		if err != nil || priority < -1000 || priority > 1000 {
			return Endpoint{}, fmt.Errorf("invalid relay priority %q", value)
		}
	}
	id := strings.TrimSpace(u.Query().Get("id"))
	if id == "" {
		id = fmt.Sprintf("%s-%d", transport, index+1)
	}
	if len(id) > 64 {
		return Endpoint{}, errors.New("relay ID is too long")
	}
	region := strings.TrimSpace(u.Query().Get("region"))
	u.RawQuery = ""
	address := u.String()
	if transport == TransportUDP || transport == TransportQUIC {
		address = u.Host
	}
	return Endpoint{ID: id, Region: region, Transport: transport, Address: address, Priority: priority}, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}
