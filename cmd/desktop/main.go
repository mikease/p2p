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
	defaultSTUNServers    = "node.shuan.space:3478,stun.l.google.com:19302,global.stun.twilio.com:3478"
	defaultRelayAddress   = "udp://node.shuan.space:3479?id=server-103-udp&region=primary,quic://node.shuan.space:3480?id=server-103-quic&region=primary,wss://shuan.space/v1/relay?id=server-103-wss&region=primary"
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
				d.invalidateSession("ç™»å½•ä¼šè¯å·²å¤±æ•ˆï¼Œæ­£åœ¨æ–­å¼€ç½‘ç»œ")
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
	×otâÚ$z{-®éÜj×2Â.{Ù{¹Î‹ùîhê^[{.XÎjÚ"" —Ð •òÒ÷2å&VÖ÷fR†Bç7F÷f–ÆR •òÒ÷2å&VÖ÷fR‡F–6¶WDf–ÆR •òÒ÷2å&VÖ÷fR†Bç7FGW4f–ÆR§Ð ¦gVæ2†B¤FW6·F÷’7F÷æWGv÷&²‚’° –Bæ×RäÆö6²‚ –6öÖÖæB£ÒBæ6öÖÖæ@ —7F÷f–ÆR£ÒBç7F÷f–ÆP ––b6öÖÖæBÓÒæ–Â° –Bæ×RåVæÆö6²‚ –BçW6Tf–ÆUG&ç6fW'4f÷$æWGv÷&²‚ —&WGW&à —Ð –BææWGv÷&²å7FGW2Ò'7F÷–ær  –BææWGv÷&²äÆöw2ÒVæB†BææWGv÷&²äÆöw2Â.jÚ>YÊŽZèžXZŽijÞ[È(
b" –Bæ×RåVæÆö6²‚ –BçW6Tf–ÆUG&ç6fW'4f÷$æWGv÷&²‚ •òÒ÷2åw&—FTf–ÆR‡7F÷f–ÆRÂµÖ'—FR‚'7F÷"’Âóc –vògVæ2‚’° —F–ÖW"£ÒF–ÖRäæWuF–ÖW"ƒB¢F–ÖRå6V6öæB –FVfW"F–ÖW"å7F÷‚ “Â×F–ÖW"ä0 –Bæ×RäÆö6²‚ —7F–ÆÅ'Vææ–ær£ÒBæ6öÖÖæBÓÒ6öÖÖæ@ –Bæ×RåVæÆö6²‚ ––b7F–ÆÅ'Vææ–ærbb6öÖÖæBå&ö6W72Òæ–Â° •òÒ6öÖÖæBå&ö6W72ä¶–ÆÂ‚ —Ð —Ò‚§Ð ¦gVæ2†B¤FW6·F÷’7F÷æWGv÷&´æEv—B‡&VçB6öçFW‡Bä6öçFW‡B’W'&÷"° –Bç7F÷æWGv÷&²‚ –7G‚Â6æ6VÂ£Ò6öçFW‡Båv—F…F–ÖV÷WB‡&VçBÂr§F–ÖRå6V6öæB –FVfW"6æ6VÂ‚ —F–6¶W"£ÒF–ÖRäæWuF–6¶W"ƒ¢F–ÖRäÖ–ÆÆ—6V6öæB –FVfW"F–6¶W"å7F÷‚ –f÷"° –Bæ×RäÆö6²‚ —7F÷VB£ÒBæ6öÖÖæBÓÒæ–À –Bæ×RåVæÆö6²‚ ––b7F÷VB° —&WGW&âæ–À —Ð —6VÆV7B° –66RÂÖ7G‚äFöæR‚“  —&WGW&âW'&÷'2äæWr‚.zØž[è^{Ù{¹ÎjŽ[ø>XÎjÚ.‹h^i{nûÉ¾Šû~K¸îŠëî{Úîš^iú^yÈ¾{Ù{¹Îiz^[ùr" –66RÂ×F–6¶W"ä3  —Ð —Ð§Ð ¦gVæ2†B¤FW6·F÷’&W6öÇfU'VçF–ÖTÆö6¶VB‚’‡7G&–ærÂ7G&–ærÂW'&÷"’° –W†V7WF&ÆRÂW'"£Ò÷2äW†V7WF&ÆR‚ ––bW'"Òæ–Â° —&WGW&â""Â""ÂW'  —Ð –W†V7WF&ÆTF—"£Òf–ÆWF‚äF—"†W†V7WF&ÆR –6Æ–VçEF‚£ÒBç&W6öÇfT6Æ–VçEF„Æö6¶VB†W†V7WF&ÆTF—" –FÆÄ6æF–FFW2£Òµ×7G&–æw° –Bæ6öæf–råv–çGVäDÄÂÂf–ÆWF‚ä¦ö–â†W†V7WF&ÆTF—"Â'v–çGVâæFÆÂ"’À –f–ÆWF‚ä6ÆVâ†f–ÆWF‚ä¦ö–â†W†V7WF&ÆTF—"Â"ââ"Â'F†—&E÷'G’"Â'v–çGVâ"Â'v–çGVâæFÆÂ"’’À –f–ÆWF‚ä6ÆVâ†f–ÆWF‚ä¦ö–â†W†V7WF&ÆTF—"Â"ââ"Â'F†—&E÷'G’"Â'v–çGVâ"Â&&–â"Â&ÖCcB"Â'v–çGVâæFÆÂ"’’À —Ð —v–çGVäDÄÂ£Òf—'7Df–ÆR†FÆÄ6æF–FFW2 ––b6Æ–VçEF‚ÓÒ""° —&WGW&â""Â""ÂW'&÷'2äæWr‚.h›îKˆÞX‹6Æ–VçBæW†^ûÈÎŠû~˜xÞikièN[»®h‰nYÊŽŠëî{ÚîKŠÞhÈ~Zé¢" —Ð ––bv–çGVäDÄÂÓÒ""° —&WGW&â""Â""ÂW'&÷'2äæWr‚.h›îKˆÞX‹iÈžiXŽy¨Bv–çGVâæFÆÂ" —Ð —&WGW&â6Æ–VçEF‚Âv–çGVäDÄÂÂæ–À§Ð ¦gVæ2†B¤FW6·F÷’&W6öÇfT6Æ–VçEF„Æö6¶VB†W†V7WF&ÆTF—"7G&–ær’7G&–ær° ––bW†V7WF&ÆTF—"ÓÒ""° ––bW†V7WF&ÆRÂW'"£Ò÷2äW†V7WF&ÆR‚“²W'"ÓÒæ–Â° –W†V7WF&ÆTF—"Òf–ÆWF‚äF—"†W†V7WF&ÆR —Ð —Ð —&WGW&âf—'7Df–ÆR…µ×7G&–æw¶Bæ6öæf–rä6Æ–VçEF‚Âf–ÆWF‚ä¦ö–â†W†V7WF&ÆTF—"Â&6Æ–VçBæW†R"’Âf–ÆWF‚ä¦ö–â†W†V7WF&ÆTF—"Â&6Æ–VçB"—Ò§Ð ¦gVæ2f—'7Df–ÆR†6æF–FFW2µ×7G&–ær’7G&–ær° –f÷"òÂ6æF–FFR£Ò&ævR6æF–FFW2° ––b6æF–FFRÓÒ""° –6öçF–çVP —Ð –'6öÇWFRÂW'"£Òf–ÆWF‚ä'2†6æF–FFR ––bW'"Òæ–Â° –6öçF–çVP —Ð ––æfòÂW'"£Ò÷2å7FB†'6öÇWFR ––bW'"ÓÒæ–Âbb–æfòä—4F—"‚’° —&WGW&â'6öÇWFP —Ð —Ð —&WGW&â" §Ð ¦gVæ2†B¤FW6·F÷’—77VU&ööÕF–6¶WB†7G‚6öçFW‡Bä6öçFW‡BÂ&ööÔ”BÂæöFT”BÂV&Æ–4¶W’7G&–ær’‡F–6¶WBå6–væVBÂ&ööÂÂW'&÷"’° –Bæ×RäÆö6²‚ –7&VFVçF–Â£ÒBæ6öæf–rä7&VFVçF–À –Bæ×RåVæÆö6²‚ —f"6–væVBF–6¶WBå6–væV@ –W'"£ÒBç6ö6–Ä¥4ôâ†7G‚Â‡GGäÖWF†öE÷7BÂ"÷c÷6ö6–Â÷&öö×2ò"·W&ÂåF„W66R‡&ööÔ”B’²"÷F–6¶WB"ÂÖ·7G&–æu×7G&–æw° ’&æöFUö–B#¢æöFT”BÂ'V&Æ–5ö¶W’#¢V&Æ–4¶W’Â&7&VFVçF–Â#¢7&VFVçF–ÂÀ —ÒÂg6–væVB ––bW'"ÓÒæ–Â° ––b6–væVBåFö¶VâÓÒ""ÇÂ6–væVBäW‡—&W4Bä—5¦W&ò‚’° —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂW'&÷'2äæWr‚.iÈÞXªYšŽ‹ùNY¹îK¨niziXŽy¨Nh‹þ™{NzZŽhÚâ" —Ð —&WGW&â6–væVBÂG'VRÂæ–À —Ð —f"&VÖ÷FTW'"§&VÖ÷FT”W'&÷  ––bW'&÷'2ä2†W'"Âg&VÖ÷FTW'"’bb‡&VÖ÷FTW'"å7FGW46öFRÓÒ‡GGå7FGW4æ÷Df÷VæBÇÂ&VÖ÷FTW'"å7FGW46öFRÓÒ‡GGå7FGW4æ÷D–×ÆVÖVçFVB’° —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂæ–À —Ð —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂf×BäW'&÷&b‚.yK>Šû~h‹þ™{NŠëþ™zîzZŽhÚîZK‹JS¢Wr"ÂW'"§Ð ¦gVæ2†B¤FW6·F÷’—77VTæWGv÷&µF–6¶WB†7G‚6öçFW‡Bä6öçFW‡BÂæöFT”BÂV&Æ–4¶W’7G&–ær’‡F–6¶WBå6–væVBÂ&ööÂÂW'&÷"’° –Bæ×RäÆö6²‚ –7&VFVçF–Â£ÒBæ6öæf–rä7&VFVçF–À –Bæ×RåVæÆö6²‚ —f"6–væVBF–6¶WBå6–væV@ –W'"£ÒBç6ö6–Ä¥4ôâ†7G‚Â‡GGäÖWF†öE÷7BÂ"÷c÷6ö6–ÂöæWGv÷&²÷F–6¶WB"ÂÖ·7G&–æu×7G&–æw° ’&æöFUö–B#¢æöFT”BÂ'V&Æ–5ö¶W’#¢V&Æ–4¶W’Â&7&VFVçF–Â#¢7&VFVçF–ÂÀ —ÒÂg6–væVB ––bW'"ÓÒæ–Â° ––b6–væVBåFö¶VâÓÒ""ÇÂ6–væVBäW‡—&W4Bä—5¦W&ò‚’° —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂW'&÷'2äæWr‚.iÈÞXªYšŽ‹ùNY¹îK¨niziXŽy¨NXZŽ[{Ù{¹ÎzZŽhÚâ" —Ð —&WGW&â6–væVBÂG'VRÂæ–À —Ð —f"&VÖ÷FTW'"§&VÖ÷FT”W'&÷  ––bW'&÷'2ä2†W'"Âg&VÖ÷FTW'"’bb&VÖ÷FTW'"å7FGW46öFRÓÒ‡GGå7FGW4æ÷D–×ÆVÖVçFVB° —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂæ–À —Ð ––bW'&÷'2ä2†W'"Âg&VÖ÷FTW'"’bb&VÖ÷FTW'"å7FGW46öFRÓÒ‡GGå7FGW4æ÷Df÷VæB° —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂW'&÷'2äæWr‚.XØþ‹>iÈÞXªYšŽx˜ŽiÊÎ‹ø~iz~ûÈÎKˆÞiJþhÈXZŽ[‰™®h¹þ{Ù{¹ÎûÈÎŠû~XXŽi»NikiÈÞXªYš‚" —Ð —&WGW&âF–6¶WBå6–væVG·ÒÂfÇ6RÂf×BäW'&÷&b‚.yK>Šû~XZŽ[{Ù{¹ÎzZŽhÚîZK‹JS¢Wr"ÂW'"§Ð ¦gVæ2†B¤FW6·F÷’&Vg&W6„æWGv÷&µF–6¶WB†6öÖÖæB¦W†V2ä6ÖBÂæöFT”BÂV&Æ–4¶W’7G&–ærÂW‡—&W4BF–ÖRåF–ÖR’° —&VæWtB£Ò&ööÕF–6¶WE&VæWvÅF–ÖR†W‡—&W4B –f÷"° –Bæ×RäÆö6²‚ —'Vææ–ær£ÒBæ6öÖÖæBÓÒ6öÖÖæ@ –Bæ×RåVæÆö6²‚ ––b'Vææ–ær° —&WGW&à —Ð –FVÆ’£ÒR¢F–ÖRå6V6öæ@ —VçF–Å&VæWvÂ£ÒF–ÖRåVçF–Â‡&VæWtB ––bVçF–Å&VæWvÂâbbVçF–Å&VæWvÂÂFVÆ’° –FVÆ’ÒVçF–Å&VæWvÀ —Ð ––bVçF–Å&VæWvÂÃÒ° –FVÆ’Ò  —Ð —F–ÖW"£ÒF–ÖRäæWuF–ÖW"†FVÆ’ “Â×F–ÖW"ä0 —F–ÖW"å7F÷‚  ––bF–ÖRäæ÷r‚’ä&Vf÷&R‡&VæWtB’° –6öçF–çVP —Ð –7G‚Â6æ6VÂ£Ò6öçFW‡Båv—F…F–ÖV÷WB†6öçFW‡Bä&6¶w&÷VæB‚’Â‚§F–ÖRå6V6öæB —6–væVBÂ7W÷'FVBÂW'"£ÒBæ—77VTæWGv÷&µF–6¶WB†7G‚ÂæöFT”BÂV&Æ–4¶W’ –6æ6VÂ‚ ––bW'"Òæ–ÂÇÂ7W÷'FVB° –ÖW76vR£Ò.XZŽ[{Ù{¹ÎzZŽhÚî{ºÞiÉþZK‹JR  ––bW'"Òæ–Â° –ÖW76vR³Ò#¢"²W'"äW'&÷"‚ —Ð –BæVæD6öÖÖæDÆör†6öÖÖæBÂÖW76vR —&VæWtBÒF–ÖRäæ÷r‚’äFBƒR¢F–ÖRå6V6öæB –6öçF–çVP —Ð –Bæ×RäÆö6²‚ ––bBæ6öÖÖæBÒ6öÖÖæB° –Bæ×RåVæÆö6²‚ —&WGW&à —Ð –W'"Òw&—FU&ööÕF–6¶WB†BçF–6¶WDf–ÆRÂ6–væVBåFö¶Vâ ––bW'"ÓÒæ–Â° –BææWGv÷&²äÆöw2ÒVæB†BææWGv÷&²äÆöw2Â.XZŽ[{Ù{¹ÎzZŽhÚî[{.ˆz®XªŽ{ºÞiÉò" ––bÆVâ†BææWGv÷&²äÆöw2’â#° –BææWGv÷&²äÆöw2ÒVæB…µ×7G&–ær†æ–Â’ÂBææWGv÷&²äÆöw5¶ÆVâ†BææWGv÷&²äÆöw2’Ó#¥Òâââ —Ð —Ð –Bæ×RåVæÆö6²‚ ––bW'"Òæ–Â° –BæVæD6öÖÖæDÆör†6öÖÖæBÂ.XižXZ^{ºÞiÉþXZŽ[{Ù{¹ÎzZŽhÚîZK‹JS¢"¶W'"äW'&÷"‚’ —&VæWtBÒF–ÖRäæ÷r‚’äFBƒR¢F–ÖRå6V6öæB –6öçF–çVP —Ð –W‡—&W4BÒ6–væVBäW‡—&W4@ —&VæWtBÒ&ööÕF–6¶WE&VæWvÅF–ÖR†W‡—&W4B —Ð§Ð ¦gVæ2&ööÕF–6¶WE&VæWvÅF–ÖR†W‡—&W4BF–ÖRåF–ÖR’F–ÖRåF–ÖR° —&VÖ–æ–ær£ÒF–ÖRåVçF–Â†W‡—&W4B ––b&VÖ–æ–ærÃÒ° —&WGW&âF–ÖRäæ÷r‚ —Ð –Ö&v–â£Ò"¢F–ÖRäÖ–çWFP ––bF†—&B£Ò&VÖ–æ–ærò3²F†—&BÂÖ&v–â° –Ö&v–âÒF†—&@ —Ð —&WGW&âW‡—&W4BäFB‚ÖÖ&v–â§Ð ¦gVæ2†B¤FW6·F÷’VæD6öÖÖæDÆör†6öÖÖæB¦W†V2ä6ÖBÂÖW76vR7G&–ær’° –Bæ×RäÆö6²‚ –FVfW"Bæ×RåVæÆö6²‚ ––bBæ6öÖÖæBÒ6öÖÖæB° —&WGW&à —Ð –BææWGv÷&²äÆöw2ÒVæB†BææWGv÷&²äÆöw2ÂÖW76vR ––bÆVâ†BææWGv÷&²äÆöw2’â#° –BææWGv÷&²äÆöw2ÒVæB…µ×7G&–ær†æ–Â’ÂBææWGv÷&²äÆöw5¶ÆVâ†BææWGv÷&²äÆöw2’Ó#¥Òâââ —Ð§Ð ¦gVæ2w&—FU&ööÕF–6¶WB‡F‚ÂfÇVR7G&–ær’W'&÷"° ––bF‚ÓÒ""ÇÂfÇVRÓÒ""° —&WGW&âW'&÷'2äæWr‚'&ööÒF–6¶WBF‚æBfÇVR&R&WV—&VB" —Ð –F—&V7F÷'’£Òf–ÆWF‚äF—"‡F‚ —FV×÷&'’ÂW'"£Ò÷2ä7&VFUFV×†F—&V7F÷'’Â"ç&ööÒ×F–6¶WBÒ¢çF×" ––bW'"Òæ–Â° —&WGW&âW'  —Ð —FV×÷&'•F‚£ÒFV×÷&'’äæÖR‚ –FVfW"÷2å&VÖ÷fR‡FV×÷&'•F‚ ––bW'"£ÒFV×÷&'’ä6†ÖöBƒóc“²W'"Òæ–Â° —FV×÷&'’ä6Æ÷6R‚ —&WGW&âW'  —Ð ––bòÂW'"£ÒFV×÷&'’åw&—FU7G&–ær‡fÇVR“²W'"Òæ–Â° —FV×÷&'’ä6Æ÷6R‚ —&WGW&âW'  —Ð ––bW'"£ÒFV×÷&'’å7–æ2‚“²W'"Òæ–Â° —FV×÷&'’ä6Æ÷6R‚ —&WGW&âW'  —Ð ––bW'"£ÒFV×÷&'’ä6Æ÷6R‚“²W'"Òæ–Â° —&WGW&âW'  —Ð ––bW'"£Ò÷2å&VæÖR‡FV×÷&'•F‚ÂF‚“²W'"Òæ–Â° —&WGW&âW'  —Ð —&WGW&âæ–À§Ð ¦gVæ2†B¤FW6·F÷’6ö6–Ä¥4ôâ†7G‚6öçFW‡Bä6öçFW‡BÂÖWF†öBÂF‚7G&–ærÂ&öG’Â&W7VÇBç’’W'&÷"° –Bæ×RäÆö6²‚ –6öæf–r£ÒBæ6öæf–p –Bæ×RåVæÆö6²‚ —&WGW&âBç&VÖ÷FT¥4ôåv—F„6öæf–r†7G‚Â6öæf–rÂÖWF†öBÂF‚Â&öG’Â&W7VÇBÂG'VR§Ð ¦gVæ2†B¤FW6·F÷’&VÖ÷FT¥4ôåv—F„6öæf–r†7G‚6öçFW‡Bä6öçFW‡BÂ6öæf–r6öæf–rÂÖWF†öBÂF‚7G&–ærÂ&öG’Â&W7VÇBç’ÂWF†VçF–6FVB&ööÂ’W'&÷"° —f"&VFW"–òå&VFW  ––b&öG’Òæ–Â° –Væ6öFVBÂW'"£Ò§6öâäÖ'6†Â†&öG’ ––bW'"Òæ–Â° —&WGW&âW'  —Ð —&VFW"Ò'—FW2äæWu&VFW"†Væ6öFVB —Ð —&WVW7BÂW'"£Ò‡GGäæWu&WVW7Ev—F„6öçFW‡B†7G‚ÂÖWF†öBÂ7G&–æw2åG&–Õ&–v‡B†6öæf–rä6ö÷&F–æF÷%U$ÂÂ"ò"’·F‚Â&VFW" ––bW'"Òæ–Â° —&WGW&âW'  —Ð —&WVW7Bä†VFW"å6WB‚$6öçFVçBÕG—R"Â&Æ–6F–öâö§6öâ" —&WVW7Bä†VFW"å6WB‚%‚Õf—'GVÂÔÄâÕFö¶Vâ"Â6öæf–räFWÆ÷–ÖVçEFö¶Vâ ––bWF†VçF–6FVB° ––b6öæf–rå6W76–öåFö¶VâÓÒ""° —&WGW&âW'&÷'2äæWr‚.[	®iÊ®y›¾[ÙR" —Ð —&WVW7Bä†VFW"å6WB‚$WF†÷&—¦F–öâ"Â$&V&W""¶6öæf–rå6W76–öåFö¶Vâ —Ð —&W7öç6RÂW'"£ÒBæ‡GGäFò‡&WVW7B ––bW'"Òæ–Â° —&WGW&âf×BäW'&÷&b‚.izk9^‹ùîhê^XØþ‹>iÈÞXªYšƒ¢Wr"ÂW'" —Ð –FVfW"&W7öç6Rä&öG’ä6Æ÷6R‚ –FFÂW'"£Ò–òå&VDÆÂ†–òäÆ–Ö—E&VFW"‡&W7öç6Rä&öG’ÂÃÃ#’ ––bW'"Òæ–Â° —&WGW&âW'  —Ð ––b&W7öç6Rå7FGW46öFRÂ#ÇÂ&W7öç6Rå7FGW46öFRãÒ3° —f"”W'&÷"7G'V7B° ”W'&÷"7G&–ær§6öã¢&W'&÷"&  —Ð •òÒ§6öâåVæÖ'6†Â†FFÂf”W'&÷" ––b”W'&÷"äW'&÷"ÓÒ""° –”W'&÷"äW'&÷"Ò7G&–æw2åG&–Õ76R‡7G&–ær†FF’ —Ð —&WGW&âg&VÖ÷FT”W'&÷'µ7FGW46öFS¢&W7öç6Rå7FGW46öFRÂ7FGW3¢&W7öç6Rå7FGW2ÂÖW76vS¢”W'&÷"äW'&÷'Ð —Ð ––b&W7VÇBÒæ–ÂbbÆVâ†FF’â° ––bW'"£Ò§6öâåVæÖ'6†Â†FFÂ&W7VÇB“²W'"Òæ–Â° —&WGW&âf×BäW'&÷&b‚.Šz>iéiÈÞXªYšŽY8Þ[©C¢Wr"ÂW'" —Ð —Ð —&WGW&âæ–À§Ð §G—R&VÖ÷FT”W'&÷"7G'V7B° •7FGW46öFR–ç@ •7FGW27G&–æp ”ÖW76vR7G&–æp§Ð ¦gVæ2†R§&VÖ÷FT”W'&÷"’W'&÷"‚’7G&–ær° —&WGW&âf×Bå7&–çFb‚.iÈÞXªYšŽ‹ùNY¹âW3¢W2"ÂRå7FGW2ÂRäÖW76vR§Ð ¦gVæ2†B¤FW6·F÷’7FFU6æ6†÷B‚’„6öæf–rÂæWGv÷&µ7FFR’° –Bæ×RäÆö6²‚ –6öæf–r£ÒBæ6öæf–p –æWGv÷&²£ÒBææWGv÷&° –æWGv÷&²äÆöw2ÒVæB…µ×7G&–ær†æ–Â’ÂBææWGv÷&²äÆöw2âââ –æWGv÷&²äF—&V7DVæGö–çG2Ò6÷•7G&–ætÖ†BææWGv÷&²äF—&V7DVæGö–çG2 –æWGv÷&²å&VÆ•F‡2ÒVæB…µ×&÷Fö6öÂå&VÆ•F…7FGW2†æ–Â’ÂBææWGv÷&²å&VÆ•F‡2âââ –æWGv÷&²ä”4UF‡2ÒVæB…µ×&÷Fö6öÂä”4UF…7FGW2†æ–Â’ÂBææWGv÷&²ä”4UF‡2âââ —7FGW5F‚£ÒBç7FGW4f–ÆP –Bæ×RåVæÆö6²‚ –æWGv÷&²åVW'2ÒµÔæWGv÷&µVW%7FFW·Ð ––b†æWGv÷&²å7FGW2ÓÒ&6öææV7FVB"ÇÂæWGv÷&²å7FGW2ÓÒ'G&ç7÷'EööæÇ’"’bb7FGW5F‚Ò""° ––bVæ6öFVBÂW'"£Ò÷2å&VDf–ÆR‡7FGW5F‚“²W'"ÓÒæ–Â° —f"7FGW2&÷Fö6öÂä6Æ–VçE7FGW0 ––b§6öâåVæÖ'6†Â†Væ6öFVBÂg7FGW2’ÓÒæ–Âbb7FGW2å&ööÔ”BÓÒæWGv÷&²å&ööÔ”BbbF–ÖRå6–æ6R‡7FGW2åWFFVDB’ÃÒ‚§F–ÖRå6V6öæB° –æWGv÷&²äF—&V7DVæGö–çG2Ò6÷•7G&–ætÖ‡7FGW2äF—&V7DVæGö–çG2 –æWGv÷&²äF—&V7EVW'2ÒÆVâ‡7FGW2äF—&V7EVW'2 –F—&V7B£ÒÖ¶R†Ö·7G&–æu×7G'V7G·ÒÂÆVâ‡7FGW2äF—&V7EVW'2’ –f÷"òÂæöFT”B£Ò&ævR7FGW2äF—&V7EVW'2° –F—&V7E¶æöFT”EÒÒ7G'V7G·×·Ð —Ð –æWGv÷&²å&VÆ”f–Æ&ÆRÒ7FGW2å&VÆ”f–Æ&ÆP –æWGv÷&²åTE&VÆ•&VG’Ò7FGW2åTE&VÆ•&VG –æWGv÷&²åT”5&VÆ•&VG’Ò7FGW2åT”5&VÆ•&VG –æWGv÷&²åu55&VÆ•&VG’Ò7FGW2åu55&VÆ•&VG –æWGv÷&²å6VÆV7FVE&VÆ’Ò7FGW2å6VÆV7FVE&VÆ –æWGv÷&²å&VÆ•F‡2ÒVæB…µ×&÷Fö6öÂå&VÆ•F…7FGW2†æ–Â’Â7FGW2å&VÆ•F‡2âââ –æWGv÷&²ä”4UF‡2ÒVæB…µ×&÷Fö6öÂä”4UF…7FGW2†æ–Â’Â7FGW2ä”4UF‡2âââ –æWGv÷&²å÷'DÖ–ærÒ7FGW2å÷'DÖ–æp –æWGv÷&²äæWGv÷&µöÆ–7’Ò7FGW2äæWGv÷&µöÆ–7 –æWGv÷&²äÖ–æV7&gDÄå&VG’Ò7FGW2äÖ–æV7&gDÄå&VG –æWGv÷&²ävÖU&öf–ÆW2ÒVæB…µ×&÷Fö6öÂävÖU&öf–ÆU7FGW2†æ–Â’Â7FGW2ävÖU&öf–ÆW2âââ –f÷"òÂVW"£Ò&ævR7FGW2åVW'2° —F‚£Ò7FGW2åVW%F‡5·VW"äæöFT”EÐ ––bF‚ÓÒ""° —F‚Ò&÷Fö6öÂåVW%F„öffÆ–æP ––bòÂö²£ÒF—&V7E·VW"äæöFT”EÓ²ö²° —F‚Ò&÷Fö6öÂåVW%F…%  —ÒVÇ6R–b7FGW2åTE&VÆ•&VG’° —F‚Ò&÷Fö6öÂåVW%F…TE&VÆ —ÒVÇ6R–b7FGW2åT”5&VÆ•&VG’° —F‚Ò&÷Fö6öÂåVW%F…T”5&VÆ —ÒVÇ6R–b7FGW2åu55&VÆ•&VG’° —F‚Ò&÷Fö6öÂåVW%F…u55&VÆ —ÒVÇ6R–b7FGW2å&VÆ”f–Æ&ÆR° —F‚Ò&÷Fö6öÂåVW%F…u55&VÆ —Ð —Ð –æWGv÷&²åVW'2ÒVæB†æWGv÷&²åVW'2ÂæWGv÷&µVW%7FFW´æöFT”C¢VW"äæöFT”BÂæÖS¢VW"äæÖRÂf—'GVÄ•¢VW"åf—'GVÄ•ÂFƒ¢F‚ÂöæÆ–æS¢F‚Ò&÷Fö6öÂåVW%F„öffÆ–æWÒ —Ð —Ð —Ð —Ð —&WGW&â6öæf–rÂæWGv÷&°§Ð ¦gVæ26÷•7G&–ætÖ‡6÷W&6RÖ·7G&–æu×7G&–ær’Ö·7G&–æu×7G&–ær° ––bÆVâ‡6÷W&6R’ÓÒ° —&WGW&âæ–À —Ð —&W7VÇB£ÒÖ¶R†Ö·7G&–æu×7G&–ærÂÆVâ‡6÷W&6R’ –f÷"¶W’ÂfÇVR£Ò&ævR6÷W&6R° —&W7VÇE¶¶W•ÒÒfÇVP —Ð —&WGW&â&W7VÇ@§Ð ¦gVæ2V&Æ–46öæf–r†6öæf–r6öæf–r’V&Æ–46öæf–r° —&WGW&âV&Æ–46öæf–w´6ö÷&F–æF÷%U$Ã¢6öæf–rä6ö÷&F–æF÷%U$ÂÂ5ETã¢6öæf–rå5ETâÂ&VÆ“¢6öæf–rå&VÆ’ÂW6W&æÖS¢6öæf–råW6W&æÖRÂF—7Æ”æÖS¢6öæf–räF—7Æ”æÖRÂGVäæÖS¢6öæf–råGVäæÖWÐ§Ð ¦gVæ2†B¤FW6·F÷’6fT6öæf–tÆö6¶VB‚’W'&÷"° –FFÂW'"£Ò§6öâäÖ'6†Ä–æFVçB†Bæ6öæf–rÂ""Â"" ––bW'"Òæ–Â° —&WGW&âW'  —Ð —&WGW&â÷2åw&—FTf–ÆR†Bæ6öæf–uF‚ÂFFÂóc§Ð ¦gVæ2Ç•6¶vVDæWGv÷&´FVfVÇG2†6öæf–r¤6öæf–r’&ööÂ° ––b6öæf–rÓÒæ–Â° —&WGW&âfÇ6P —Ð –6†ævVB£ÒÖ–w&FT¶æ÷våfÇVR‚f6öæf–rä6ö÷&F–æF÷%U$ÂÂFVfVÇD6ö÷&F–æF÷%U$ÂÀ ’""Â&‡GG¢òó#rããã£ƒƒ"Â&‡GG¢òöÆö6Æ†÷7C£ƒƒ" –6†ævVBÒÖ–w&FT¶æ÷våfÇVR‚f6öæf–rå5ETâÂFVfVÇE5ETå6W'fW'2À ’""Â##rããã£3Cs‚"Â&Æö6Æ†÷7C£3Cs‚"Â#3‚ãsbãƒ2ãsS£3Cs‚"Â&æöFRç6‡Vâç76S£3Cs‚"À ’#3‚ãsbãƒ2ãsS£3Cs‚Ç7GVâæÂævöövÆRæ6öÓ£“3"ÆvÆö&Âç7GVâçGv–Æ–òæ6öÓ£3Cs‚"’ÇÂ6†ævV@ –6†ævVBÒÖ–w&FT¶æ÷våfÇVR‚f6öæf–rå&VÆ’ÂFVfVÇE&VÆ”FG&W72À ’""Â##rããã£3Cs’"Â&Æö6Æ†÷7C£3Cs’"Â&æöFRç6‡Vâç76S£3Cs’"Â#3‚ãsbãƒ2ãsS£3Cs’"À ’#3‚ãsbãƒ2ãsS£3Cs’Çw73¢ò÷6‡Vâç76R÷c÷&VÆ’"’ÇÂ6†ævV@ —G&–ÖÖVEGVäæÖR£Ò7G&–æw2åG&–Õ76R†6öæf–råGVäæÖR ––bG&–ÖÖVEGVäæÖRÓÒ""° —G&–ÖÖVEGVäæÖRÒ%f—'GVÄÄâ  —Ð ––b6öæf–råGVäæÖRÒG&–ÖÖVEGVäæÖR° –6öæf–råGVäæÖRÒG&–ÖÖVEGVäæÖP –6†ævVBÒG'VP —Ð —&WGW&â6†ævV@§Ð ¦gVæ2Ö–w&FT¶æ÷våfÇVR‡F&vWB§7G&–ærÂ6¶vVB7G&–ærÂÆVv7’ââç7G&–ær’&ööÂ° –7W'&VçB£Ò7G&–æw2åG&–Õ76R‚§F&vWB –f÷"òÂfÇVR£Ò&ævRÆVv7’° ––b7G&–æw2äWVÄföÆB†7W'&VçBÂfÇVR’° ––b§F&vWBÓÒ6¶vVB° —&WGW&âfÇ6P —Ð ’§F&vWBÒ6¶vV@ —&WGW&âG'VP —Ð —Ð ––b§F&vWBÒ7W'&VçB° ’§F&vWBÒ7W'&Vç@ —&WGW&âG'VP —Ð —&WGW&âfÇ6P§Ð ¦gVæ2Æ–6F–öä6öæf–tF—"‚’‡7G&–ærÂW'&÷"’° –F—&V7F÷'’ÂW'"£Ò÷2åW6W$6öæf–tF—"‚ ––bW'"Òæ–Â° —&WGW&â""ÂW'  —Ð —&WGW&âf–ÆWF‚ä¦ö–â†F—&V7F÷'’Â'f—'GVÂÖÆâ"’Âæ–À§Ð ¦gVæ2æWt7&VFVçF–Â‚’‡7G&–ærÂW'&÷"’° —&r£ÒÖ¶R…µÖ'—FRÂ3" ––bòÂW'"£Ò&æBå&VB‡&r“²W'"Òæ–Â° —&WGW&â""ÂW'  —Ð —&WGW&â&6ScBå&uU$ÄVæ6öF–æräVæ6öFUFõ7G&–ær‡&r’Âæ–À§Ð ¦gVæ2FV6öFTÆö6Ä¥4ôâ‡r‡GGå&W7öç6Uw&—FW"Â"¦‡GGå&WVW7BÂF&vWBç’’&ööÂ° —"ä&öG’Ò‡GGäÖ„'—FW5&VFW"‡rÂ"ä&öG’ÂcCÃÃ –FVfW""ä&öG’ä6Æ÷6R‚ –FV6öFW"£Ò§6öâäæWtFV6öFW"‡"ä&öG’ –FV6öFW"äF—6ÆÆ÷uVæ¶æ÷väf–VÆG2‚ ––bW'"£ÒFV6öFW"äFV6öFR‡F&vWB“²W'"Òæ–Â° —w&—FTÆö6ÄW'&÷"‡rÂ‡GGå7FGW4&E&WVW7BÂ.Šû~k.jÎ[Èþ™IžŠúò" —&WGW&âfÇ6P —Ð —&WGW&âG'VP§Ð ¦gVæ2w&—FTÆö6Ä¥4ôâ‡r‡GGå&W7öç6Uw&—FW"Â7FGW2–çBÂfÇVRç’’° —rä†VFW"‚’å6WB‚$6öçFVçBÕG—R"Â&Æ–6F–öâö§6öã²6†'6WC×WFbÓ‚" —rä†VFW"‚’å6WB‚$66†RÔ6öçG&öÂ"Â&æò×7F÷&R" —råw&—FT†VFW"‡7FGW2 •òÒ§6öâäæWtVæ6öFW"‡r’äVæ6öFR‡fÇVR§Ð ¦gVæ2w&—FTÆö6ÄW'&÷"‡r‡GGå&W7öç6Uw&—FW"Â7FGW2–çBÂÖW76vR7G&–ær’° —w&—FTÆö6Ä¥4ôâ‡rÂ7FGW2ÂÖ·7G&–æu×7G&–æw²&W'&÷"#¢ÖW76vWÒ§Ð