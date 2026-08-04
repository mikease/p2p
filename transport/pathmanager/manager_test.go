package pathmanager

import (
	"net"
	"testing"
	"time"
)

func TestDirectPath(t *testing.T) {
	m := New(time.Minute)
	m.Observe("peer", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1234}, time.Millisecond)
	addr, ok := m.Direct("peer")
	if !ok || addr.Port != 1234 {
		t.Fatalf("unexpected path: %v, %v", addr, ok)
	}
}

func TestExpiredPath(t *testing.T) {
	m := New(-time.Second)
	m.Observe("peer", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1234}, 0)
	if _, ok := m.Direct("peer"); ok {
		t.Fatal("expired path should not be returned")
	}
	removed := m.Prune()
	if len(removed) != 1 || removed[0] != "peer" || len(m.Snapshot()) != 0 {
		t.Fatalf("unexpected prune result: removed=%v snapshot=%v", removed, m.Snapshot())
	}
}

func TestRemoveExcept(t *testing.T) {
	m := New(time.Minute)
	m.Observe("alice", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1001}, 0)
	m.Observe("bob", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1002}, 0)
	removed := m.RemoveExcept(map[string]bool{"bob": true})
	if len(removed) != 1 || removed[0] != "alice" {
		t.Fatalf("unexpected removed peers: %v", removed)
	}
	if _, ok := m.Direct("bob"); !ok {
		t.Fatal("live peer path was removed")
	}
}

func TestClearForcesPathRediscovery(t *testing.T) {
	m := New(time.Minute)
	m.Observe("bob", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1002}, 0)
	m.Observe("alice", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1001}, 0)
	removed := m.Clear()
	if len(removed) != 2 || removed[0] != "alice" || removed[1] != "bob" || len(m.Snapshot()) != 0 {
		t.Fatalf("clear removed=%v snapshot=%v", removed, m.Snapshot())
	}
}

func TestMultiplePathsPreferIPv6AndKeepHysteresis(t *testing.T) {
	m := New(time.Minute)
	now := time.Now()
	m.now = func() time.Time { return now }
	v4 := &net.UDPAddr{IP: net.ParseIP("198.51.100.1"), Port: 1001}
	v6 := &net.UDPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1001}
	m.ObserveCandidate("peer", v4, "srflx", 20*time.Millisecond)
	m.ObserveCandidate("peer", v6, "host", 25*time.Millisecond)
	selected, ok := m.Direct("peer")
	if !ok || selected.IP.To4() != nil {
		t.Fatalf("expected IPv6 path, got %v", selected)
	}
	// A tiny v4 improvement must not flap the nominated route.
	m.ObserveCandidate("peer", v4, "srflx", 10*time.Millisecond)
	selected, _ = m.Direct("peer")
	if selected.IP.To4() != nil {
		t.Fatalf("small score change caused a route flap: %v", selected)
	}
}

func TestProbeAckRequiresSameAddressAndMeasuresRTT(t *testing.T) {
	m := New(time.Minute)
	now := time.Now()
	m.now = func() time.Time { return now }
	addr := &net.UDPAddr{IP: net.ParseIP("203.0.113.1"), Port: 2000}
	token := m.BeginProbe("peer", addr, "mapped")
	if token == "" {
		t.Fatal("empty probe token")
	}
	now = now.Add(30 * time.Millisecond)
	wrong := &net.UDPAddr{IP: net.ParseIP("203.0.113.2"), Port: 2000}
	if _, ok := m.Acknowledge("peer", wrong, token); ok {
		t.Fatal("wrong address acknowledged the probe")
	}
	path, ok := m.Acknowledge("peer", addr, token)
	if !ok || path.RTT != 30*time.Millisecond || path.ProbesAcked != 1 {
		t.Fatalf("unexpected acknowledged path: %+v ok=%v", path, ok)
	}
}

func TestPruneKeepsPeerWhileAlternatePathIsHealthy(t *testing.T) {
	m := New(10 * time.Second)
	now := time.Now()
	m.now = func() time.Time { return now }
	old := &net.UDPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1}
	fresh := &net.UDPAddr{IP: net.ParseIP("192.0.2.2"), Port: 2}
	m.Observe("peer", old, 0)
	now = now.Add(8 * time.Second)
	m.Observe("peer", fresh, 0)
	now = now.Add(3 * time.Second)
	if removed := m.Prune(); len(removed) != 0 {
		t.Fatalf("peer removed with a healthy alternate path: %v", removed)
	}
	if got := len(m.AllSnapshot()["peer"]); got != 1 {
		t.Fatalf("expected one retained path, got %d", got)
	}
}
