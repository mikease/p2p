package portmapping

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu        sync.Mutex
	protocols Protocols
	probeErr  error
	cached    netip.AddrPort
	events    chan mappingEvent
	done      chan struct{}
	closed    bool
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{events: make(chan mappingEvent, 2), done: make(chan struct{})}
}

func (f *fakeBackend) Probe(context.Context) (Protocols, error) { return f.protocols, f.probeErr }
func (f *fakeBackend) StartCreating() (netip.AddrPort, bool)    { return f.cached, f.cached.IsValid() }
func (f *fakeBackend) Events() <-chan mappingEvent              { return f.events }
func (f *fakeBackend) Done() <-chan struct{}                    { return f.done }
func (f *fakeBackend) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func TestManagerPublishesMappingAndCloses(t *testing.T) {
	b := newFakeBackend()
	b.protocols = Protocols{UPnP: true, NATPMP: true, PCP: true}
	m := newManager(42000, b)
	m.refreshEvery = time.Hour
	m.probeEvery = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	changes := make(chan Status, 4)
	go m.Run(ctx, func(status Status) { changes <- status })

	deadline := time.Now().Add(time.Second)
	for !m.Snapshot().Protocols.Any() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	goodUntil := time.Now().Add(time.Hour)
	b.events <- mappingEvent{External: netip.MustParseAddrPort("203.0.113.7:42000"), Method: "pcp", GoodUntil: goodUntil}
	for !m.Snapshot().Active(time.Now()) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	status := m.Snapshot()
	if status.Method != "pcp" || status.External.String() != "203.0.113.7:42000" || !status.Protocols.PCP {
		t.Fatalf("unexpected status: %+v", status)
	}
	cancel()
	deadline = time.Now().Add(time.Second)
	for {
		b.mu.Lock()
		closed := b.closed
		b.mu.Unlock()
		if closed || time.Now().After(deadline) {
			if !closed {
				t.Fatal("backend was not closed")
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
}

func TestProbeFailureIsNonFatal(t *testing.T) {
	b := newFakeBackend()
	b.probeErr = errors.New("gateway unavailable")
	m := newManager(1234, b)
	m.probeEvery = time.Hour
	m.refreshEvery = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx, nil)
	deadline := time.Now().Add(time.Second)
	for m.Snapshot().LastError == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := m.Snapshot(); got.LastError != "gateway unavailable" || got.LocalPort != 1234 {
		t.Fatalf("unexpected status: %+v", got)
	}
	cancel()
}

func TestExpiredEventDoesNotBecomeActive(t *testing.T) {
	b := newFakeBackend()
	m := newManager(1234, b)
	now := time.Now()
	m.now = func() time.Time { return now }
	m.applyMapping(mappingEvent{External: netip.MustParseAddrPort("203.0.113.1:1234"), Method: "upnp", GoodUntil: now.Add(-time.Second)}, nil)
	if got := m.Snapshot(); got.Active(now) || got.External.IsValid() {
		t.Fatalf("expired mapping remained active: %+v", got)
	}
}
