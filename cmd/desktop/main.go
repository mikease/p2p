package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/client/chatcrypto"
	"virtual-lan/client/device"
	"virtual-lan/client/filetransfer"
	"virtual-lan/client/voicecrypto"
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
	"virtual-lan/internal/autoupdate"
)

//go:embed web/*
var webAssets embed.FS

var (
	virtualIPPattern      = regexp.MustCompile(`address=([0-9.]+)`)
	directPathUpPattern   = regexp.MustCompile(`direct path established: peer=([^\s]+) addr=([^\s]+)`)
	directPathDownPattern = regexp.MustCompile(`direct path (?:expired|removed): peer=([^\s]+)`)
)

const (
	defaultCoordinatorURL = "https://shuan.space"
	defaultSTUNServers    = "38.76.183.75:3478,stun.l.google.com:19302,global.stun.twilio.com:3478"
	defaultRelayAddress   = "38.76.183.75:3479,wss://shuan.space/v1/relay"
)

type Config struct {
	CoordinatorURL  string `json:"coordinator_url"`
	STUN            string `json:"stun"`
	Relay           string `json:"relay"`
	DeploymentToken string `json:"deployment_token"`
	SessionToken    string `json:"session_token"`
	UserID          string `json:"user_id,omitempty"`
	Credential      string `json:"credential"`
	Username        string `json:"username"`
	DisplayName     string `json:"display_name"`
	TunName         string `json:"tun_name"`
	ClientPath      string `json:"client_path,omitempty"`
	WintunDLL       string `json:"wintun_dll,omitempty"`
	LastRoomID      string `json:"last_room_id,omitempty"`
}

type PublicConfig struct {
	CoordinatorURL string `json:"coordinator_url"`
	STUN           string `json:"stun"`
	Relay          string `json:"relay"`
	Username       string `json:"username"`
	DisplayName    string `json:"display_name"`
	TunName        string `json:"tun_name"`
}

type NetworkState struct {
	Status            string                       `json:"status"`
	RoomID            string                       `json:"room_id,omitempty"`
	RoomName          string                       `json:"room_name,omitempty"`
	VirtualIP         string                       `json:"virtual_ip,omitempty"`
	DirectPeers       int                          `json:"direct_peers"`
	DirectEndpoints   map[string]string            `json:"direct_endpoints,omitempty"`
	RelayAvailable    bool                         `json:"relay_available"`
	UDPRelayReady     bool                         `json:"udp_relay_ready"`
	QUICRelayReady    bool                         `json:"quic_relay_ready"`
	WSSRelayReady     bool                         `json:"wss_relay_ready"`
	SelectedRelay     string                       `json:"selected_relay,omitempty"`
	RelayPaths        []protocol.RelayPathStatus   `json:"relay_paths,omitempty"`
	ICEPaths          []protocol.ICEPathStatus     `json:"ice_paths,omitempty"`
	PortMapping       protocol.PortMappingStatus   `json:"port_mapping"`
	NetworkPolicy     string                       `json:"network_policy,omitempty"`
	MinecraftLANReady bool                         `json:"minecraft_lan_ready"`
	GameProfiles      []protocol.GameProfileStatus `json:"game_profiles,omitempty"`
	Peers             []NetworkPeerState           `json:"peers"`
	StartedAt         time.Time                    `json:"started_at,omitempty"`
	LastError         string                       `json:"last_error,omitempty"`
	AccessMode        string                       `json:"access_mode,omitempty"`
	Logs              []string                     `json:"logs"`
}

type NetworkPeerState struct {
	NodeID    string `json:"node_id"`
	Name      string `json:"name"`
	VirtualIP string `json:"virtual_ip"`
	Path      string `json:"path"`
	Online    bool   `json:"online"`
}

type WintunRepairResult struct {
	AdapterName    string `json:"adapter_name"`
	AdapterGUID    string `json:"adapter_guid"`
	InterfaceIndex uint32 `json:"interface_index"`
	DriverVersion  string `json:"driver_version"`
	RemovedIPv4    int    `json:"removed_ipv4"`
	StableIdentity bool   `json:"stable_identity"`
	Restarted      bool   `json:"restarted"`
}

type FirewallReport struct {
	Supported       bool   `json:"supported"`
	FirewallEnabled bool   `json:"firewall_enabled"`
	RulePresent     bool   `json:"rule_present"`
	NeedsRepair     bool   `json:"needs_repair"`
	Program         string `json:"program,omitempty"`
	RuleName        string `json:"rule_name,omitempty"`
	Error           string `json:"error,omitempty"`
}

type wintunRepairRunner func(context.Context, string, string, string) (WintunRepairResult, error)
type firewallRunner func(context.Context, string, bool) (FirewallReport, error)

type Desktop struct {
	mu                sync.Mutex
	launchMu          sync.Mutex
	configPath        string
	configDir         string
	config            Config
	network           NetworkState
	command           *exec.Cmd
	stopFile          string
	ticketFile        string
	statusFile        string
	directPeers       map[string]struct{}
	chatHistory       *chatcrypto.HistoryStore
	fileMu            sync.Mutex
	fileServer        *filetransfer.Server
	filePicks         map[string]pickedFile
	fileJobs          map[string]*fileJob
	fileAccepting     map[string]struct{}
	fileJobStore      *filetransfer.JobStore
	logger            *log.Logger
	http              *http.Client
	repairRunner      wintunRepairRunner
	firewallRunner    firewallRunner
	firewall          FirewallReport
	firewallCheckedAt time.Time
	updater           *autoupdate.Client
	updateMu          sync.Mutex
	updateStatus      autoupdate.Status
	updateManifest    autoupdate.Manifest
}

type bootstrapResponse struct {
	SetupRequired bool                `json:"setup_required"`
	Config        PublicConfig        `json:"config"`
	Snapshot      *social.Snapshot    `json:"snapshot,omitempty"`
	Devices       []social.DeviceView `json:"devices,omitempty"`
	Network       NetworkState        `json:"network"`
	Firewall      FirewallReport      `json:"firewall"`
	Update        autoupdate.Status   `json:"update"`
	Error         string              `json:"error,omitempty"`
}

func main() {
	listenAddress := flag.String("listen", "127.0.0.1:8188", "local desktop UI address")
	configDirectory := flag.String("config-dir", "", "override the desktop configuration directory")
	noBrowser := flag.Bool("no-browser", false, "do not open the browser automatically")
	noElevate := flag.Bool("no-elevate", false, "do not request Windows administrator privileges")
	parentPID := flag.Int("parent-pid", 0, "exit when this parent process exits")
	flag.Parse()

	if !*noElevate {
		relaunched, err := elevateIfNeeded()
		if err != nil {
			log.Fatalf("request administrator privileges: %v", err)
		}
		if relaunched {
			return
		}
	}

	configDir := strings.TrimSpace(*configDirectory)
	if configDir == "" {
		var err error
		configDir, err = applicationConfigDir()
		if err != nil {
			log.Fatal(err)
		}
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		log.Fatal(err)
	}
	logFile, _ := os.OpenFile(filepath.Join(configDir, "desktop.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	writer := io.Writer(os.Stdout)
	if logFile != nil {
		defer logFile.Close()
		writer = io.MultiWriter(os.Stdout, logFile)
	}
	logger := log.New(writer, "desktop: ", log.LstdFlags|log.Lmicroseconds)
	desktop, err := newDesktop(configDir, logger)
	if err != nil {
		logger.Fatal(err)
	}

	mux := http.NewServeMux()
	desktop.registerAPI(mux)
	staticFS, err := fs.Sub(webAssets, "web")
	if err != nil {
		logger.Fatal(err)
	}
	mux.Handle("/", http.FileServer(http.FS(staticFS)))
	listener, err := net.Listen("tcp", *listenAddress)
	if err != nil {
		logger.Fatalf("listen on %s: %v", *listenAddress, err)
	}
	server := &http.Server{Handler: desktop.localOnly(mux), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	appURL := "http://" + listener.Addr().String()
	logger.Printf("UI ready: %s", appURL)
	if !*noBrowser {
		if err := openBrowser(appURL); err != nil {
			logger.Printf("open browser: %v", err)
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *parentPID > 0 {
		stopWhenParentExits(ctx, *parentPID, cancel)
	}
	go desktop.autoStartNetwork(ctx)
	go desktop.autoUpdateLoop(ctx)
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer shutdownCancel()
		if err := desktop.stopNetworkAndWait(shutdownCtx); err != nil {
			logger.Printf("stop network during application shutdown: %v", err)
		}
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatal(err)
	}
}

func newDesktop(configDir string, logger *log.Logger) (*Desktop, error) {
	d := &Desktop{
		configDir: configDir, configPath: filepath.Join(configDir, "desktop.json"),
		logger: logger, http: &http.Client{Timeout: 8 * time.Second},
		network:        NetworkState{Status: "stopped", Logs: []string{}},
		directPeers:    make(map[string]struct{}),
		fileServer:     filetransfer.NewServer(),
		filePicks:      make(map[string]pickedFile),
		fileJobs:       make(map[string]*fileJob),
		fileAccepting:  make(map[string]struct{}),
		repairRunner:   runWintunRepairCommand,
		firewallRunner: platformFirewall,
	}
	data, err := os.ReadFile(d.configPath)
	hadConfig := err == nil
	if err == nil {
		if err := json.Unmarshal(data, &d.config); err != nil {
			return nil, fmt.Errorf("decode desktop config: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if applyPackagedNetworkDefaults(&d.config) && hadConfig {
		if err := d.saveConfigLocked(); err != nil {
			return nil, fmt.Errorf("save automatic network configuration: %w", err)
		}
	}
	identity, err := device.LoadOrCreate(filepath.Join(configDir, "identity.json"))
	if err != nil {
		return nil, fmt.Errorf("load chat identity: %w", err)
	}
	d.chatHistory, err = chatcrypto.OpenHistory(filepath.Join(configDir, "chat-history.json"), identity.PrivateKey().Bytes())
	if err != nil {
		return nil, fmt.Errorf("open encrypted chat history: %w", err)
	}
	d.fileJobStore, err = filetransfer.OpenJobStore(filepath.Join(configDir, "file-jobs.json"), identity.PrivateKey().Bytes())
	if err != nil {
		return nil, fmt.Errorf("open encrypted file jobs: %w", err)
	}
	d.restoreFileJobs(d.fileJobStore.Records())
	d.initializeUpdater()
	return d, nil
}

func (d *Desktop) registerAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/bootstrap", d.bootstrap)
	mux.HandleFunc("GET /api/preflight", d.preflight)
	mux.HandleFunc("GET /api/coordinator/check", d.checkCoordinator)
	mux.HandleFunc("POST /api/setup", d.setup)
	mux.HandleFunc("POST /api/password/reset", d.resetPassword)
	mux.HandleFunc("POST /api/logout", d.logout)
	mux.HandleFunc("POST /api/devices/remove", d.removeDevice)
	mux.HandleFunc("GET /api/users", d.searchUsers)
	mux.HandleFunc("POST /api/friends/request", d.friendRequest)
	mux.HandleFunc("POST /api/friends/accept", d.friendAccept)
	mux.HandleFunc("POST /api/friends/request/remove", d.friendRequestRemove)
	mux.HandleFunc("POST /api/friends/remove", d.friendRemove)
	mux.HandleFunc("POST /api/rooms", d.createRoom)
	mux.HandleFunc("POST /api/rooms/join", d.joinRoom)
	mux.HandleFunc("POST /api/rooms/invite", d.inviteFriend)
	mux.HandleFunc("POST /api/rooms/remove-member", d.removeRoomMember)
	mux.HandleFunc("POST /api/rooms/leave", d.leaveOrDeleteRoom)
	mux.HandleFunc("GET /api/rooms/messages", d.listRoomMessages)
	mux.HandleFunc("POST /api/rooms/message", d.sendRoomMessage)
	mux.HandleFunc("POST /api/rooms/read", d.markRoomRead)
	mux.HandleFunc("POST /api/voice/signal", d.relayVoiceSignal)
	mux.HandleFunc("GET /api/files", d.listFiles)
	mux.HandleFunc("POST /api/files/pick", d.pickFile)
	mux.HandleFunc("POST /api/files/propose", d.proposeFile)
	mux.HandleFunc("POST /api/files/accept", d.acceptFile)
	mux.HandleFunc("POST /api/files/reject", d.rejectFile)
	mux.HandleFunc("POST /api/files/pause", d.pauseFile)
	mux.HandleFunc("POST /api/files/resume", d.resumeFile)
	mux.HandleFunc("POST /api/files/cancel", d.cancelFile)
	mux.Handle("GET /api/events", websocket.Handler(d.events))
	mux.HandleFunc("POST /api/network/connect", d.connectNetwork)
	mux.HandleFunc("POST /api/network/disconnect", d.disconnectNetwork)
	mux.HandleFunc("POST /api/network/repair", d.repairNetwork)
	mux.HandleFunc("GET /api/firewall", d.firewallStatusHandler)
	mux.HandleFunc("POST /api/firewall/repair", d.firewallRepairHandler)
	mux.HandleFunc("GET /api/update", d.updateStatusHandler)
	mux.HandleFunc("POST /api/update/check", d.updateCheckHandler)
	mux.HandleFunc("POST /api/update/install", d.updateInstallHandler)
	mux.HandleFunc("POST /api/network/release-ui", d.releaseNetworkForUI)
}

func (d *Desktop) localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "local access only", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			parsed, err := url.Parse(origin)
			originIP := net.ParseIP(parsed.Hostname())
			if err != nil || originIP == nil || !originIP.IsLoopback() {
				http.Error(w, "invalid origin", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (d *Desktop) bootstrap(w http.ResponseWriter, r *http.Request) {
	config, network := d.stateSnapshot()
	response := bootstrapResponse{SetupRequired: config.SessionToken == "", Config: publicConfig(config), Network: network, Firewall: d.firewallSnapshot(r.Context(), false), Update: d.updateSnapshot()}
	if !response.SetupRequired {
		var snapshot social.Snapshot
		if err := d.socialJSON(r.Context(), http.MethodGet, "/v1/social/snapshot", nil, &snapshot); err != nil {
			response.Error = err.Error()
			var remoteErr *remoteAPIError
			if errors.As(err, &remoteErr) && (remoteErr.StatusCode == http.StatusUnauthorized || remoteErr.StatusCode == http.StatusForbidden) {
				d.invalidateSession("登录会话已失效，正在断开网络")
				d.stopNetwork()
				response.SetupRequired = true
				_, response.Network = d.stateSnapshot()
			}
		} else {
			response.Snapshot = &snapshot
			var devices struct {
				Devices []social.DeviceView `json:"devices"`
			}
			if err := d.socialJSON(r.Context(), http.MethodGet, "/v1/social/devices", nil, &devices); err == nil {
				response.Devices = devices.Devices
			}
			d.rememberUserID(snapshot.Me.ID)
			if response.Network.RoomID != "" && response.Network.RoomName == "" {
				for _, room := range snapshot.Rooms {
					if room.ID == response.Network.RoomID {
						response.Network.RoomName = room.Name
						d.mu.Lock()
						d.network.RoomName = room.Name
						d.mu.Unlock()
						break
					}
				}
			}
			if network.RoomID != "" && network.RoomID != protocol.GlobalNetworkID && network.Status != "stopped" && !snapshotHasRoom(snapshot, network.RoomID) {
				d.appendRevocationLog(network.RoomID)
				d.stopNetwork()
				_, response.Network = d.stateSnapshot()
			}
		}
	}
	writeLocalJSON(w, http.StatusOK, response)
}

func (d *Desktop) removeDevice(w http.ResponseWriter, r *http.Request) {
	var request struct {
		DeviceID string `json:"device_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.DeviceID == "" {
		return
	}
	var response map[string]bool
	if err := d.socialJSON(r.Context(), http.MethodDelete, "/v1/social/devices/"+url.PathEscape(request.DeviceID), nil, &response); err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	d.stopNetworkAndWait(r.Context())
	writeLocalJSON(w, http.StatusOK, response)
}

func (d *Desktop) preflight(w http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	clientPath, wintunPath, err := d.resolveRuntimeLocked()
	d.mu.Unlock()
	message := "客户端组件和虚拟网卡驱动已就绪"
	if err != nil {
		message = err.Error()
	} else if isAdministrator() {
		message = "应用联机核心与 Wintun 已就绪；退出应用会同步断开虚拟网络"
	}
	writeLocalJSON(w, http.StatusOK, map[string]any{
		"runtime_ready": err == nil, "administrator": isAdministrator(),
		"client_ready": clientPath != "", "wintun_ready": wintunPath != "", "message": message,
	})
}

func (d *Desktop) checkCoordinator(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimRight(strings.TrimSpace(r.URL.Query().Get("url")), "/")
	coordinatorURL, err := url.ParseRequestURI(rawURL)
	if err != nil || coordinatorURL.Host == "" || (coordinatorURL.Scheme != "http" && coordinatorURL.Scheme != "https") {
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"reachable": false,
			"message":   "请填写有效的 HTTP 或 HTTPS 协调服务器地址",
		})
		return
	}
	healthRequest, err := http.NewRequestWithContext(r.Context(), http.MethodGet, rawURL+"/healthz", nil)
	if err != nil {
		writeLocalJSON(w, http.StatusOK, map[string]any{"reachable": false, "message": "无法创建服务器检测请求"})
		return
	}
	response, err := d.http.Do(healthRequest)
	if err != nil {
		message := "无法连接协调服务器，请确认服务器地址、端口、防火墙和服务进程"
		hostname := strings.ToLower(coordinatorURL.Hostname())
		if hostname == "localhost" || (net.ParseIP(hostname) != nil && net.ParseIP(hostname).IsLoopback()) {
			message = "本机协调服务器未启动。请先运行 coordinator.exe，再重新检测"
		}
		writeLocalJSON(w, http.StatusOK, map[string]any{"reachable": false, "message": message})
		return
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		writeLocalJSON(w, http.StatusOK, map[string]any{
			"reachable": false,
			"message":   fmt.Sprintf("协调服务器健康检查返回 HTTP %d", response.StatusCode),
		})
		return
	}
	writeLocalJSON(w, http.StatusOK, map[string]any{
		"reachable": true,
		"message":   "协调服务器连接正常",
	})
}

func (d *Desktop) logout(w http.ResponseWriter, r *http.Request) {
	d.invalidateSession("用户选择重新配置账号，正在断开网络")
	d.stopNetworkAndWait(r.Context())
	writeLocalJSON(w, http.StatusOK, map[string]bool{"logged_out": true})
}

func (d *Desktop) invalidateSession(message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.config.SessionToken == "" {
		return
	}
	d.config.SessionToken = ""
	d.config.UserID = ""
	d.network.Logs = append(d.network.Logs, message)
	if err := d.saveConfigLocked(); err != nil && d.logger != nil {
		d.logger.Printf("clear revoked session: %v", err)
	}
}

func snapshotHasRoom(snapshot social.Snapshot, roomID string) bool {
	for _, room := range snapshot.Rooms {
		if room.ID == roomID {
			return true
		}
	}
	return false
}

func (d *Desktop) appendRevocationLog(roomID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network.RoomID == roomID {
		d.network.Logs = append(d.network.Logs, "房间访问已被撤销，正在断开网络")
	}
}

type setupRequest struct {
	CoordinatorURL  string `json:"coordinator_url"`
	STUN            string `json:"stun"`
	Relay           string `json:"relay"`
	DeploymentToken string `json:"deployment_token"`
	Username        string `json:"username"`
	DisplayName     string `json:"display_name"`
	Mode            string `json:"mode,omitempty"`
	Password        string `json:"password,omitempty"`
	TunName         string `json:"tun_name"`
}

type passwordResetRequest struct {
	Username    string `json:"username"`
	NewPassword string `json:"new_password"`
}

func (d *Desktop) resetPassword(w http.ResponseWriter, r *http.Request) {
	var request passwordResetRequest
	if !decodeLocalJSON(w, r, &request) {
		return
	}
	request.Username = strings.ToLower(strings.TrimSpace(request.Username))
	passwordLength := len([]byte(request.NewPassword))
	if request.Username == "" || passwordLength < 8 || passwordLength > 64 || strings.ContainsAny(request.NewPassword, "\x00\r\n") {
		writeLocalError(w, http.StatusBadRequest, "请填写账号，并设置 8–64 个字符的新密码")
		return
	}
	d.mu.Lock()
	config := d.config
	d.mu.Unlock()
	if strings.ToLower(strings.TrimSpace(config.Username)) != request.Username || config.Credential == "" {
		writeLocalError(w, http.StatusForbidden, "这台电脑没有保存该账号的登录身份，无法在本机重置密码")
		return
	}
	identity, err := device.Load(filepath.Join(d.configDir, "identity.json"))
	if err != nil {
		writeLocalError(w, http.StatusForbidden, "本机账号身份已丢失，无法安全重置密码")
		return
	}
	var status social.AccountStatus
	err = d.remoteJSONWithConfig(r.Context(), config, http.MethodPost, "/v1/social/password/reset", social.PasswordResetRequest{
		Username: request.Username, Credential: config.Credential,
		DeviceID: identity.NodeID(), DevicePublicKey: identity.PublicKey(), NewPassword: request.NewPassword,
	}, &status, false)
	if err != nil {
		var remoteErr *remoteAPIError
		if errors.As(err, &remoteErr) && (remoteErr.StatusCode == http.StatusUnauthorized || remoteErr.StatusCode == http.StatusForbidden) {
			writeLocalError(w, http.StatusForbidden, "无法验证这台电脑的账号身份，请确认这是以前登录过该账号的电脑")
			return
		}
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	d.invalidateSession("账号密码已重置，旧会话和网络票据已失效")
	d.stopNetworkAndWait(r.Context())
	writeLocalJSON(w, http.StatusOK, map[string]any{"reset": true, "account": status})
}

func (d *Desktop) setup(w http.ResponseWriter, r *http.Request) {
	var request setupRequest
	if !decodeLocalJSON(w, r, &request) {
		return
	}
	request.Username = strings.ToLower(strings.TrimSpace(request.Username))
	request.DisplayName = request.Username
	temporary := Config{
		CoordinatorURL: strings.TrimRight(strings.TrimSpace(request.CoordinatorURL), "/"),
		STUN:           strings.TrimSpace(request.STUN), Relay: strings.TrimSpace(request.Relay),
		DeploymentToken: request.DeploymentToken,
		Username:        request.Username, DisplayName: request.DisplayName,
		TunName: strings.TrimSpace(request.TunName),
	}
	applyPackagedNetworkDefaults(&temporary)
	coordinatorURL, urlErr := url.ParseRequestURI(temporary.CoordinatorURL)
	if urlErr != nil || coordinatorURL.Host == "" || (coordinatorURL.Scheme != "http" && coordinatorURL.Scheme != "https") || request.Username == "" {
		writeLocalError(w, http.StatusBadRequest, "请填写有效的服务器和用户名")
		return
	}
	request.Mode = strings.ToLower(strings.TrimSpace(request.Mode))
	if request.Mode != "" && request.Mode != "register" && request.Mode != "login" {
		writeLocalError(w, http.StatusBadRequest, "请选择注册账号或登录账号")
		return
	}
	passwordLength := len([]byte(request.Password))
	if request.Mode != "" && (passwordLength < 8 || passwordLength > 64 || strings.ContainsAny(request.Password, "\x00\r\n")) {
		writeLocalError(w, http.StatusBadRequest, "密码必须为 8–64 个字符且不能包含换行")
		return
	}
	d.mu.Lock()
	credential := d.config.Credential
	lastRoomID := d.config.LastRoomID
	if d.config.Username != strings.ToLower(strings.TrimSpace(request.Username)) {
		credential = ""
		lastRoomID = ""
	}
	d.mu.Unlock()
	if credential == "" {
		var err error
		credential, err = newCredential()
		if err != nil {
			writeLocalError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	identity, err := device.LoadOrCreate(filepath.Join(d.configDir, "identity.json"))
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, err.Error())
		return
	}
	temporary.Credential = credential
	var session social.Session
	loginBody := social.LoginRequest{
		Username: temporary.Username, Credential: credential,
		DeviceID: identity.NodeID(), DevicePublicKey: identity.PublicKey(),
		Password: request.Password,
	}
	registerBody := social.RegisterRequest{
		Username: temporary.Username, DisplayName: temporary.DisplayName,
		DeviceID: identity.NodeID(), DevicePublicKey: identity.PublicKey(), Credential: credential,
		Password: request.Password,
	}
	switch request.Mode {
	case "register":
		if err := d.remoteJSONWithConfig(r.Context(), temporary, http.MethodPost, "/v1/social/register", registerBody, &session, false); err != nil {
			writeLocalError(w, http.StatusBadGateway, err.Error())
			return
		}
	case "login":
		if err := d.remoteJSONWithConfig(r.Context(), temporary, http.MethodPost, "/v1/social/login", loginBody, &session, false); err != nil {
			writeLocalError(w, http.StatusBadGateway, err.Error())
			return
		}
	default:
		// Compatibility path for the previous trusted-client setup flow.
		if err := d.remoteJSONWithConfig(r.Context(), temporary, http.MethodPost, "/v1/social/login", loginBody, &session, false); err != nil {
			var remoteErr *remoteAPIError
			if !errors.As(err, &remoteErr) || remoteErr.StatusCode != http.StatusUnauthorized {
				writeLocalError(w, http.StatusBadGateway, err.Error())
				return
			}
			if err := d.remoteJSONWithConfig(r.Context(), temporary, http.MethodPost, "/v1/social/register", registerBody, &session, false); err != nil {
				writeLocalError(w, http.StatusBadGateway, err.Error())
				return
			}
		}
	}
	temporary.SessionToken = session.Token
	temporary.UserID = session.User.ID
	temporary.LastRoomID = lastRoomID
	d.mu.Lock()
	temporary.ClientPath = d.config.ClientPath
	temporary.WintunDLL = d.config.WintunDLL
	d.config = temporary
	err = d.saveConfigLocked()
	d.mu.Unlock()
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, map[string]any{"configured": true, "user": session.User})
	go d.autoStartNetwork(context.Background())
}

func (d *Desktop) searchUsers(w http.ResponseWriter, r *http.Request) {
	var result any
	if err := d.socialJSON(r.Context(), http.MethodGet, "/v1/social/users?q="+url.QueryEscape(r.URL.Query().Get("q")), nil, &result); err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, result)
}

func (d *Desktop) friendRequest(w http.ResponseWriter, r *http.Request) {
	d.proxyAction(w, r, http.MethodPost, "/v1/social/friend-requests")
}

func (d *Desktop) friendAccept(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RequestID string `json:"request_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RequestID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodPost, "/v1/social/friend-requests/"+url.PathEscape(request.RequestID)+"/accept", map[string]any{})
}

func (d *Desktop) friendRequestRemove(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RequestID string `json:"request_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RequestID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodDelete, "/v1/social/friend-requests/"+url.PathEscape(request.RequestID), nil)
}

func (d *Desktop) friendRemove(w http.ResponseWriter, r *http.Request) {
	var request struct {
		UserID string `json:"user_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.UserID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodDelete, "/v1/social/friends/"+url.PathEscape(request.UserID), nil)
}

func (d *Desktop) createRoom(w http.ResponseWriter, r *http.Request) {
	d.proxyAction(w, r, http.MethodPost, "/v1/social/rooms")
}

func (d *Desktop) joinRoom(w http.ResponseWriter, r *http.Request) {
	d.proxyAction(w, r, http.MethodPost, "/v1/social/rooms/join")
}

func (d *Desktop) inviteFriend(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID string `json:"room_id"`
		UserID string `json:"user_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" || request.UserID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodPost, "/v1/social/rooms/"+url.PathEscape(request.RoomID)+"/invite", map[string]string{"user_id": request.UserID})
}

func (d *Desktop) removeRoomMember(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID string `json:"room_id"`
		UserID string `json:"user_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" || request.UserID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodDelete, "/v1/social/rooms/"+url.PathEscape(request.RoomID)+"/members/"+url.PathEscape(request.UserID), nil)
}

func (d *Desktop) leaveOrDeleteRoom(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID string `json:"room_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" {
		return
	}
	var result map[string]bool
	if err := d.socialJSON(r.Context(), http.MethodDelete, "/v1/social/rooms/"+url.PathEscape(request.RoomID), nil, &result); err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	d.mu.Lock()
	connected := d.network.RoomID == request.RoomID && d.network.Status != "stopped"
	d.mu.Unlock()
	if connected {
		d.stopNetworkAndWait(r.Context())
	}
	writeLocalJSON(w, http.StatusOK, result)
}

func (d *Desktop) listRoomMessages(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimSpace(r.URL.Query().Get("room_id"))
	if roomID == "" {
		writeLocalError(w, http.StatusBadRequest, "缺少房间 ID")
		return
	}
	path := "/v1/social/rooms/" + url.PathEscape(roomID) + "/messages"
	query := url.Values{}
	if after := r.URL.Query().Get("after"); after != "" {
		query.Set("after", after)
	}
	if limit := r.URL.Query().Get("limit"); limit != "" {
		query.Set("limit", limit)
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var history social.ChatHistory
	if err := d.socialJSON(r.Context(), http.MethodGet, path, nil, &history); err != nil {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		cached := d.chatHistory.List(roomID, after, limit)
		if len(cached) > 0 {
			latest := cached[len(cached)-1].Sequence
			writeLocalJSON(w, http.StatusOK, social.ChatHistory{Messages: cached, LatestSequence: latest, LocalOnly: true})
			return
		}
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	for index := range history.Messages {
		history.Messages[index] = d.decryptChatMessage(history.Messages[index])
	}
	d.cacheChatMessages(history.Messages)
	writeLocalJSON(w, http.StatusOK, history)
}

func (d *Desktop) sendRoomMessage(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID   string `json:"room_id"`
		ClientID string `json:"client_id"`
		Text     string `json:"text"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" || request.ClientID == "" || strings.TrimSpace(request.Text) == "" {
		return
	}
	snapshot, room, err := d.chatRoom(r.Context(), request.RoomID)
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	recipients := make(map[string]string, len(room.Members))
	legacyRecipients := make(map[string]string, len(room.Members))
	legacyDevices := make(map[string]string, len(room.Members))
	legacyCompatible := true
	for _, member := range room.Members {
		if member.User.ID == "" || member.DevicePublicKey == "" {
			writeLocalError(w, http.StatusConflict, "房间成员设备密钥尚未就绪，请让成员重新登录后再试")
			return
		}
		if member.DeviceID == "" {
			writeLocalError(w, http.StatusConflict, "room member device id is missing")
			return
		}
		recipients[member.DeviceID] = member.DevicePublicKey
		if previousDevice, exists := legacyDevices[member.User.ID]; exists && previousDevice != member.DeviceID {
			legacyCompatible = false
		} else {
			legacyDevices[member.User.ID] = member.DeviceID
			legacyRecipients[member.User.ID] = member.DevicePublicKey
		}
	}
	envelope, err := chatcrypto.Encrypt(room.ID, snapshot.Me.ID, request.ClientID, room.ChatKeyEpoch, request.Text, recipients)
	if err != nil {
		writeLocalError(w, http.StatusBadRequest, "无法加密消息: "+err.Error())
		return
	}
	var confirmation struct {
		Message   social.ChatMessageView `json:"message"`
		Confirmed bool                   `json:"confirmed"`
		Duplicate bool                   `json:"duplicate"`
	}
	messagePath := "/v1/social/rooms/" + url.PathEscape(request.RoomID) + "/messages"
	err = d.socialJSON(r.Context(), http.MethodPost, messagePath, map[string]any{
		"client_id": request.ClientID, "envelope": envelope,
	}, &confirmation)
	if err != nil && legacyCompatible && isLegacyChatEnvelopeMismatch(err) {
		legacyEnvelope, legacyErr := chatcrypto.Encrypt(room.ID, snapshot.Me.ID, request.ClientID, room.ChatKeyEpoch, request.Text, legacyRecipients)
		if legacyErr == nil {
			err = d.socialJSON(r.Context(), http.MethodPost, messagePath, map[string]any{
				"client_id": request.ClientID, "envelope": legacyEnvelope,
			}, &confirmation)
		}
	}
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	confirmation.Message = d.decryptChatMessageForUser(confirmation.Message, snapshot.Me.ID)
	d.cacheChatMessages([]social.ChatMessageView{confirmation.Message})
	writeLocalJSON(w, http.StatusOK, confirmation)
}

func isLegacyChatEnvelopeMismatch(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "400 bad request") && strings.Contains(message, "invalid input")
}

func (d *Desktop) markRoomRead(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID   string `json:"room_id"`
		Sequence uint64 `json:"sequence"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" {
		return
	}
	d.proxyJSON(w, r, http.MethodPost, "/v1/social/rooms/"+url.PathEscape(request.RoomID)+"/read", map[string]uint64{"sequence": request.Sequence})
}

func (d *Desktop) relayVoiceSignal(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID            string          `json:"room_id"`
		RecipientID       string          `json:"recipient_id"`
		RecipientDeviceID string          `json:"recipient_device_id,omitempty"`
		CallID            string          `json:"call_id"`
		SignalID          string          `json:"signal_id"`
		Kind              string          `json:"kind"`
		Payload           json.RawMessage `json:"payload"`
	}
	if !decodeLocalJSON(w, r, &request) {
		return
	}
	if request.RoomID == "" || request.RecipientID == "" || request.CallID == "" || request.SignalID == "" || !json.Valid(request.Payload) || len(request.Payload) == 0 || len(request.Payload) > protocol.MaxVoiceSignalBytes {
		writeLocalError(w, http.StatusBadRequest, "语音信令请求无效")
		return
	}
	snapshot, room, err := d.chatRoom(r.Context(), request.RoomID)
	if err != nil {
		writeLocalError(w, http.StatusForbidden, err.Error())
		return
	}
	status, statusErr := d.readClientStatus(request.RoomID)
	online := make(map[string]bool, len(status.Peers))
	direct := make(map[string]bool, len(status.DirectPeers))
	for _, peer := range status.Peers {
		online[peer.NodeID] = true
	}
	for _, nodeID := range status.DirectPeers {
		direct[nodeID] = true
	}
	recipientDeviceID, recipientPublicKey := "", ""
	matchingMembers := make([]social.RoomMemberView, 0)
	for _, member := range room.Members {
		if member.User.ID == request.RecipientID && (request.RecipientDeviceID == "" || member.DeviceID == request.RecipientDeviceID) {
			matchingMembers = append(matchingMembers, member)
		}
	}
	if statusErr != nil && len(matchingMembers) == 1 {
		recipientDeviceID, recipientPublicKey = matchingMembers[0].DeviceID, matchingMembers[0].DevicePublicKey
	}
	for pass := 0; pass < 2 && recipientDeviceID == ""; pass++ {
		for _, member := range matchingMembers {
			if !online[member.DeviceID] {
				continue
			}
			if pass == 0 && !direct[member.DeviceID] {
				continue
			}
			recipientDeviceID, recipientPublicKey = member.DeviceID, member.DevicePublicKey
			break
		}
	}
	if recipientPublicKey == "" || request.RecipientID == snapshot.Me.ID {
		writeLocalError(w, http.StatusBadRequest, "语音接收者不是当前房间成员或缺少设备密钥")
		return
	}
	identity, err := device.LoadOrCreate(filepath.Join(d.configDir, "identity.json"))
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, "无法读取本机语音身份")
		return
	}
	envelope, err := voicecrypto.Encrypt(identity.PrivateKey(), recipientPublicKey, request.RoomID, snapshot.Me.ID, request.RecipientID, request.CallID, request.SignalID, request.Kind, request.Payload)
	if err != nil {
		writeLocalError(w, http.StatusBadRequest, "语音信令无效")
		return
	}
	var confirmation map[string]any
	err = d.socialJSON(r.Context(), http.MethodPost, "/v1/social/rooms/"+url.PathEscape(request.RoomID)+"/voice-signals", map[string]any{
		"recipient_id": request.RecipientID, "recipient_device_id": recipientDeviceID, "call_id": request.CallID, "signal_id": request.SignalID,
		"kind": request.Kind, "envelope": envelope,
	}, &confirmation)
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusAccepted, confirmation)
}

func (d *Desktop) events(local *websocket.Conn) {
	d.mu.Lock()
	config := d.config
	d.mu.Unlock()
	if config.SessionToken == "" {
		_ = local.Close()
		return
	}
	coordinator, err := url.Parse(config.CoordinatorURL)
	if err != nil {
		_ = local.Close()
		return
	}
	if coordinator.Scheme == "https" {
		coordinator.Scheme = "wss"
	} else {
		coordinator.Scheme = "ws"
	}
	coordinator.Path = "/v1/social/events"
	coordinator.RawQuery = ""
	upstreamConfig, err := websocket.NewConfig(coordinator.String(), strings.TrimRight(config.CoordinatorURL, "/"))
	if err != nil {
		_ = local.Close()
		return
	}
	upstreamConfig.Header.Set("Authorization", "Bearer "+config.SessionToken)
	upstream, err := websocket.DialConfig(upstreamConfig)
	if err != nil {
		_ = local.Close()
		return
	}
	defer upstream.Close()
	local.PayloadType = websocket.TextFrame
	for {
		var event social.Event
		if err := websocket.JSON.Receive(upstream, &event); err != nil {
			return
		}
		if event.Message != nil {
			decrypted := d.decryptChatMessage(*event.Message)
			event.Message = &decrypted
			d.cacheChatMessages([]social.ChatMessageView{decrypted})
		}
		if event.Transfer != nil {
			d.applyFileEvent(*event.Transfer)
			d.scheduleAutomaticFileAccept(*event.Transfer)
			public := event.Transfer
			public.AccessToken = ""
			event.Transfer = public
		}
		if event.Voice != nil {
			if err := d.decryptVoiceSignal(event.Voice); err != nil {
				d.logger.Printf("drop invalid encrypted voice signal %s: %v", event.ID, err)
				continue
			}
		}
		_ = local.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := websocket.JSON.Send(local, event); err != nil {
			return
		}
	}
}

func (d *Desktop) decryptVoiceSignal(signal *social.VoiceSignalView) error {
	if signal == nil || signal.Envelope == nil || signal.SenderDevicePublicKey == "" {
		return voicecrypto.ErrInvalidEnvelope
	}
	d.mu.Lock()
	recipientID := d.config.UserID
	d.mu.Unlock()
	identity, err := device.LoadOrCreate(filepath.Join(d.configDir, "identity.json"))
	if err != nil {
		return err
	}
	if signal.RecipientDeviceID != "" && signal.RecipientDeviceID != identity.NodeID() {
		return errors.New("voice signal targets another account device")
	}
	payload, err := voicecrypto.Decrypt(identity.PrivateKey(), signal.SenderDevicePublicKey, signal.RoomID, signal.Sender.ID, recipientID, signal.CallID, signal.ID, signal.Kind, *signal.Envelope)
	if err != nil || !json.Valid(payload) {
		return voicecrypto.ErrInvalidEnvelope
	}
	signal.Payload = append(json.RawMessage(nil), payload...)
	signal.Envelope = nil
	signal.SenderDevicePublicKey = ""
	return nil
}

func (d *Desktop) chatRoom(ctx context.Context, roomID string) (social.Snapshot, social.RoomView, error) {
	var snapshot social.Snapshot
	if err := d.socialJSON(ctx, http.MethodGet, "/v1/social/snapshot", nil, &snapshot); err != nil {
		return social.Snapshot{}, social.RoomView{}, err
	}
	d.rememberUserID(snapshot.Me.ID)
	for _, room := range snapshot.Rooms {
		if room.ID == roomID {
			return snapshot, room, nil
		}
	}
	return social.Snapshot{}, social.RoomView{}, errors.New("你不是该房间成员")
}

func (d *Desktop) decryptChatMessage(message social.ChatMessageView) social.ChatMessageView {
	d.mu.Lock()
	userID := d.config.UserID
	d.mu.Unlock()
	return d.decryptChatMessageForUser(message, userID)
}

func (d *Desktop) decryptChatMessageForUser(message social.ChatMessageView, userID string) social.ChatMessageView {
	if message.Envelope == nil {
		return message
	}
	identity, err := device.LoadOrCreate(filepath.Join(d.configDir, "identity.json"))
	if err == nil {
		message.Text, err = chatcrypto.Decrypt(identity.PrivateKey(), identity.NodeID(), message.RoomID, message.Sender.ID, message.ClientID, *message.Envelope)
		if errors.Is(err, chatcrypto.ErrRecipientMissing) {
			// Messages created before multi-device accounts keyed recipients by user ID.
			message.Text, err = chatcrypto.Decrypt(identity.PrivateKey(), userID, message.RoomID, message.Sender.ID, message.ClientID, *message.Envelope)
		}
	}
	message.Envelope = nil
	if err != nil {
		message.Text = "[无法解密：消息密钥不可用或内容已损坏]"
		message.DecryptionFailed = true
	}
	return message
}

func (d *Desktop) cacheChatMessages(messages []social.ChatMessageView) {
	if d.chatHistory == nil {
		return
	}
	if err := d.chatHistory.Merge(messages); err != nil && d.logger != nil {
		d.logger.Printf("save encrypted local chat history: %v", err)
	}
}

func (d *Desktop) rememberUserID(userID string) {
	if userID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.config.UserID == userID {
		return
	}
	d.config.UserID = userID
	if err := d.saveConfigLocked(); err != nil && d.logger != nil {
		d.logger.Printf("save user identity: %v", err)
	}
}

func (d *Desktop) proxyAction(w http.ResponseWriter, r *http.Request, method, path string) {
	var payload any
	if !decodeLocalJSON(w, r, &payload) {
		return
	}
	d.proxyJSON(w, r, method, path, payload)
}

func (d *Desktop) proxyJSON(w http.ResponseWriter, r *http.Request, method, path string, payload any) {
	var result any
	if err := d.socialJSON(r.Context(), method, path, payload, &result); err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, result)
}

func (d *Desktop) connectNetwork(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID string `json:"room_id"`
	}
	if !decodeLocalJSON(w, r, &request) {
		return
	}
	if request.RoomID != "" {
		var snapshot social.Snapshot
		if err := d.socialJSON(r.Context(), http.MethodGet, "/v1/social/snapshot", nil, &snapshot); err != nil {
			writeLocalError(w, http.StatusBadGateway, err.Error())
			return
		}
		member := false
		for index := range snapshot.Rooms {
			if snapshot.Rooms[index].ID == request.RoomID {
				member = true
				break
			}
		}
		if !member {
			writeLocalError(w, http.StatusForbidden, "你不是该房间成员")
			return
		}
		d.rememberLastRoom(request.RoomID)
	}
	if err := d.startNetwork(r.Context()); err != nil {
		writeLocalError(w, http.StatusConflict, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

func (d *Desktop) rememberLastRoom(roomID string) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.config.LastRoomID == roomID {
		return
	}
	d.config.LastRoomID = roomID
	if err := d.saveConfigLocked(); err != nil && d.logger != nil {
		d.logger.Printf("save last active room: %v", err)
	}
}

func (d *Desktop) autoStartNetwork(parent context.Context) {
	d.mu.Lock()
	if d.config.SessionToken == "" || d.command != nil {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()

	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if err := d.startNetwork(ctx); err != nil {
		d.mu.Lock()
		if d.command == nil {
			d.network = NetworkState{
				Status: "error", RoomID: protocol.GlobalNetworkID, RoomName: "全局虚拟网络",
				LastError: err.Error(), Logs: []string{"应用启动网络失败: " + err.Error()},
			}
		}
		d.mu.Unlock()
	}
}

func preferredRoom(rooms []social.RoomView, preferredRoomID string) (social.RoomView, bool) {
	for _, room := range rooms {
		if room.ID == preferredRoomID {
			return room, true
		}
	}
	if len(rooms) == 0 {
		return social.RoomView{}, false
	}
	return rooms[0], true
}

func (d *Desktop) disconnectNetwork(w http.ResponseWriter, r *http.Request) {
	if err := d.stopNetworkAndWait(r.Context()); err != nil {
		writeLocalError(w, http.StatusGatewayTimeout, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, map[string]bool{"stopped": true})
}

func (d *Desktop) repairNetwork(w http.ResponseWriter, r *http.Request) {
	result, err := d.repairWintun(r.Context())
	if err != nil {
		writeLocalError(w, http.StatusConflict, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, result)
}

func (d *Desktop) releaseNetworkForUI(w http.ResponseWriter, _ *http.Request) {
	d.stopNetwork()
	writeLocalJSON(w, http.StatusOK, map[string]bool{"retained_by_service": false})
}

func (d *Desktop) startNetwork(ctx context.Context) error {
	d.launchMu.Lock()
	defer d.launchMu.Unlock()
	return d.startNetworkLocked(ctx)
}

func (d *Desktop) startNetworkLocked(ctx context.Context) error {
	d.mu.Lock()
	if d.command != nil {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()
	identity, err := device.LoadOrCreate(filepath.Join(d.configDir, "identity.json"))
	if err != nil {
		return fmt.Errorf("读取设备身份失败: %w", err)
	}
	signedTicket, ticketSupported, err := d.issueNetworkTicket(ctx, identity.NodeID(), identity.PublicKey())
	if err != nil {
		return err
	}
	ticketFile := filepath.Join(d.configDir, "network-ticket.txt")
	_ = os.Remove(ticketFile)
	if ticketSupported {
		if err := writeRoomTicket(ticketFile, signedTicket.Token); err != nil {
			return fmt.Errorf("保存全局网络票据失败: %w", err)
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.command != nil {
		return nil
	}
	clientPath, wintunDLL, err := d.resolveRuntimeLocked()
	if err != nil {
		return err
	}
	d.stopFile = filepath.Join(d.configDir, "client.stop")
	_ = os.Remove(d.stopFile)
	d.statusFile = filepath.Join(d.configDir, "network-status.json")
	_ = os.Remove(d.statusFile)
	args := []string{
		"-coordinator", d.config.CoordinatorURL, "-room", protocol.GlobalNetworkID,
		"-name", d.config.DisplayName, "-state", filepath.Join(d.configDir, "identity.json"),
		"-tun", "-tun-name", d.config.TunName,
		"-wintun-dll", wintunDLL, "-stop-file", d.stopFile,
		"-status-file", d.statusFile,
	}
	accessMode := "legacy-token"
	if ticketSupported {
		args = append(args, "-ticket-file", ticketFile)
		accessMode = "scoped-ticket"
	} else {
		args = append(args, "-token", d.config.DeploymentToken)
	}
	if d.config.STUN != "" {
		args = append(args, "-stun", d.config.STUN)
	}
	if d.config.Relay != "" {
		args = append(args, "-relay", d.config.Relay)
	}
	command := exec.Command(clientPath, args...)
	configureChildProcess(command)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return fmt.Errorf("启动网络核心失败: %w", err)
	}
	d.command = command
	d.ticketFile = ticketFile
	d.directPeers = make(map[string]struct{})
	logs := []string{"正在启动加密网络…"}
	if ticketSupported {
		logs = append(logs, "已启用短期签名全局网络票据")
	} else {
		logs = append(logs, "服务器未启用网络票据，使用兼容口令模式")
	}
	d.network = NetworkState{Status: "starting", RoomID: protocol.GlobalNetworkID, RoomName: "全局虚拟网络", StartedAt: time.Now(), AccessMode: accessMode, Logs: logs}
	go d.scanClient(stdout)
	go d.scanClient(stderr)
	go d.waitClient(command)
	if ticketSupported {
		go d.refreshNetworkTicket(command, identity.NodeID(), identity.PublicKey(), signedTicket.ExpiresAt)
	}
	return nil
}

func (d *Desktop) repairWintun(parent context.Context) (WintunRepairResult, error) {
	ctx, cancel := context.WithTimeout(parent, 28*time.Second)
	defer cancel()
	d.launchMu.Lock()
	defer d.launchMu.Unlock()

	if err := d.stopNetworkAndWait(ctx); err != nil {
		return WintunRepairResult{}, err
	}
	d.mu.Lock()
	d.network.Status = "repairing"
	d.network.LastError = ""
	d.network.Logs = append(d.network.Logs, "正在修复 VirtualLAN 虚拟网卡…", "正在检查固定网卡身份、Wintun 驱动和数据环")
	clientPath, wintunDLL, runtimeErr := d.resolveRuntimeLocked()
	adapterName := strings.TrimSpace(d.config.TunName)
	shouldRestart := d.config.SessionToken != ""
	runner := d.repairRunner
	d.mu.Unlock()
	if runtimeErr != nil {
		d.recordWintunRepairFailure(runtimeErr)
		return WintunRepairResult{}, runtimeErr
	}
	if runner == nil {
		err := errors.New("Wintun 修复程序未初始化")
		d.recordWintunRepairFailure(err)
		return WintunRepairResult{}, err
	}
	result, err := runner(ctx, clientPath, wintunDLL, adapterName)
	if err != nil {
		d.recordWintunRepairFailure(err)
		return result, err
	}
	d.mu.Lock()
	d.network.Logs = append(d.network.Logs,
		fmt.Sprintf("Wintun 修复检查通过: adapter=%s interface=%d driver=%s removed_ipv4=%d", result.AdapterName, result.InterfaceIndex, result.DriverVersion, result.RemovedIPv4),
	)
	if !result.StableIdentity {
		d.network.Logs = append(d.network.Logs, "检测到旧版随机网卡身份；当前网卡可用，新建网卡时将自动切换到固定 GUID")
	}
	d.network.Status = "stopped"
	d.mu.Unlock()
	if shouldRestart {
		if err := d.startNetworkLocked(ctx); err != nil {
			d.recordWintunRepairFailure(fmt.Errorf("修复成功但恢复网络失败: %w", err))
			return result, fmt.Errorf("修复成功但恢复网络失败: %w", err)
		}
		result.Restarted = true
	}
	return result, nil
}

func (d *Desktop) recordWintunRepairFailure(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.network.Status = "error"
	d.network.LastError = err.Error()
	d.network.Logs = append(d.network.Logs, "VirtualLAN 虚拟网卡修复失败: "+err.Error())
}

func runWintunRepairCommand(ctx context.Context, clientPath, wintunDLL, adapterName string) (WintunRepairResult, error) {
	command := exec.CommandContext(ctx, clientPath,
		"-repair-wintun", "-wintun-dll", wintunDLL, "-tun-name", adapterName,
	)
	configureChildProcess(command)
	output, err := command.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return WintunRepairResult{}, fmt.Errorf("Wintun 修复检查失败: %s", message)
	}
	var result WintunRepairResult
	if err := json.Unmarshal(bytes.TrimSpace(output), &result); err != nil {
		return WintunRepairResult{}, fmt.Errorf("解析 Wintun 修复结果失败: %w", err)
	}
	if result.AdapterName == "" || result.InterfaceIndex == 0 || result.DriverVersion == "" {
		return result, errors.New("Wintun 修复程序返回了不完整的网卡信息")
	}
	return result, nil
}

func (d *Desktop) scanClient(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() {
		line := scanner.Text()
		d.mu.Lock()
		becameConnected := false
		d.network.Logs = append(d.network.Logs, line)
		if len(d.network.Logs) > 120 {
			d.network.Logs = append([]string(nil), d.network.Logs[len(d.network.Logs)-120:]...)
		}
		if strings.Contains(line, "WireGuard ready:") {
			d.network.Status = "connected"
			d.network.LastError = ""
			becameConnected = true
		}
		if strings.Contains(line, "start virtual adapter:") {
			if len(d.directPeers) > 0 {
				d.network.Status = "transport_only"
			} else {
				d.network.Status = "error"
			}
			d.network.LastError = line
		}
		if match := virtualIPPattern.FindStringSubmatch(line); len(match) == 2 {
			d.network.VirtualIP = match[1]
		}
		if match := directPathUpPattern.FindStringSubmatch(line); len(match) == 3 {
			d.directPeers[match[1]] = struct{}{}
			if d.network.DirectEndpoints == nil {
				d.network.DirectEndpoints = make(map[string]string)
			}
			d.network.DirectEndpoints[match[1]] = match[2]
			d.network.DirectPeers = len(d.directPeers)
			if d.network.Status != "connected" && d.network.Status != "stopping" {
				d.network.Status = "transport_only"
			}
		}
		if match := directPathDownPattern.FindStringSubmatch(line); len(match) == 2 {
			delete(d.directPeers, match[1])
			delete(d.network.DirectEndpoints, match[1])
			d.network.DirectPeers = len(d.directPeers)
			if d.network.Status == "transport_only" && len(d.directPeers) == 0 {
				d.network.Status = "error"
			}
		}
		d.mu.Unlock()
		if becameConnected {
			go d.restoreFileOffers("")
		}
	}
}

func (d *Desktop) waitClient(command *exec.Cmd) {
	err := command.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.command != command {
		return
	}
	d.command = nil
	ticketFile := d.ticketFile
	d.ticketFile = ""
	d.directPeers = make(map[string]struct{})
	d.network.DirectPeers = 0
	d.network.DirectEndpoints = nil
	unexpected := err != nil && d.network.Status != "stopping"
	if unexpected {
		d.network.LastError = err.Error()
		d.network.Status = "error"
		d.network.Logs = append(d.network.Logs, "网络核心异常退出: "+err.Error())
	} else {
		d.network.Status = "stopped"
		d.network.Logs = append(d.network.Logs, "网络连接已停止")
	}
	_ = os.Remove(d.stopFile)
	_ = os.Remove(ticketFile)
	_ = os.Remove(d.statusFile)
}

func (d *Desktop) stopNetwork() {
	d.mu.Lock()
	command := d.command
	stopFile := d.stopFile
	if command == nil {
		d.mu.Unlock()
		d.pauseFileTransfersForNetwork()
		return
	}
	d.network.Status = "stopping"
	d.network.Logs = append(d.network.Logs, "正在安全断开…")
	d.mu.Unlock()
	d.pauseFileTransfersForNetwork()
	_ = os.WriteFile(stopFile, []byte("stop"), 0o600)
	go func() {
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		<-timer.C
		d.mu.Lock()
		stillRunning := d.command == command
		d.mu.Unlock()
		if stillRunning && command.Process != nil {
			_ = command.Process.Kill()
		}
	}()
}

func (d *Desktop) stopNetworkAndWait(parent context.Context) error {
	d.stopNetwork()
	ctx, cancel := context.WithTimeout(parent, 7*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		d.mu.Lock()
		stopped := d.command == nil
		d.mu.Unlock()
		if stopped {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("等待网络核心停止超时；请从设置页查看网络日志")
		case <-ticker.C:
		}
	}
}

func (d *Desktop) resolveRuntimeLocked() (string, string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	executableDir := filepath.Dir(executable)
	clientPath := d.resolveClientPathLocked(executableDir)
	dllCandidates := []string{
		d.config.WintunDLL, filepath.Join(executableDir, "wintun.dll"),
		filepath.Clean(filepath.Join(executableDir, "..", "third_party", "wintun", "wintun.dll")),
		filepath.Clean(filepath.Join(executableDir, "..", "third_party", "wintun", "bin", "amd64", "wintun.dll")),
	}
	wintunDLL := firstFile(dllCandidates)
	if clientPath == "" {
		return "", "", errors.New("找不到 client.exe，请重新构建或在设置中指定")
	}
	if wintunDLL == "" {
		return "", "", errors.New("找不到有效的 wintun.dll")
	}
	return clientPath, wintunDLL, nil
}

func (d *Desktop) resolveClientPathLocked(executableDir string) string {
	if executableDir == "" {
		if executable, err := os.Executable(); err == nil {
			executableDir = filepath.Dir(executable)
		}
	}
	return firstFile([]string{d.config.ClientPath, filepath.Join(executableDir, "client.exe"), filepath.Join(executableDir, "client")})
}

func firstFile(candidates []string) string {
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		info, err := os.Stat(absolute)
		if err == nil && !info.IsDir() {
			return absolute
		}
	}
	return ""
}

func (d *Desktop) issueRoomTicket(ctx context.Context, roomID, nodeID, publicKey string) (ticket.Signed, bool, error) {
	d.mu.Lock()
	credential := d.config.Credential
	d.mu.Unlock()
	var signed ticket.Signed
	err := d.socialJSON(ctx, http.MethodPost, "/v1/social/rooms/"+url.PathEscape(roomID)+"/ticket", map[string]string{
		"node_id": nodeID, "public_key": publicKey, "credential": credential,
	}, &signed)
	if err == nil {
		if signed.Token == "" || signed.ExpiresAt.IsZero() {
			return ticket.Signed{}, false, errors.New("服务器返回了无效的房间票据")
		}
		return signed, true, nil
	}
	var remoteErr *remoteAPIError
	if errors.As(err, &remoteErr) && (remoteErr.StatusCode == http.StatusNotFound || remoteErr.StatusCode == http.StatusNotImplemented) {
		return ticket.Signed{}, false, nil
	}
	return ticket.Signed{}, false, fmt.Errorf("申请房间访问票据失败: %w", err)
}

func (d *Desktop) issueNetworkTicket(ctx context.Context, nodeID, publicKey string) (ticket.Signed, bool, error) {
	d.mu.Lock()
	credential := d.config.Credential
	d.mu.Unlock()
	var signed ticket.Signed
	err := d.socialJSON(ctx, http.MethodPost, "/v1/social/network/ticket", map[string]string{
		"node_id": nodeID, "public_key": publicKey, "credential": credential,
	}, &signed)
	if err == nil {
		if signed.Token == "" || signed.ExpiresAt.IsZero() {
			return ticket.Signed{}, false, errors.New("服务器返回了无效的全局网络票据")
		}
		return signed, true, nil
	}
	var remoteErr *remoteAPIError
	if errors.As(err, &remoteErr) && remoteErr.StatusCode == http.StatusNotImplemented {
		return ticket.Signed{}, false, nil
	}
	if errors.As(err, &remoteErr) && remoteErr.StatusCode == http.StatusNotFound {
		return ticket.Signed{}, false, errors.New("协调服务器版本过旧，不支持全局虚拟网络，请先更新服务器")
	}
	return ticket.Signed{}, false, fmt.Errorf("申请全局网络票据失败: %w", err)
}

func (d *Desktop) refreshNetworkTicket(command *exec.Cmd, nodeID, publicKey string, expiresAt time.Time) {
	renewAt := roomTicketRenewalTime(expiresAt)
	for {
		d.mu.Lock()
		running := d.command == command
		d.mu.Unlock()
		if !running {
			return
		}
		delay := 15 * time.Second
		untilRenewal := time.Until(renewAt)
		if untilRenewal > 0 && untilRenewal < delay {
			delay = untilRenewal
		}
		if untilRenewal <= 0 {
			delay = 0
		}
		timer := time.NewTimer(delay)
		<-timer.C
		timer.Stop()

		if time.Now().Before(renewAt) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		signed, supported, err := d.issueNetworkTicket(ctx, nodeID, publicKey)
		cancel()
		if err != nil || !supported {
			message := "全局网络票据续期失败"
			if err != nil {
				message += ": " + err.Error()
			}
			d.appendCommandLog(command, message)
			renewAt = time.Now().Add(15 * time.Second)
			continue
		}
		d.mu.Lock()
		if d.command != command {
			d.mu.Unlock()
			return
		}
		err = writeRoomTicket(d.ticketFile, signed.Token)
		if err == nil {
			d.network.Logs = append(d.network.Logs, "全局网络票据已自动续期")
			if len(d.network.Logs) > 120 {
				d.network.Logs = append([]string(nil), d.network.Logs[len(d.network.Logs)-120:]...)
			}
		}
		d.mu.Unlock()
		if err != nil {
			d.appendCommandLog(command, "写入续期全局网络票据失败: "+err.Error())
			renewAt = time.Now().Add(15 * time.Second)
			continue
		}
		expiresAt = signed.ExpiresAt
		renewAt = roomTicketRenewalTime(expiresAt)
	}
}

func roomTicketRenewalTime(expiresAt time.Time) time.Time {
	remaining := time.Until(expiresAt)
	if remaining <= 0 {
		return time.Now()
	}
	margin := 2 * time.Minute
	if third := remaining / 3; third < margin {
		margin = third
	}
	return expiresAt.Add(-margin)
}

func (d *Desktop) appendCommandLog(command *exec.Cmd, message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.command != command {
		return
	}
	d.network.Logs = append(d.network.Logs, message)
	if len(d.network.Logs) > 120 {
		d.network.Logs = append([]string(nil), d.network.Logs[len(d.network.Logs)-120:]...)
	}
}

func writeRoomTicket(path, value string) error {
	if path == "" || value == "" {
		return errors.New("room ticket path and value are required")
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".room-ticket-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(value); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}

func (d *Desktop) socialJSON(ctx context.Context, method, path string, body, result any) error {
	d.mu.Lock()
	config := d.config
	d.mu.Unlock()
	return d.remoteJSONWithConfig(ctx, config, method, path, body, result, true)
}

func (d *Desktop) remoteJSONWithConfig(ctx context.Context, config Config, method, path string, body, result any, authenticated bool) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(config.CoordinatorURL, "/")+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Virtual-LAN-Token", config.DeploymentToken)
	if authenticated {
		if config.SessionToken == "" {
			return errors.New("尚未登录")
		}
		request.Header.Set("Authorization", "Bearer "+config.SessionToken)
	}
	response, err := d.http.Do(request)
	if err != nil {
		return fmt.Errorf("无法连接协调服务器: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var apiError struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &apiError)
		if apiError.Error == "" {
			apiError.Error = strings.TrimSpace(string(data))
		}
		return &remoteAPIError{StatusCode: response.StatusCode, Status: response.Status, Message: apiError.Error}
	}
	if result != nil && len(data) > 0 {
		if err := json.Unmarshal(data, result); err != nil {
			return fmt.Errorf("解析服务器响应: %w", err)
		}
	}
	return nil
}

type remoteAPIError struct {
	StatusCode int
	Status     string
	Message    string
}

func (e *remoteAPIError) Error() string {
	return fmt.Sprintf("服务器返回 %s: %s", e.Status, e.Message)
}

func (d *Desktop) stateSnapshot() (Config, NetworkState) {
	d.mu.Lock()
	config := d.config
	network := d.network
	network.Logs = append([]string(nil), d.network.Logs...)
	network.DirectEndpoints = copyStringMap(d.network.DirectEndpoints)
	network.RelayPaths = append([]protocol.RelayPathStatus(nil), d.network.RelayPaths...)
	network.ICEPaths = append([]protocol.ICEPathStatus(nil), d.network.ICEPaths...)
	statusPath := d.statusFile
	d.mu.Unlock()
	network.Peers = []NetworkPeerState{}
	if (network.Status == "connected" || network.Status == "transport_only") && statusPath != "" {
		if encoded, err := os.ReadFile(statusPath); err == nil {
			var status protocol.ClientStatus
			if json.Unmarshal(encoded, &status) == nil && status.RoomID == network.RoomID && time.Since(status.UpdatedAt) <= 8*time.Second {
				network.DirectEndpoints = copyStringMap(status.DirectEndpoints)
				network.DirectPeers = len(status.DirectPeers)
				direct := make(map[string]struct{}, len(status.DirectPeers))
				for _, nodeID := range status.DirectPeers {
					direct[nodeID] = struct{}{}
				}
				network.RelayAvailable = status.RelayAvailable
				network.UDPRelayReady = status.UDPRelayReady
				network.QUICRelayReady = status.QUICRelayReady
				network.WSSRelayReady = status.WSSRelayReady
				network.SelectedRelay = status.SelectedRelay
				network.RelayPaths = append([]protocol.RelayPathStatus(nil), status.RelayPaths...)
				network.ICEPaths = append([]protocol.ICEPathStatus(nil), status.ICEPaths...)
				network.PortMapping = status.PortMapping
				network.NetworkPolicy = status.NetworkPolicy
				network.MinecraftLANReady = status.MinecraftLANReady
				network.GameProfiles = append([]protocol.GameProfileStatus(nil), status.GameProfiles...)
				for _, peer := range status.Peers {
					path := status.PeerPaths[peer.NodeID]
					if path == "" {
						path = protocol.PeerPathOffline
						if _, ok := direct[peer.NodeID]; ok {
							path = protocol.PeerPathP2P
						} else if status.UDPRelayReady {
							path = protocol.PeerPathUDPRelay
						} else if status.QUICRelayReady {
							path = protocol.PeerPathQUICRelay
						} else if status.WSSRelayReady {
							path = protocol.PeerPathWSSRelay
						} else if status.RelayAvailable {
							path = protocol.PeerPathWSSRelay
						}
					}
					network.Peers = append(network.Peers, NetworkPeerState{NodeID: peer.NodeID, Name: peer.Name, VirtualIP: peer.VirtualIP, Path: path, Online: path != protocol.PeerPathOffline})
				}
			}
		}
	}
	return config, network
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

func publicConfig(config Config) PublicConfig {
	return PublicConfig{CoordinatorURL: config.CoordinatorURL, STUN: config.STUN, Relay: config.Relay, Username: config.Username, DisplayName: config.DisplayName, TunName: config.TunName}
}

func (d *Desktop) saveConfigLocked() error {
	data, err := json.MarshalIndent(d.config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(d.configPath, data, 0o600)
}

func applyPackagedNetworkDefaults(config *Config) bool {
	if config == nil {
		return false
	}
	changed := migrateKnownValue(&config.CoordinatorURL, defaultCoordinatorURL,
		"", "http://127.0.0.1:8080", "http://localhost:8080")
	changed = migrateKnownValue(&config.STUN, defaultSTUNServers,
		"", "127.0.0.1:3478", "localhost:3478", "38.76.183.75:3478", "node.shuan.space:3478") || changed
	changed = migrateKnownValue(&config.Relay, defaultRelayAddress,
		"", "127.0.0.1:3479", "localhost:3479", "node.shuan.space:3479", "38.76.183.75:3479") || changed
	trimmedTunName := strings.TrimSpace(config.TunName)
	if trimmedTunName == "" {
		trimmedTunName = "VirtualLAN"
	}
	if config.TunName != trimmedTunName {
		config.TunName = trimmedTunName
		changed = true
	}
	return changed
}

func migrateKnownValue(target *string, packaged string, legacy ...string) bool {
	current := strings.TrimSpace(*target)
	for _, value := range legacy {
		if strings.EqualFold(current, value) {
			if *target == packaged {
				return false
			}
			*target = packaged
			return true
		}
	}
	if *target != current {
		*target = current
		return true
	}
	return false
}

func applicationConfigDir() (string, error) {
	directory, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, "virtual-lan"), nil
}

func newCredential() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeLocalJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeLocalError(w, http.StatusBadRequest, "请求格式错误")
		return false
	}
	return true
}

func writeLocalJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeLocalError(w http.ResponseWriter, status int, message string) {
	writeLocalJSON(w, status, map[string]string{"error": message})
}
