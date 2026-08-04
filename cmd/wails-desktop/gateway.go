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
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/net/websocket"
)

type Gateway struct {
	mu       sync.RWMutex
	baseURL  string
	client   *http.Client
	command  *exec.Cmd
	cancel   context.CancelFunc
	ready    bool
	stopOnce sync.Once
}

func NewGateway() *Gateway {
	return &Gateway{client: &http.Client{Timeout: 12 * time.Second}}
}

func (g *Gateway) Ready() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.ready
}

func (g *Gateway) Start(parent context.Context) error {
	servicePath, err := resolveServiceBinary()
	if err != nil {
		return err
	}
	address, err := availableLoopbackAddress()
	if err != nil {
		return fmt.Errorf("allocate desktop service address: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	command := exec.CommandContext(ctx, servicePath, "-listen", address, "-no-browser", "-no-elevate", "-parent-pid", strconv.Itoa(os.Getpid()))
	configureSidecar(command)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		cancel()
		return fmt.Errorf("start Go desktop service: %w", err)
	}

	g.mu.Lock()
	g.baseURL = "http://" + address
	g.command = command
	g.cancel = cancel
	g.mu.Unlock()

	if err := g.waitUntilReady(ctx); err != nil {
		g.Stop()
		return err
	}
	g.mu.Lock()
	g.ready = true
	g.mu.Unlock()
	go g.forwardEvents(ctx)
	return nil
}

func (g *Gateway) Stop() {
	g.stopOnce.Do(func() {
		g.mu.RLock()
		command, cancel, baseURL := g.command, g.cancel, g.baseURL
		g.mu.RUnlock()
		if baseURL != "" {
			// A tray/menu quit is an explicit application exit. Stop the managed
			// network as well so client.exe and the virtual adapter are not left
			// behind after the window and sidecar disappear.
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 8*time.Second)
			request, _ := http.NewRequestWithContext(shutdownCtx, http.MethodPost, baseURL+"/api/network/disconnect", strings.NewReader("{}"))
			request.Header.Set("Content-Type", "application/json")
			response, err := g.client.Do(request)
			shutdownCancel()
			if err == nil {
				_ = response.Body.Close()
			}
		}
		if cancel != nil {
			cancel()
		}
		if command != nil && command.Process != nil {
			_ = command.Process.Kill()
			_, _ = command.Process.Wait()
		}
	})
}

func (g *Gateway) Call(method, path, body string) (string, error) {
	return g.callWithClient(g.client, method, path, body)
}

func (g *Gateway) CallWithTimeout(method, path, body string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		return "", errors.New("invalid local service timeout")
	}
	return g.callWithClient(&http.Client{Timeout: timeout}, method, path, body)
}

func (g *Gateway) callWithClient(client *http.Client, method, path, body string) (string, error) {
	if !allowedMethod(method) || !strings.HasPrefix(path, "/api/") || strings.Contains(path, "..") {
		return "", errors.New("invalid local service request")
	}
	g.mu.RLock()
	baseURL, ready := g.baseURL, g.ready
	g.mu.RUnlock()
	if !ready {
		return "", errors.New("Go desktop service is not ready")
	}
	request, err := http.NewRequest(strings.ToUpper(method), baseURL+path, bytes.NewBufferString(body))
	if err != nil {
		return "", err
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("call Go desktop service: %w", err)
	}
	defer response.Body.Close()
	encoded, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(encoded, &envelope) == nil && strings.TrimSpace(envelope.Error) != "" {
			return "", errors.New(strings.TrimSpace(envelope.Error))
		}
		return "", fmt.Errorf("desktop service returned %d: %s", response.StatusCode, strings.TrimSpace(string(encoded)))
	}
	return string(encoded), nil
}

func (g *Gateway) waitUntilReady(ctx context.Context) error {
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("Go desktop service did not become ready")
		case <-ticker.C:
			g.mu.RLock()
			baseURL := g.baseURL
			g.mu.RUnlock()
			response, err := g.client.Get(baseURL + "/api/preflight")
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
	}
}

func (g *Gateway) forwardEvents(ctx context.Context) {
	for ctx.Err() == nil {
		g.mu.RLock()
		baseURL := g.baseURL
		g.mu.RUnlock()
		parsed, err := url.Parse(baseURL)
		if err != nil {
			return
		}
		wsURL := "ws://" + parsed.Host + "/api/events"
		connection, err := websocket.Dial(wsURL, "", baseURL)
		if err != nil {
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		for ctx.Err() == nil {
			var message string
			if err := websocket.Message.Receive(connection, &message); err != nil {
				break
			}
			wailsruntime.EventsEmit(ctx, "backend:event", message)
		}
		_ = connection.Close()
		if !waitContext(ctx, time.Second) {
			return
		}
	}
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	default:
	}

	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func allowedMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodPost:
		return true
	default:
		return false
	}
}

func availableLoopbackAddress() (string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", err
	}
	return address, nil
}

func resolveServiceBinary() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("VIRTUAL_LAN_DESKTOP_SERVICE")); configured != "" {
		if absolute, err := filepath.Abs(configured); err == nil {
			if info, statErr := os.Stat(absolute); statErr == nil && !info.IsDir() {
				return absolute, nil
			}
		}
	}
	name := "desktop-service"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if executable, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(executable), name)
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	workingDirectory, _ := os.Getwd()
	for directory := workingDirectory; directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
		candidates := []string{
			filepath.Join(directory, "bin", "release", "virtual-lan-windows-amd64", "desktop.exe"),
			filepath.Join(directory, "bin", "desktop-console.exe"),
			filepath.Join(directory, "bin", "desktop.exe"),
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
		}
	}
	return "", errors.New("找不到 desktop-service.exe，请先运行 Windows 发布构建")
}
