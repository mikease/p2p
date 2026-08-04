package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGatewayCallProxiesLocalJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/rooms" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"room-1"}`))
	}))
	defer server.Close()

	gateway := NewGateway()
	gateway.baseURL = server.URL
	gateway.ready = true
	result, err := gateway.Call(http.MethodPost, "/api/rooms", `{"name":"test"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "room-1") {
		t.Fatalf("unexpected response: %s", result)
	}
}

func TestGatewayCallReturnsDesktopErrorMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"用户名或密码错误"}`))
	}))
	defer server.Close()

	gateway := NewGateway()
	gateway.baseURL, gateway.ready = server.URL, true
	_, err := gateway.Call(http.MethodPost, "/api/setup", `{}`)
	if err == nil || err.Error() != "用户名或密码错误" {
		t.Fatalf("unexpected gateway error: %v", err)
	}
}

func TestGatewayRejectsNonAPIAndUnsafeMethods(t *testing.T) {
	gateway := NewGateway()
	gateway.ready = true
	gateway.baseURL = "http://127.0.0.1:1"
	for _, test := range []struct{ method, path string }{{http.MethodDelete, "/api/rooms"}, {http.MethodGet, "/debug"}, {http.MethodGet, "/api/../secret"}} {
		if _, err := gateway.Call(test.method, test.path, ""); err == nil {
			t.Fatalf("expected rejection for %s %s", test.method, test.path)
		}
	}
}

func TestGatewayStopDisconnectsManagedNetwork(t *testing.T) {
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stopped":true}`))
	}))
	defer server.Close()

	gateway := NewGateway()
	gateway.baseURL = server.URL
	gateway.Stop()
	if got := <-requests; got != "POST /api/network/disconnect" {
		t.Fatalf("quit used %q; expected an explicit network disconnect", got)
	}
}

func TestWaitContextStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitContext(ctx, 0) {
		t.Fatal("cancelled context must stop wait")
	}
}

func TestTypedServicesUseExpectedEndpoints(t *testing.T) {
	seen := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.RequestURI()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	gateway := NewGateway()
	gateway.baseURL, gateway.ready = server.URL, true
	rooms := &RoomService{gateway: gateway}
	if _, err := rooms.Messages("room one", 7); err != nil {
		t.Fatal(err)
	}
	tunnel := &TunnelService{gateway: gateway}
	if _, err := tunnel.Connect(`{"room_id":"room one"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := tunnel.Repair(); err != nil {
		t.Fatal(err)
	}
	settings := &SettingsService{gateway: gateway}
	if _, err := settings.CheckCoordinator("http://127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "GET /api/rooms/messages?room_id=room+one&since=7" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
	if got := <-seen; got != "POST /api/network/connect" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
	if got := <-seen; got != "POST /api/network/repair" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
	if got := <-seen; got != "GET /api/coordinator/check?url=http%3A%2F%2F127.0.0.1%3A8080" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
}
