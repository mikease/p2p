package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	appVersion              = "1.1.2"
	closeBehaviorBackground = "background"
	closeBehaviorExit       = "exit"
)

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

	mu            sync.RWMutex
	ctx           context.Context
	startupErr    string
	settingsPath  string
	closeBehavior string
	allowQuit     bool
}

func NewApp() *App {
	return newApp(defaultUISettingsPath())
}

func newApp(settingsPath string) *App {
	gateway := NewGateway()
	app := &App{
		gateway:       gateway,
		settings:      &SettingsService{gateway: gateway},
		rooms:         &RoomService{gateway: gateway},
		peers:         &PeerService{gateway: gateway},
		discovery:     &DiscoveryService{gateway: gateway},
		tunnel:        &TunnelService{gateway: gateway},
		files:         &FileTransferService{gateway: gateway},
		voice:         &VoiceService{gateway: gateway},
		settingsPath:  settingsPath,
		closeBehavior: closeBehaviorBackground,
	}
	if behavior, err := loadCloseBehavior(settingsPath); err == nil {
		app.closeBehavior = behavior
	}
	return app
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
	Ready         bool   `json:"ready"`
	Error         string `json:"error,omitempty"`
	CloseBehavior string `json:"close_behavior"`
	Version       string `json:"version"`
}

func (a *App) Status() AppStatus {
	a.mu.RLock()
	startupErr, closeBehavior := a.startupErr, a.closeBehavior
	a.mu.RUnlock()
	return AppStatus{Ready: startupErr == "" && a.gateway.Ready(), Error: startupErr, CloseBehavior: closeBehavior, Version: appVersion}
}

func (a *App) SetCloseBehavior(behavior string) error {
	if !validCloseBehavior(behavior) {
		return errors.New("关闭行为必须是 background 或 exit")
	}
	if err := saveCloseBehavior(a.settingsPath, behavior); err != nil {
		return err
	}
	a.mu.Lock()
	a.closeBehavior = behavior
	a.mu.Unlock()
	return nil
}

func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.RLock()
	allowQuit, behavior := a.allowQuit, a.closeBehavior
	a.mu.RUnlock()
	if allowQuit || behavior == closeBehaviorExit {
		return false
	}
	wailsruntime.WindowHide(ctx)
	return true
}

// Exit is used by the tray's explicit exit command. It bypasses the user's
// window-close preference, then shutdown synchronously disconnects the network.
func (a *App) Exit() {
	a.mu.Lock()
	a.allowQuit = true
	ctx := a.ctx
	a.mu.Unlock()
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

type uiSettings struct {
	CloseBehavior string `json:"close_behavior"`
}

func defaultUISettingsPath() string {
	directory, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(directory, "virtual-lan", "wails-ui.json")
}

func loadCloseBehavior(path string) (string, error) {
	if path == "" {
		return closeBehaviorBackground, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return closeBehaviorBackground, nil
	}
	if err != nil {
		return "", err
	}
	var settings uiSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", err
	}
	if !validCloseBehavior(settings.CloseBehavior) {
		return closeBehaviorBackground, nil
	}
	return settings.CloseBehavior, nil
}

func saveCloseBehavior(path, behavior string) error {
	if path == "" {
		return errors.New("无法确定界面设置保存目录")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(uiSettings{CloseBehavior: behavior}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func validCloseBehavior(behavior string) bool {
	return behavior == closeBehaviorBackground || behavior == closeBehaviorExit
}
