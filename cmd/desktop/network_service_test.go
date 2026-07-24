package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"virtual-lan/internal/networkservice"
)

func TestNetworkServiceClientAuthenticatesAndDecodesState(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+token {
			t.Fatalf("missing service authorization: %q", request.Header.Get("Authorization"))
		}
		switch request.URL.Path {
		case "/healthz":
			writeLocalJSON(response, http.StatusOK, map[string]string{"status": "ok"})
		case "/v1/status":
			writeLocalJSON(response, http.StatusOK, networkservice.State{Running: true, Status: "connected", RoomID: "room-1"})
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	client := &networkServiceClient{baseURL: server.URL, token: token, http: server.Client()}
	if !client.Available(context.Background()) {
		t.Fatal("healthy authenticated service was not available")
	}
	state, err := client.State(context.Background())
	if err != nil || !state.Running || state.RoomID != "room-1" {
		t.Fatalf("state=%#v err=%v", state, err)
	}
}

func TestDiscoverNetworkServiceRejectsMissingOrShortToken(t *testing.T) {
	directory := t.TempDir()
	if client := discoverNetworkService(directory); client != nil {
		t.Fatal("service was discovered without a token")
	}
	if err := os.WriteFile(filepath.Join(directory, "network-service.token"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if client := discoverNetworkService(directory); client != nil {
		t.Fatal("service was discovered with an invalid token")
	}
}
