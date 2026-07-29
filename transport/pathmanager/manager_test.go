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
