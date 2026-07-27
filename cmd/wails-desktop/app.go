package main

import (
	"context"
	"sync"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const appVersion = "1.0.6"

// App owns the Wails lifecycle and the typed service bindings exposed to Vue.
// The existing Go desktop service remains the source of truth during the UI
// migration, so network behaviour does not change while the window is replaced.
type App struct {
	gateway   *Gateway
	settings  *SettingsService
	rooms     *RoomService
	peers     *PeerService
	discovery *DiscoveryService
	tunnel    *TunnelService
	files     *FileTransferService
	voice     *VoiceService

	mu         sync.RWMutex
	ctx        context.Context
	startupErr string
}

func NewApp() *App {
	return newApp()
}

func newApp() *App {
	gateway := NewGateway()
	return &App{
		gateway:   gateway,
		settings:  &SettingsService{gateway: gateway},
		rooms:     &RoomService{gateway: gateway},
		peers:     &PeerService{gateway: gateway},
		discovery: &DiscoveryService{gateway: gateway},
		tunnel:    &TunnelService{gateway: gateway},
		files:     &FileTransferService{gateway: gateway},
		voice:     &VoiceService{gateway: gateway},
	}
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
	startTray(ctx, a.Exit)
	if err := a.gateway.Start(ctx); err != nil {
		a.mu.Lock()
		a.startupErr = err.Error()
		a.mu.Unlock()
	}
}

func (a *App) shutdown(context.Context) {
	a.gateway.Stop()
	stopTray()
}

func (a *App) Services() []interface{} {
	return []interface{}{a, a.settings, a.rooms, a.peers, a.discovery, a.tunnel, a.files, a.voice}
}

type AppStatus struct {
	Ready   bool   `json:"ready"`
	Error   string `json:"error,omitempty"`
	Version string `json:"version"`
}

func (a *App) Status() AppStatus {
	a.mu.RLock()
	startupErr := a.startupErr
	a.mu.RUnlock()
	return AppStatus{Ready: startupErr == "" && a.gateway.Ready(), Error: startupErr, Version: appVersion}
}

func (a *App) beforeClose(context.Context) bool { return false }

// Exit always closes the application. Gateway shutdown synchronously requests
// network disconnection before terminating the desktop sidecar.
func (a *App) Exit() {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx != nil {
		wailsruntime.Quit(ctx)
	}
}

func (a *App) Show() {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		return
	}
	wailsruntime.WindowShow(ctx)
	wailsruntime.WindowUnminimise(ctx)
}
