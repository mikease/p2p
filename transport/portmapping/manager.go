// Package portmapping discovers and maintains optional router port mappings.
// Failure to obtain a mapping is deliberately non-fatal: STUN, direct IPv6
// and relay transports remain available when the router has no mapping service.
package portmapping

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"tailscale.com/net/netmon"
	"tailscale.com/net/portmapper"
	"tailscale.com/types/logger"
	"tailscale.com/util/eventbus"
)

const (
	defaultRefreshInterval = 15 * time.Second
	defaultProbeInterval   = 5 * time.Minute
)

// Protocols reports the mapping protocols advertised by the current gateway.
type Protocols struct {
	UPnP   bool `json:"upnp"`
	NATPMP bool `json:"nat_pmp"`
	PCP    bool `json:"pcp"`
}

func (p Protocols) Any() bool { return p.UPnP || p.NATPMP || p.PCP }

// Status is a concurrency-safe snapshot suitable for diagnostics.
type Status struct {
	Enabled   bool           `json:"enabled"`
	Protocols Protocols      `json:"protocols"`
	Method    string         `json:"method,omitempty"`
	External  netip.AddrPort `json:"external,omitempty"`
	GoodUntil time.Time      `json:"good_until,omitempty"`
	LastProbe time.Time      `json:"last_probe,omitempty"`
	LastError string         `json:"last_error,omitempty"`
	LocalPort uint16         `json:"local_port"`
}

func (s Status) Active(now time.Time) bool {
	return s.Enabled && s.External.IsValid() && s.External.Port() != 0 && s.GoodUntil.After(now)
}

type mappingEvent struct {
	External  netip.AddrPort
	Method    string
	GoodUntil time.Time
}

type backend interface {
	Probe(context.Context) (Protocols, error)
	StartCreating() (netip.AddrPort, bool)
	Events() <-chan mappingEvent
	Done() <-chan struct{}
	Close() error
}

// Manager probes, creates and renews a UDP mapping for one already-bound port.
type Manager struct {
	mu           sync.RWMutex
	status       Status
	backend      backend
	refreshEvery time.Duration
	probeEvery   time.Duration
	now          func() time.Time
	closeOnce    sync.Once
}

// New creates a production manager backed by UPnP, NAT-PMP and PCP discovery.
func New(localPort uint16, logf func(string, ...any)) (*Manager, error) {
	if localPort == 0 {
		return nil, fmt.Errorf("local UDP port must be non-zero")
	}
	b, err := newTailscaleBackend(localPort, logf)
	if err != nil {
		return nil, err
	}
	return newManager(localPort, b), nil
}

func newManager(localPort uint16, b backend) *Manager {
	return &Manager{
		status: Status{Enabled: true, LocalPort: localPort}, backend: b,
		refreshEvery: defaultRefreshInterval, probeEvery: defaultProbeInterval,
		now: time.Now,
	}
}

// Run blocks until ctx is cancelled. onChange is called only after a material
// status change and must return quickly.
func (m *Manager) Run(ctx context.Context, onChange func(Status)) {
	defer m.Close()
	m.probe(ctx, onChange)
	m.refresh(onChange)
	refreshTicker := time.NewTicker(m.refreshEvery)
	probeTicker := time.NewTicker(m.probeEvery)
	defer refreshTicker.Stop()
	defer probeTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.backend.Done():
			m.setError("port mapping event service stopped", onChange)
			return
		case event := <-m.backend.Events():
			m.applyMapping(event, onChange)
		case <-refreshTicker.C:
			m.refresh(onChange)
		case <-probeTicker.C:
			m.probe(ctx, onChange)
		}
	}
}

func (m *Manager) Snapshot() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *Manager) probe(parent context.Context, onChange func(Status)) {
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	protocols, err := m.backend.Probe(ctx)
	next := m.Snapshot()
	next.LastProbe = m.now().UTC()
	if err != nil {
		next.LastError = err.Error()
	} else {
		next.Protocols = protocols
		next.LastError = ""
	}
	m.update(next, onChange)
}

func (m *Manager) refresh(onChange func(Status)) {
	if external, ok := m.backend.StartCreating(); ok && external.IsValid() {
		next := m.Snapshot()
		next.External = external
		m.update(next, onChange)
	}
	now := m.now()
	next := m.Snapshot()
	if next.External.IsValid() && !next.GoodUntil.IsZero() && !next.GoodUntil.After(now) {
		next.External = netip.AddrPort{}
		next.Method = ""
		next.GoodUntil = time.Time{}
		m.update(next, onChange)
	}
}

func (m *Manager) applyMapping(event mappingEvent, onChange func(Status)) {
	next := m.Snapshot()
	if !event.External.IsValid() || event.External.Port() == 0 || !event.GoodUntil.After(m.now()) {
		next.External = netip.AddrPort{}
		next.Method = ""
		next.GoodUntil = time.Time{}
	} else {
		next.External = event.External
		next.Method = event.Method
		next.GoodUntil = event.GoodUntil.UTC()
		next.LastError = ""
	}
	m.update(next, onChange)
}

func (m *Manager) setError(message string, onChange func(Status)) {
	next := m.Snapshot()
	next.LastError = message
	m.update(next, onChange)
}

func (m *Manager) update(next Status, onChange func(Status)) {
	m.mu.Lock()
	previous := m.status
	m.status = next
	m.mu.Unlock()
	if previous != next && onChange != nil {
		onChange(next)
	}
}

func (m *Manager) Close() error {
	var err error
	m.closeOnce.Do(func() { err = m.backend.Close() })
	return err
}

type tailscaleBackend struct {
	mapper *portmapper.Client
	mon    *netmon.Monitor
	bus    *eventbus.Bus
	sub    *eventbus.Subscriber[portmapper.Mapping]
	events chan mappingEvent
	done   chan struct{}
	once   sync.Once
}

func newTailscaleBackend(localPort uint16, logf func(string, ...any)) (*tailscaleBackend, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	bus := eventbus.New()
	mon, err := netmon.New(bus, logger.Logf(logf))
	if err != nil {
		bus.Close()
		return nil, fmt.Errorf("start network monitor: %w", err)
	}
	mon.Start()
	client := bus.Client("virtual-lan-portmapping")
	sub := eventbus.Subscribe[portmapper.Mapping](client)
	mapper := portmapper.NewClient(portmapper.Config{EventBus: bus, NetMon: mon, Logf: logger.Logf(logf)})
	mapper.SetLocalPort(localPort)
	b := &tailscaleBackend{mapper: mapper, mon: mon, bus: bus, sub: sub, events: make(chan mappingEvent), done: make(chan struct{})}
	go b.forward()
	return b, nil
}

func (b *tailscaleBackend) forward() {
	defer close(b.done)
	for {
		select {
		case event := <-b.sub.Events():
			mapped := mappingEvent{External: event.External, Method: event.Type, GoodUntil: event.GoodUntil}
			select {
			case b.events <- mapped:
			case <-b.sub.Done():
				return
			}
		case <-b.sub.Done():
			return
		}
	}
}

func (b *tailscaleBackend) Probe(ctx context.Context) (Protocols, error) {
	result, err := b.mapper.Probe(ctx)
	return Protocols{UPnP: result.UPnP, NATPMP: result.PMP, PCP: result.PCP}, err
}

func (b *tailscaleBackend) StartCreating() (netip.AddrPort, bool) {
	return b.mapper.GetCachedMappingOrStartCreatingOne()
}

func (b *tailscaleBackend) Events() <-chan mappingEvent { return b.events }
func (b *tailscaleBackend) Done() <-chan struct{}       { return b.done }

func (b *tailscaleBackend) Close() error {
	var first error
	b.once.Do(func() {
		if err := b.mapper.Close(); err != nil {
			first = err
		}
		b.sub.Close()
		if err := b.mon.Close(); err != nil && first == nil {
			first = err
		}
		b.bus.Close()
	})
	return first
}
