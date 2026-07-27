package networkservice

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"virtual-lan/control/protocol"
)

type StartRequest struct {
	Coordinator string `json:"coordinator"`
	RoomID      string `json:"room_id"`
	Name        string `json:"name"`
	TunName     string `json:"tun_name"`
	STUN        string `json:"stun,omitempty"`
	Relay       string `json:"relay,omitempty"`
	RoomTicket  string `json:"room_ticket,omitempty"`
	LegacyToken string `json:"legacy_token,omitempty"`
}

type State struct {
	Running         bool              `json:"running"`
	Status          string            `json:"status"`
	RoomID          string            `json:"room_id,omitempty"`
	VirtualIP       string            `json:"virtual_ip,omitempty"`
	DirectPeers     int               `json:"direct_peers"`
	DirectEndpoints map[string]string `json:"direct_endpoints,omitempty"`
	RelayAvailable  bool              `json:"relay_available"`
	PID             int               `json:"pid,omitempty"`
	StartedAt       time.Time         `json:"started_at,omitempty"`
	LastError       string            `json:"last_error,omitempty"`
	Logs            []string          `json:"logs"`
}

type Manager struct {
	mu         sync.Mutex
	runtimeDir string
	stateDir   string
	command    *exec.Cmd
	stopFile   string
	statusFile string
	ticketFile string
	state      State
}

func NewManager(runtimeDir, stateDir string) (*Manager, error) {
	runtimeDir = strings.TrimSpace(runtimeDir)
	stateDir = strings.TrimSpace(stateDir)
	if runtimeDir == "" || stateDir == "" {
		return nil, errors.New("runtime and state directories are required")
	}
	var err error
	if runtimeDir, err = filepath.Abs(runtimeDir); err != nil {
		return nil, err
	}
	if stateDir, err = filepath.Abs(stateDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	return &Manager{
		runtimeDir: runtimeDir,
		stateDir:   stateDir,
		stopFile:   filepath.Join(stateDir, "client.stop"),
		statusFile: filepath.Join(stateDir, "network-status.json"),
		ticketFile: filepath.Join(stateDir, "room-ticket.txt"),
		state:      State{Status: "stopped", Logs: []string{}},
	}, nil
}

func (manager *Manager) Start(request StartRequest) error {
	request.Coordinator = strings.TrimRight(strings.TrimSpace(request.Coordinator), "/")
	request.RoomID = strings.TrimSpace(request.RoomID)
	request.Name = strings.TrimSpace(request.Name)
	request.TunName = strings.TrimSpace(request.TunName)
	if request.Coordinator == "" || request.RoomID == "" || request.Name == "" || request.TunName == "" {
		return errors.New("coordinator, room, name, and adapter name are required")
	}
	if request.RoomTicket == "" && request.LegacyToken == "" {
		return errors.New("a scoped room ticket or legacy token is required")
	}
	clientPath := filepath.Join(manager.runtimeDir, "client.exe")
	wintunPath := filepath.Join(manager.runtimeDir, "wintun.dll")
	for _, path := range []string{clientPath, wintunPath} {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return fmt.Errorf("required network runtime is missing: %s", filepath.Base(path))
		}
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.command != nil {
		return errors.New("the network core is already running")
	}
	_ = os.Remove(manager.stopFile)
	_ = os.Remove(manager.statusFile)
	_ = os.Remove(manager.ticketFile)
	if request.RoomTicket != "" {
		if err := writeSecret(manager.ticketFile, request.RoomTicket); err != nil {
			return fmt.Errorf("write room ticket: %w", err)
		}
	}
	args := []string{
		"-coordinator", request.Coordinator,
		"-room", request.RoomID,
		"-name", request.Name,
		"-state", filepath.Join(manager.stateDir, "identity.json"),
		"-tun", "-tun-name", request.TunName,
		"-wintun-dll", wintunPath,
		"-stop-file", manager.stopFile,
		"-status-file", manager.statusFile,
	}
	if request.RoomTicket != "" {
		args = append(args, "-ticket-file", manager.ticketFile)
	} else {
		args = append(args, "-token", request.LegacyToken)
	}
	if strings.TrimSpace(request.STUN) != "" {
		args = append(args, "-stun", strings.TrimSpace(request.STUN))
	}
	if strings.TrimSpace(request.Relay) != "" {
		args = append(args, "-relay", strings.TrimSpace(request.Relay))
	}
	command := exec.Command(clientPath, args...)
	configureCommand(command)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start network core: %w", err)
	}
	manager.command = command
	manager.state = State{
		Running: true, Status: "starting", RoomID: request.RoomID, PID: command.Process.Pid,
		StartedAt: time.Now().UTC(), Logs: []string{"Windows 后台服务正在启动加密网络…"},
	}
	go manager.scan(command, stdout)
	go manager.scan(command, stderr)
	go manager.wait(command)
	return nil
}

func (manager *Manager) Stop() {
	manager.mu.Lock()
	command := manager.command
	if command == nil {
		manager.mu.Unlock()
		return
	}
	manager.state.Status = "stopping"
	manager.appendLogLocked("正在安全停止后台网络核心…")
	manager.mu.Unlock()
	_ = os.WriteFile(manager.stopFile, []byte("stop"), 0o600)
	go func() {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		<-timer.C
		manager.mu.Lock()
		stillRunning := manager.command == command
		manager.mu.Unlock()
		if stillRunning && command.Process != nil {
			_ = command.Process.Kill()
		}
	}()
}

func (manager *Manager) Close(ctx context.Context) {
	manager.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		manager.mu.Lock()
		running := manager.command != nil
		manager.mu.Unlock()
		if !running {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (manager *Manager) State() State {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	state := manager.state
	state.Logs = append([]string(nil), manager.state.Logs...)
	state.DirectEndpoints = copyStringMap(manager.state.DirectEndpoints)
	if manager.command != nil {
		if encoded, err := os.ReadFile(manager.statusFile); err == nil {
			var status protocol.ClientStatus
			if json.Unmarshal(encoded, &status) == nil && status.RoomID == state.RoomID && time.Since(status.UpdatedAt) <= 8*time.Second {
				state.VirtualIP = status.VirtualIP
				state.DirectPeers = len(status.DirectPeers)
				state.DirectEndpoints = copyStringMap(status.DirectEndpoints)
				state.RelayAvailable = status.RelayAvailable
				if status.TunReady {
					state.Status = "connected"
					state.LastError = ""
				} else if status.TunError != "" && state.Status != "stopping" {
					state.LastError = status.TunError
					if state.DirectPeers > 0 {
						state.Status = "transport_only"
					} else {
						state.Status = "error"
					}
				} else if state.DirectPeers > 0 && state.Status != "stopping" {
					state.Status = "transport_only"
				}
			}
		}
	}
	return state
}

func (manager *Manager) TicketPath() string { return manager.ticketFile }

func (manager *Manager) scan(command *exec.Cmd, reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() {
		line := scanner.Text()
		manager.mu.Lock()
		if manager.command == command {
			manager.appendLogLocked(line)
			if strings.Contains(line, "WireGuard ready:") {
				manager.state.Status = "connected"
				manager.state.LastError = ""
			}
			if strings.Contains(line, "start virtual adapter:") {
				manager.state.Status = "error"
				manager.state.LastError = line
			}
		}
		manager.mu.Unlock()
	}
}

func (manager *Manager) wait(command *exec.Cmd) {
	err := command.Wait()
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.command != command {
		return
	}
	wasStopping := manager.state.Status == "stopping"
	manager.command = nil
	manager.state.Running = false
	manager.state.PID = 0
	manager.state.DirectPeers = 0
	manager.state.DirectEndpoints = nil
	manager.state.RelayAvailable = false
	if err != nil && !wasStopping {
		manager.state.Status = "error"
		manager.state.LastError = err.Error()
		manager.appendLogLocked("后台网络核心异常退出: " + err.Error())
	} else {
		manager.state.Status = "stopped"
		manager.appendLogLocked("后台网络核心已停止")
	}
	_ = os.Remove(manager.stopFile)
	_ = os.Remove(manager.statusFile)
}

func copyStringMap(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func (manager *Manager) appendLogLocked(message string) {
	manager.state.Logs = append(manager.state.Logs, message)
	if len(manager.state.Logs) > 120 {
		manager.state.Logs = append([]string(nil), manager.state.Logs[len(manager.state.Logs)-120:]...)
	}
}

func writeSecret(path, value string) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".network-secret-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(value); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
