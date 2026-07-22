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

func TestWaitContextStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitContext(ctx, 0) {
		t.Fatal("cancelled context must stop wait")
	}
}

func TestTypedServicesUseExpectedEndpoints(t *testing.T) {
	seen := make(chan string, 3)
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
	if got := <-seen; got != "GET /api/coordinator/check?url=http%3A%2F%2F127.0.0.1%3A8080" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
}
