package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"virtual-lan/internal/networkservice"
)

const defaultNetworkServiceURL = "http://127.0.0.1:47821"

var networkServiceInstalledCheck = networkServiceInstalled

type networkServiceClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func (d *Desktop) configuredNetworkService() *networkServiceClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.networkService == nil {
		d.networkService = discoverNetworkService(d.configDir)
	}
	return d.networkService
}

func (d *Desktop) restoreManagedNetwork() {
	service := d.networkService
	if service == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	state, err := service.State(ctx)
	if err != nil || !state.Running {
		return
	}
	d.networkManaged = true
	d.networkGeneration++
	generation := d.networkGeneration
	d.ticketFile = filepath.Join(d.configDir, "room-ticket.txt")
	d.statusFile = filepath.Join(d.configDir, "network-status.json")
	d.network = NetworkState{
		Status: state.Status, RoomID: state.RoomID, VirtualIP: state.VirtualIP,
		DirectPeers: state.DirectPeers, DirectEndpoints: copyStringMap(state.DirectEndpoints), RelayAvailable: state.RelayAvailable,
		StartedAt: state.StartedAt, LastError: state.LastError,
		Logs: append([]string(nil), state.Logs...),
	}
	go d.monitorManagedNetwork(generation, service)
}

func discoverNetworkService(configDir string) *networkServiceClient {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("VIRTUAL_LAN_NETWORK_SERVICE_URL")), "/")
	if baseURL == "" {
		baseURL = defaultNetworkServiceURL
	}
	parsed, err := url.ParseRequestURI(baseURL)
	if err != nil || parsed.Scheme != "http" || parsed.Path != "" || parsed.RawQuery != "" {
		return nil
	}
	host := net.ParseIP(parsed.Hostname())
	if host == nil || !host.IsLoopback() {
		return nil
	}
	tokenPath := strings.TrimSpace(os.Getenv("VIRTUAL_LAN_NETWORK_SERVICE_TOKEN_FILE"))
	if tokenPath == "" {
		tokenPath = filepath.Join(configDir, "network-service.token")
	}
	encoded, err := os.ReadFile(tokenPath)
	if err != nil {
		return nil
	}
	token := strings.TrimSpace(string(encoded))
	if len(token) < 32 || strings.ContainsAny(token, "\x00\r\n") {
		return nil
	}
	return &networkServiceClient{baseURL: baseURL, token: token, http: &http.Client{Timeout: 3 * time.Second}}
}

func (client *networkServiceClient) Available(ctx context.Context) bool {
	if client == nil {
		return false
	}
	var response map[string]any
	return client.call(ctx, http.MethodGet, "/healthz", nil, &response) == nil && response["status"] == "ok"
}

func (client *networkServiceClient) Start(ctx context.Context, request networkservice.StartRequest) (networkservice.State, error) {
	var state networkservice.State
	err := client.call(ctx, http.MethodPost, "/v1/start", request, &state)
	return state, err
}

func (client *networkServiceClient) Stop(ctx context.Context) error {
	return client.call(ctx, http.MethodPost, "/v1/stop", map[string]bool{}, nil)
}

func (client *networkServiceClient) State(ctx context.Context) (networkservice.State, error) {
	var state networkservice.State
	err := client.call(ctx, http.MethodGet, "/v1/status", nil, &state)
	return state, err
}

func (client *networkServiceClient) call(ctx context.Context, method, path string, input, output any) error {
	if client == nil {
		return errors.New("Windows network service is not configured")
	}
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.baseURL+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+client.token)
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	encoded, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(encoded, &envelope)
		if envelope.Error == "" {
			envelope.Error = strings.TrimSpace(string(encoded))
		}
		return fmt.Errorf("Windows network service returned %s: %s", response.Status, envelope.Error)
	}
	if output != nil && len(encoded) > 0 {
		return json.Unmarshal(encoded, output)
	}
	return nil
}
