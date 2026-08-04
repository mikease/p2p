package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"virtual-lan/client/device"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
	"virtual-lan/internal/nattest"
)

type Config struct {
	HubURL               string `json:"hub_url"`
	AgentID              string `json:"agent_id"`
	HubTokenFile         string `json:"hub_token_file"`
	ClientPath           string `json:"client_path"`
	Coordinator          string `json:"coordinator"`
	Room                 string `json:"room"`
	Name                 string `json:"name"`
	StateFile            string `json:"state_file"`
	STUN                 string `json:"stun"`
	Relay                string `json:"relay"`
	DeploymentTokenFile  string `json:"deployment_token_file,omitempty"`
	TicketFile           string `json:"ticket_file,omitempty"`
	Username             string `json:"username,omitempty"`
	PasswordFile         string `json:"password_file,omitempty"`
	DeviceCredentialFile string `json:"device_credential_file,omitempty"`
	EnableTUN            bool   `json:"enable_tun"`
	TunName              string `json:"tun_name,omitempty"`
	WintunDLL            string `json:"wintun_dll,omitempty"`
	WorkDir              string `json:"work_dir,omitempty"`
	AllowInsecureHTTP    bool   `json:"allow_insecure_http,omitempty"`
}

type clientRunner struct {
	mu         sync.Mutex
	config     Config
	command    *exec.Cmd
	done       chan error
	statusFile string
	stopFile   string
	logFile    *os.File
	err        string
}

func main() {
	configPath := flag.String("config", "nat-test-agent.json", "path to the local agent configuration")
	flag.Parse()
	config, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	token, err := readSecret(config.HubTokenFile, 32)
	if err != nil {
		log.Fatal(err)
	}
	runner := &clientRunner{config: config}
	defer runner.stop()
	httpClient := &http.Client{Timeout: 8 * time.Second}
	host, _ := os.Hostname()
	var generation uint64
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		observation := runner.observation(config.AgentID, host, generation)
		response, err := heartbeat(httpClient, config.HubURL, token, observation)
		if err != nil {
			log.Printf("hub heartbeat: %v", err)
			<-ticker.C
			continue
		}
		command := response.Command
		if command.Done {
			log.Printf("cross-NAT test run %s completed", command.RunID)
			return
		}
		if command.Scenario != nil && (command.Generation != generation || !runner.running()) {
			generation = command.Generation
			if err := runner.restart(command.Generation, *command.Scenario); err != nil {
				log.Printf("start scenario %s: %v", command.Scenario.Name, err)
			} else {
				log.Printf("started run=%s generation=%d scenario=%s", command.RunID, generation, command.Scenario.Name)
			}
		}
		<-ticker.C
	}
}

func (r *clientRunner) running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.command != nil
}

func loadConfig(path string) (Config, error) {
	encoded, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var config Config
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if config.AgentID == "" || config.HubURL == "" || config.ClientPath == "" || config.Coordinator == "" || config.Room == "" || config.StateFile == "" {
		return Config{}, errors.New("agent_id, hub_url, client_path, coordinator, room and state_file are required")
	}
	parsed, err := url.Parse(config.HubURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return Config{}, errors.New("hub_url must be an absolute HTTP or HTTPS URL")
	}
	if parsed.Scheme != "https" && !(config.AllowInsecureHTTP && isLoopbackHost(parsed.Hostname())) {
		return Config{}, errors.New("remote hub_url must use HTTPS; insecure HTTP is allowed only for an explicit loopback test")
	}
	coordinatorURL, err := url.Parse(config.Coordinator)
	if err != nil || coordinatorURL.Host == "" || (coordinatorURL.Scheme != "https" && coordinatorURL.Scheme != "http") {
		return Config{}, errors.New("coordinator must be an absolute HTTP or HTTPS URL")
	}
	if config.Username != "" && coordinatorURL.Scheme != "https" && !(config.AllowInsecureHTTP && isLoopbackHost(coordinatorURL.Hostname())) {
		return Config{}, errors.New("password login requires an HTTPS coordinator; insecure HTTP is allowed only for an explicit loopback test")
	}
	if config.Name == "" {
		config.Name = config.AgentID
	}
	if config.TunName == "" {
		config.TunName = "VirtualLAN"
	}
	if config.WorkDir == "" {
		config.WorkDir = filepath.Join(filepath.Dir(config.StateFile), "nat-test")
	}
	if (config.Username == "") != (config.PasswordFile == "") {
		return Config{}, errors.New("username and password_file must be configured together")
	}
	if config.Username != "" && config.DeviceCredentialFile == "" {
		config.DeviceCredentialFile = filepath.Join(filepath.Dir(config.StateFile), "nat-test-device-credential.txt")
	}
	if config.TicketFile == "" && config.Username == "" && config.DeploymentTokenFile == "" {
		return Config{}, errors.New("ticket_file, username/password_file, or deployment_token_file is required")
	}
	return config, nil
}

func (r *clientRunner) restart(generation uint64, scenario nattest.Scenario) error {
	r.stop()
	r.mu.Lock()
	defer r.mu.Unlock()
	if scenario.RequireTUN && !r.config.EnableTUN {
		r.err = "scenario requires TUN but enable_tun is false"
		return errors.New(r.err)
	}
	if err := os.MkdirAll(r.config.WorkDir, 0o700); err != nil {
		r.err = err.Error()
		return err
	}
	r.statusFile = filepath.Join(r.config.WorkDir, fmt.Sprintf("status-%d.json", generation))
	r.stopFile = filepath.Join(r.config.WorkDir, fmt.Sprintf("stop-%d.signal", generation))
	logPath := filepath.Join(r.config.WorkDir, fmt.Sprintf("client-%d.log", generation))
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		r.err = err.Error()
		return err
	}
	ticketFile := r.config.TicketFile
	if r.config.Username != "" {
		ticketFile = filepath.Join(r.config.WorkDir, fmt.Sprintf("ticket-%d.txt", generation))
		if err := provisionTicket(r.config, ticketFile); err != nil {
			_ = logFile.Close()
			r.err = err.Error()
			return err
		}
	}
	args := []string{
		"-coordinator", r.config.Coordinator, "-room", r.config.Room, "-name", r.config.Name,
		"-state", r.config.StateFile, "-stun", r.config.STUN, "-relay", r.config.Relay,
		"-status-file", r.statusFile, "-stop-file", r.stopFile,
		"-message", fmt.Sprintf("nat-test:%s:%d", r.config.AgentID, generation), "-message-interval", "1s",
	}
	if ticketFile != "" {
		args = append(args, "-ticket-file", ticketFile)
	}
	if scenario.DisableDirect {
		args = append(args, "-disable-direct")
	}
	if scenario.RequireTUN {
		args = append(args, "-tun", "-tun-name", r.config.TunName)
		if r.config.WintunDLL != "" {
			args = append(args, "-wintun-dll", r.config.WintunDLL)
		}
	}
	command := exec.Command(r.config.ClientPath, args...)
	command.Dir = filepath.Dir(r.config.ClientPath)
	command.Stdout = logFile
	command.Stderr = logFile
	command.Env = os.Environ()
	if r.config.DeploymentTokenFile != "" {
		deploymentToken, err := readSecret(r.config.DeploymentTokenFile, 1)
		if err != nil {
			_ = logFile.Close()
			r.err = err.Error()
			return err
		}
		command.Env = append(command.Env, "VIRTUAL_LAN_TOKEN="+deploymentToken)
	}
	if err := command.Start(); err != nil {
		_ = logFile.Close()
		r.err = err.Error()
		return err
	}
	r.command = command
	r.logFile = logFile
	r.done = make(chan error, 1)
	r.err = ""
	go func(done chan error, command *exec.Cmd) { done <- command.Wait() }(r.done, command)
	return nil
}

func (r *clientRunner) stop() {
	r.mu.Lock()
	command, done, stopFile, logFile := r.command, r.done, r.stopFile, r.logFile
	r.command, r.done, r.logFile = nil, nil, nil
	r.mu.Unlock()
	if command == nil {
		return
	}
	_ = os.WriteFile(stopFile, []byte("stop\n"), 0o600)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if command.Process != nil {
			_ = command.Process.Kill()
		}
		<-done
	}
	if logFile != nil {
		_ = logFile.Close()
	}
}

func (r *clientRunner) observation(agentID, hostname string, generation uint64) nattest.Observation {
	r.mu.Lock()
	statusPath, command, done, startError := r.statusFile, r.command, r.done, r.err
	r.mu.Unlock()
	observation := nattest.Observation{AgentID: agentID, Hostname: hostname, Generation: generation, UpdatedAt: time.Now().UTC(), Pings: make(map[string]nattest.PingResult)}
	if command != nil {
		select {
		case err := <-done:
			if err != nil {
				startError = err.Error()
			}
			r.mu.Lock()
			if r.command == command {
				r.command, r.done = nil, nil
				if r.logFile != nil {
					_ = r.logFile.Close()
					r.logFile = nil
				}
			}
			r.mu.Unlock()
		default:
			observation.ClientRunning = true
		}
	}
	if statusPath != "" {
		if encoded, err := os.ReadFile(statusPath); err == nil {
			if err := json.Unmarshal(encoded, &observation.ClientStatus); err != nil {
				startError = "decode client status: " + err.Error()
			}
		}
	}
	observation.Error = startError
	if observation.ClientStatus.TunReady {
		var pingMu sync.Mutex
		var pingWG sync.WaitGroup
		limit := make(chan struct{}, 8)
		for _, peer := range observation.ClientStatus.Peers {
			address, err := netip.ParseAddr(peer.VirtualIP)
			if err != nil || !address.IsValid() {
				continue
			}
			pingWG.Add(1)
			go func(nodeID, virtualIP string) {
				defer pingWG.Done()
				limit <- struct{}{}
				defer func() { <-limit }()
				result := nattest.PingResult{VirtualIP: virtualIP}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := systemPing(ctx, virtualIP); err != nil {
					result.Error = err.Error()
				} else {
					result.Success = true
				}
				pingMu.Lock()
				observation.Pings[nodeID] = result
				pingMu.Unlock()
			}(peer.NodeID, address.String())
		}
		pingWG.Wait()
	}
	return observation
}

func heartbeat(client *http.Client, hubURL, token string, observation nattest.Observation) (nattest.HeartbeatResponse, error) {
	encoded, err := json.Marshal(nattest.HeartbeatRequest{Observation: observation})
	if err != nil {
		return nattest.HeartbeatResponse{}, err
	}
	request, err := http.NewRequest(http.MethodPost, strings.TrimRight(hubURL, "/")+"/v1/heartbeat", bytes.NewReader(encoded))
	if err != nil {
		return nattest.HeartbeatResponse{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nattest.HeartbeatResponse{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nattest.HeartbeatResponse{}, fmt.Errorf("hub returned HTTP %d", response.StatusCode)
	}
	var result nattest.HeartbeatResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return nattest.HeartbeatResponse{}, err
	}
	return result, nil
}

func readSecret(path string, minimum int) (string, error) {
	if path == "" {
		return "", errors.New("secret file path is required")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read secret file: %w", err)
	}
	value := strings.TrimSpace(string(encoded))
	if len(value) < minimum {
		return "", errors.New("secret file is empty or too short")
	}
	return value, nil
}

func provisionTicket(config Config, destination string) error {
	password, err := readSecret(config.PasswordFile, 8)
	if err != nil {
		return fmt.Errorf("read test account password: %w", err)
	}
	credential, err := loadOrCreateCredential(config.DeviceCredentialFile)
	if err != nil {
		return err
	}
	identity, err := device.LoadOrCreate(config.StateFile)
	if err != nil {
		return fmt.Errorf("load test device identity: %w", err)
	}
	client := &http.Client{Timeout: 8 * time.Second}
	login := social.LoginRequest{
		Username: config.Username, Password: password, Credential: credential,
		DeviceID: identity.NodeID(), DevicePublicKey: identity.PublicKey(),
	}
	var session social.Session
	if err := postJSON(client, strings.TrimRight(config.Coordinator, "/")+"/v1/social/login", "", login, &session); err != nil {
		return fmt.Errorf("login test account: %w", err)
	}
	var signed ticket.Signed
	payload := map[string]string{"node_id": identity.NodeID(), "public_key": identity.PublicKey(), "credential": credential}
	if err := postJSON(client, strings.TrimRight(config.Coordinator, "/")+"/v1/social/network/ticket", session.Token, payload, &signed); err != nil {
		return fmt.Errorf("issue test network ticket: %w", err)
	}
	if signed.Token == "" || signed.ExpiresAt.IsZero() {
		return errors.New("coordinator returned an invalid test network ticket")
	}
	if err := os.WriteFile(destination, []byte(signed.Token+"\n"), 0o600); err != nil {
		return fmt.Errorf("write test network ticket: %w", err)
	}
	return nil
}

func loadOrCreateCredential(path string) (string, error) {
	if value, err := readSecret(path, 32); err == nil {
		return value, nil
	} else if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		return "", err
	}
	var randomValue [32]byte
	if _, err := rand.Read(randomValue[:]); err != nil {
		return "", fmt.Errorf("generate device credential: %w", err)
	}
	value := base64.RawURLEncoding.EncodeToString(randomValue[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write device credential: %w", err)
	}
	return value, nil
}

func postJSON(client *http.Client, endpoint, bearer string, requestValue, responseValue any) error {
	encoded, err := json.Marshal(requestValue)
	if err != nil {
		return err
	}
	request, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return json.NewDecoder(response.Body).Decode(responseValue)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}
