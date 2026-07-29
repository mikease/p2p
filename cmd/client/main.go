package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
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
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"
	"virtual-lan/client/device"
	"virtual-lan/client/routing"
	virtualtun "virtual-lan/client/tun"
	"virtual-lan/control/protocol"
	"virtual-lan/transport/candidates"
	"virtual-lan/transport/packet"
	"virtual-lan/transport/pathmanager"
	"virtual-lan/transport/stun"
	"virtual-lan/tunnel/secure"
	overlaywg "virtual-lan/tunnel/wireguard"
)

type app struct {
	room          string
	nodeID        string
	name          string
	token         string
	coordURL      string
	conn          *net.UDPConn
	relay         *net.UDPAddr
	relayWSURL    string
	candidates    []protocol.Candidate
	candidatesMu  sync.RWMutex
	stunServers   string
	stunMu        sync.Mutex
	stunWaiters   map[[12]byte]stunWaiter
	paths         *pathmanager.Manager
	http          *http.Client
	logger        *log.Logger
	disableDirect bool
	publicKey     string
	identity      *device.Identity
	crypto        *secure.Manager
	routes        *routing.Table
	tunEnabled    bool
	tunName       string
	tunDLL        string
	tunMu         sync.RWMutex
	wgEngine      *overlaywg.Engine
	tunStarted    bool
	tunAddress    netip.Addr
	tunNetwork    netip.Prefix
	tunError      string
	minecraftLAN  bool
	tunUpdates    chan struct{}
	tunWG         sync.WaitGroup
	announcedNet  string

	peersMu sync.RWMutex
	peers   map[string]protocol.Peer

	credentialMu sync.RWMutex
	roomTicket   string
	ticketFile   string
	statusFile   string
	relayMu      sync.RWMutex
	relayLastAck time.Time
	relayWS      *websocket.Conn
	relayWSAck   time.Time
	relayWSWrite sync.Mutex
}

type stunWaiter struct {
	expected *net.UDPAddr
	server   string
	response chan stunDiscovery
}

func main() {
	coordinator := flag.String("coordinator", "http://127.0.0.1:8080", "coordinator base URL")
	room := flag.String("room", "demo", "room name")
	name := flag.String("name", hostname(), "display name")
	nodeID := flag.String("node-id", "", "stable node ID; derived from the device key when empty")
	statePath := flag.String("state", defaultIdentityPath(), "path to the persistent device identity")
	listen := flag.String("listen", ":0", "shared UDP listen address")
	stunServers := flag.String("stun", "", "comma-separated STUN UDP addresses, for example primary:3478,backup:19302")
	relayServer := flag.String("relay", "", "comma-separated relay addresses; supports host:3479 and wss://host/v1/relay")
	disableDirect := flag.Bool("disable-direct", false, "disable direct probing to test relay fallback")
	tunEnabled := flag.Bool("tun", false, "enable the Windows Wintun virtual adapter")
	tunName := flag.String("tun-name", "VirtualLAN", "virtual adapter name")
	tunDLL := flag.String("wintun-dll", `third_party\wintun\bin\amd64\wintun.dll`, "path to the official signed wintun.dll")
	token := flag.String("token", os.Getenv("VIRTUAL_LAN_TOKEN"), "shared coordinator and relay token")
	ticketFile := flag.String("ticket-file", "", "optional file containing a renewable scoped room ticket")
	message := flag.String("message", "", "optional message sent periodically to every peer")
	messageInterval := flag.Duration("message-interval", 3*time.Second, "automatic message interval")
	runFor := flag.Duration("run-for", 0, "exit after this duration; zero runs until interrupted")
	stopFile := flag.String("stop-file", "", "optional file whose creation requests a graceful shutdown")
	statusFile := flag.String("status-file", "", "optional atomically updated virtual network status file")
	flag.Parse()

	identity, err := device.LoadOrCreate(*statePath)
	if err != nil {
		log.Fatalf("load device identity: %v", err)
	}
	if *nodeID == "" {
		*nodeID = identity.NodeID()
	}
	cryptoManager, err := secure.New(identity.PrivateKey(), *nodeID, *room)
	if err != nil {
		log.Fatalf("initialize encryption: %v", err)
	}
	roomTicket := ""
	if *ticketFile != "" {
		roomTicket, err = readRoomTicket(*ticketFile)
		if err != nil {
			log.Fatalf("load room ticket: %v", err)
		}
	}
	listenAddr, err := net.ResolveUDPAddr("udp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	conn, err := net.ListenUDP("udp", listenAddr)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	logger := log.New(os.Stdout, fmt.Sprintf("client[%s]: ", *name), log.LstdFlags|log.Lmicroseconds)

	relayAddr, relayWSURL, err := parseRelayServers(*relayServer)
	if err != nil {
		logger.Fatal(err)
	}
	localPort := conn.LocalAddr().(*net.UDPAddr).Port
	localCandidates, err := candidates.Local(localPort)
	if err != nil {
		logger.Fatal(err)
	}
	if *stunServers != "" {
		if discovered, err := discoverSTUNServers(conn, *stunServers, 1500*time.Millisecond); err != nil {
			logger.Printf("STUN discovery failed: %v", err)
		} else {
			for _, result := range discovered {
				localCandidates = appendUniqueCandidate(localCandidates, protocol.Candidate{Type: "srflx", Addr: result.Addr.String()})
				logger.Printf("STUN mapped address via %s: %s", result.Server, result.Addr)
			}
		}
	}

	a := &app{
		room: *room, nodeID: *nodeID, name: *name, token: *token,
		coordURL: strings.TrimRight(*coordinator, "/"), conn: conn, relay: relayAddr, relayWSURL: relayWSURL,
		candidates: localCandidates, stunServers: *stunServers, stunWaiters: make(map[[12]byte]stunWaiter), paths: pathmanager.New(15 * time.Second),
		http: &http.Client{Timeout: 5 * time.Second}, logger: logger, disableDirect: *disableDirect,
		publicKey: identity.PublicKey(), identity: identity, crypto: cryptoManager,
		routes: routing.New(), tunEnabled: *tunEnabled, tunName: *tunName, tunDLL: *tunDLL,
		peers:      make(map[string]protocol.Peer),
		tunUpdates: make(chan struct{}, 1),
		roomTicket: roomTicket, ticketFile: *ticketFile, statusFile: *statusFile,
	}
	logger.Printf("node=%s UDP=%s room=%s encrypted=true candidates=%v", a.nodeID, conn.LocalAddr(), a.room, a.candidates)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *stopFile != "" {
		_ = os.Remove(*stopFile)
		defer os.Remove(*stopFile)
		go watchStopFile(ctx, cancel, *stopFile)
	}
	if a.statusFile != "" {
		_ = os.Remove(a.statusFile)
		defer os.Remove(a.statusFile)
	}
	if *runFor > 0 {
		var timeoutCancel context.CancelFunc
		ctx, timeoutCancel = context.WithTimeout(ctx, *runFor)
		defer timeoutCancel()
	}
	go a.readLoop(ctx)
	go a.candidateRefreshLoop(ctx)
	go a.controlLoop(ctx)
	go a.relayRegistrationLoop(ctx)
	go a.relayWebSocketLoop(ctx)
	go a.pathMaintenanceLoop(ctx)
	if a.tunEnabled {
		a.tunWG.Add(1)
		go func() {
			defer a.tunWG.Done()
			a.tunLoop(ctx)
		}()
	}
	if a.ticketFile != "" {
		go a.ticketRefreshLoop(ctx)
	}
	go a.interactiveLoop(ctx)
	if *message != "" {
		go a.automaticMessageLoop(ctx, *message, *messageInterval)
	}
	<-ctx.Done()
	a.tunWG.Wait()
	a.closeTun()
	logger.Printf("stopping: %v", ctx.Err())
}

func (a *app) controlLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	failures := 0
	for {
		if err := a.heartbeat(ctx); err != nil && ctx.Err() == nil {
			failures++
			if failures == 1 || failures%5 == 0 {
				a.logger.Printf("coordinator unavailable: failures=%d error=%v", failures, err)
			}
		} else if failures > 0 {
			a.logger.Printf("coordinator connection restored: failures=%d", failures)
			failures = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *app) heartbeat(ctx context.Context) error {
	a.candidatesMu.RLock()
	currentCandidates := append([]protocol.Candidate(nil), a.candidates...)
	a.candidatesMu.RUnlock()
	body, err := json.Marshal(protocol.HeartbeatRequest{
		Room: a.room, NodeID: a.nodeID, Name: a.name,
		PublicKey: a.publicKey, Candidates: currentCandidates,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.coordURL+"/v1/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if credential := a.authCredential(); credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("coordinator returned %s", resp.Status)
	}
	var result protocol.HeartbeatResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	next := make(map[string]protocol.Peer, len(result.Peers))
	authorized := make(map[string]bool, len(result.Peers))
	online := make(map[string]bool, len(result.Peers))
	validatedPeers := make([]protocol.Peer, 0, len(result.Peers))
	for _, peer := range result.Peers {
		if err := a.crypto.UpdatePeer(peer.NodeID, peer.PublicKey); err != nil {
			a.logger.Printf("reject peer=%s key: %v", peer.NodeID, err)
			continue
		}
		next[peer.NodeID] = peer
		authorized[peer.NodeID] = true
		if !peer.UpdatedAt.IsZero() {
			online[peer.NodeID] = true
		}
		validatedPeers = append(validatedPeers, peer)
	}
	if err := a.routes.Update(result.VirtualIP, result.Network, validatedPeers); err != nil {
		return fmt.Errorf("update virtual routes: %w", err)
	}
	a.peersMu.Lock()
	a.peers = next
	a.peersMu.Unlock()
	if a.statusFile != "" {
		directPeers := make([]string, 0, len(validatedPeers))
		directEndpoints := make(map[string]string)
		peerPaths := make(map[string]string, len(validatedPeers))
		udpRelayReady, wssRelayReady := a.relayTransports()
		for _, peer := range validatedPeers {
			endpoint, direct := a.paths.Direct(peer.NodeID)
			path := peerTransportPath(peer, direct, udpRelayReady, wssRelayReady)
			if direct && path == protocol.PeerPathP2P {
				directPeers = append(directPeers, peer.NodeID)
				directEndpoints[peer.NodeID] = endpoint.String()
			}
			peerPaths[peer.NodeID] = path
		}
		sort.Strings(directPeers)
		a.tunMu.RLock()
		tunReady := a.wgEngine != nil
		tunError := a.tunError
		minecraftLANReady := a.minecraftLAN
		a.tunMu.RUnlock()
		status := protocol.ClientStatus{
			RoomID: a.room, NodeID: a.nodeID, VirtualIP: result.VirtualIP, Network: result.Network,
			Peers: append([]protocol.Peer(nil), validatedPeers...), DirectPeers: directPeers, DirectEndpoints: directEndpoints, PeerPaths: peerPaths,
			RelayAvailable: udpRelayReady || wssRelayReady, UDPRelayReady: udpRelayReady, WSSRelayReady: wssRelayReady,
			NetworkPolicy: result.Policy, MinecraftLANReady: minecraftLANReady,
			TunReady: tunReady, TunError: tunError, UpdatedAt: time.Now().UTC(),
		}
		if err := writeClientStatus(a.statusFile, status); err != nil {
			a.logger.Printf("write client status: %v", err)
		}
	}
	a.crypto.RemoveExcept(authorized)
	for _, peerID := range a.paths.RemoveExcept(online) {
		a.logger.Printf("direct path removed: peer=%s reason=peer_offline", peerID)
	}
	if localIP, network, ok := a.routes.Local(); ok {
		announcement := localIP.String() + "@" + network.String()
		if announcement != a.announcedNet {
			a.announcedNet = announcement
			a.logger.Printf("virtual network assigned: address=%s network=%s", localIP, network)
		}
	}
	if a.tunEnabled {
		a.requestTunSync()
	}
	for _, peer := range next {
		if !peer.UpdatedAt.IsZero() {
			a.punch(peer)
		}
	}
	return nil
}

func peerTransportPath(peer protocol.Peer, direct, udpRelayReady, wssRelayReady bool) string {
	if peer.UpdatedAt.IsZero() {
		return protocol.PeerPathOffline
	}
	if direct {
		return protocol.PeerPathP2P
	}
	if udpRelayReady {
		return protocol.PeerPathUDPRelay
	}
	if wssRelayReady {
		return protocol.PeerPathWSSRelay
	}
	return protocol.PeerPathOffline
}

// requestTunSync deliberately never waits for Wintun. Windows can take many
// seconds to create or register an adapter, while the coordinator heartbeat
// must continue every two seconds to keep this node visible to its peers.
func (a *app) requestTunSync() {
	select {
	case a.tunUpdates <- struct{}{}:
	default:
	}
}

func (a *app) tunLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.tunUpdates:
		}

		for {
			err := a.syncTun(ctx)
			if ctx.Err() != nil {
				return
			}
			changed, recovered := a.setTunError(err)
			if err == nil {
				if recovered {
					a.logger.Printf("virtual adapter connection restored")
				}
				break
			}
			if changed {
				a.logger.Printf("start virtual adapter: %v", err)
			}

			// Coalesce heartbeat updates while waiting. A failed Windows adapter
			// is retried independently without ever delaying peer liveness.
			timer := time.NewTimer(5 * time.Second)
		waitForRetry:
			for {
				select {
				case <-ctx.Done():
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					return
				case <-a.tunUpdates:
					// The next retry will use the latest route and peer snapshot.
				case <-timer.C:
					break waitForRetry
				}
			}
		}
	}
}

func (a *app) syncTun(ctx context.Context) error {
	if err := a.ensureTun(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.tunMu.RLock()
	engine := a.wgEngine
	a.tunMu.RUnlock()
	if engine == nil {
		return errors.New("virtual adapter is not ready")
	}
	a.peersMu.RLock()
	peers := make(map[string]protocol.Peer, len(a.peers))
	for nodeID, peer := range a.peers {
		peer.Candidates = append([]protocol.Candidate(nil), peer.Candidates...)
		peers[nodeID] = peer
	}
	a.peersMu.RUnlock()
	if err := engine.ConfigurePeers(peers); err != nil {
		return fmt.Errorf("configure WireGuard peers: %w", err)
	}
	return nil
}

// setTunError publishes the last adapter failure to the desktop status file.
// It also suppresses identical retry logs while retaining recovery reporting.
func (a *app) setTunError(err error) (changed, recovered bool) {
	next := ""
	if err != nil {
		next = err.Error()
	}
	a.tunMu.Lock()
	previous := a.tunError
	a.tunError = next
	a.tunMu.Unlock()
	return previous != next, previous != "" && next == ""
}

func (a *app) pathMaintenanceLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, peerID := range a.paths.Prune() {
				fallback := "unavailable"
				if a.relay != nil || a.relayWSURL != "" {
					fallback = "relay"
				}
				a.logger.Printf("direct path expired: peer=%s fallback=%s", peerID, fallback)
			}
		}
	}
}

func (a *app) punch(peer protocol.Peer) {
	if a.disableDirect {
		return
	}
	probe, err := a.crypto.Seal(peer.NodeID, []byte("punch"))
	if err != nil {
		return
	}
	p, err := packet.Encode(packet.Packet{
		Type: packet.TypePunch, Room: a.room, Source: a.nodeID, Target: peer.NodeID, Payload: probe,
	})
	if err != nil {
		return
	}
	for _, candidate := range peer.Candidates {
		addr, err := net.ResolveUDPAddr("udp", candidate.Addr)
		if err == nil {
			_, _ = a.conn.WriteToUDP(p, addr)
		}
	}
}

func (a *app) readLoop(ctx context.Context) {
	buf := make([]byte, 64<<10)
	for {
		if err := a.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			return
		}
		n, remote, err := a.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}
			a.logger.Printf("UDP read: %v", err)
			continue
		}
		if a.dispatchSTUNResponse(buf[:n], remote) {
			continue
		}
		p, err := packet.Decode(buf[:n])
		if err != nil || p.Room != a.room || (p.Target != "" && p.Target != a.nodeID) {
			continue
		}
		if p.Type == packet.TypeRelayReady {
			if p.Target == a.nodeID && sameUDPAddr(remote, a.relay) {
				a.observeRelayAck("udp")
			}
			continue
		}
		a.handleInboundPacket(ctx, p, remote, sameUDPAddr(remote, a.relay))
	}
}

func (a *app) handleInboundPacket(ctx context.Context, p packet.Packet, remote *net.UDPAddr, viaRelay bool) {
	if p.Source == a.nodeID {
		return
	}
	if p.Type == packet.TypeWireGuard {
		a.peersMu.RLock()
		_, knownPeer := a.peers[p.Source]
		a.peersMu.RUnlock()
		if !knownPeer {
			return
		}
		a.tunMu.RLock()
		engine := a.wgEngine
		a.tunMu.RUnlock()
		if engine != nil {
			if err := engine.Inject(p.Source, p.Payload); err != nil {
				a.logger.Printf("inject WireGuard packet from peer=%s: %v", p.Source, err)
			}
		}
		return
	}
	plaintext, err := a.crypto.Open(p.Source, p.Payload)
	if err != nil {
		return
	}
	if !viaRelay && !a.disableDirect && remote != nil {
		if _, existed := a.paths.Direct(p.Source); !existed {
			a.logger.Printf("direct path established: peer=%s addr=%s", p.Source, remote)
		}
		a.paths.Observe(p.Source, remote, 0)
	}
	switch p.Type {
	case packet.TypePunch:
		sealedAck, err := a.crypto.Seal(p.Source, []byte("punch_ack"))
		if err != nil {
			return
		}
		if viaRelay {
			_ = a.sendTransportPacket(p.Source, packet.TypePunchAck, sealedAck)
			return
		}
		if remote != nil {
			ack, err := packet.Encode(packet.Packet{
				Type: packet.TypePunchAck, Room: a.room, Source: a.nodeID, Target: p.Source, Payload: sealedAck,
			})
			if err == nil {
				_, _ = a.conn.WriteToUDP(ack, remote)
			}
		}
	case packet.TypeData:
		path := "direct"
		if viaRelay {
			path = "relay"
		}
		a.logger.Printf("encrypted message via %s from %s: %s", path, p.Source, string(plaintext))
	case packet.TypeIP:
		if !a.routes.ValidateSource(p.Source, plaintext) {
			return
		}
		_, fanout, err := a.routes.FanoutTargets(plaintext)
		if err != nil || !fanout {
			return
		}
		a.tunMu.RLock()
		engine := a.wgEngine
		a.tunMu.RUnlock()
		if engine != nil {
			if err := engine.WritePlaintext(ctx, plaintext); err != nil && ctx.Err() == nil {
				a.logger.Printf("write inbound broadcast packet: %v", err)
			}
		}
	}
}

func (a *app) relayRegistrationLoop(ctx context.Context) {
	if a.relay == nil {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		p, err := packet.Encode(packet.Packet{Type: packet.TypeRelayRegister, Room: a.room, Source: a.nodeID, Token: a.authCredential()})
		if err != nil {
			a.logger.Printf("encode relay registration: %v", err)
			return
		}
		_, _ = a.conn.WriteToUDP(p, a.relay)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *app) relayWebSocketLoop(ctx context.Context) {
	if a.relayWSURL == "" {
		return
	}
	failures := 0
	for ctx.Err() == nil {
		config, err := websocket.NewConfig(a.relayWSURL, a.coordURL)
		if err == nil && config.Location.Scheme == "wss" {
			config.TlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: config.Location.Hostname()}
		}
		var conn *websocket.Conn
		if err == nil {
			dialContext, cancel := context.WithTimeout(ctx, 8*time.Second)
			conn, err = config.DialContext(dialContext)
			cancel()
		}
		if err != nil {
			failures++
			if failures == 1 || failures%5 == 0 {
				a.logger.Printf("WebSocket relay unavailable: failures=%d error=%v", failures, err)
			}
			if !waitContext(ctx, 3*time.Second) {
				return
			}
			continue
		}
		if failures > 0 {
			a.logger.Printf("WebSocket relay connection restored: failures=%d", failures)
		}
		failures = 0
		conn.PayloadType = websocket.BinaryFrame
		conn.MaxPayloadBytes = 128 << 10
		a.relayMu.Lock()
		a.relayWS = conn
		a.relayMu.Unlock()

		sessionContext, cancelSession := context.WithCancel(ctx)
		go a.relayWebSocketRegistrationLoop(sessionContext, conn)
		for ctx.Err() == nil {
			_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
			var datagram []byte
			if err := websocket.Message.Receive(conn, &datagram); err != nil {
				break
			}
			value, err := packet.Decode(datagram)
			if err != nil || value.Room != a.room || (value.Target != "" && value.Target != a.nodeID) {
				continue
			}
			if value.Type == packet.TypeRelayReady {
				if value.Target == a.nodeID {
					a.observeRelayAck("wss")
				}
				continue
			}
			a.handleInboundPacket(ctx, value, nil, true)
		}
		cancelSession()
		a.relayMu.Lock()
		if a.relayWS == conn {
			a.relayWS = nil
		}
		a.relayMu.Unlock()
		_ = conn.Close()
		if !waitContext(ctx, 2*time.Second) {
			return
		}
	}
}

func (a *app) relayWebSocketRegistrationLoop(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		registration, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayRegister, Room: a.room, Source: a.nodeID, Token: a.authCredential(),
		})
		if err != nil || a.writeRelayWebSocket(conn, registration) != nil {
			_ = conn.Close()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *app) writeRelayWebSocket(conn *websocket.Conn, datagram []byte) error {
	a.relayWSWrite.Lock()
	defer a.relayWSWrite.Unlock()
	a.relayMu.RLock()
	current := a.relayWS
	a.relayMu.RUnlock()
	if conn == nil || current != conn {
		return errors.New("WebSocket relay is not connected")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.Message.Send(conn, datagram)
}

func waitContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *app) observeRelayAck(transport string) {
	now := time.Now()
	a.relayMu.Lock()
	var wasAvailable bool
	var server any
	if transport == "wss" {
		wasAvailable = !a.relayWSAck.IsZero() && now.Sub(a.relayWSAck) <= 12*time.Second
		a.relayWSAck = now
		server = a.relayWSURL
	} else {
		wasAvailable = !a.relayLastAck.IsZero() && now.Sub(a.relayLastAck) <= 12*time.Second
		a.relayLastAck = now
		server = a.relay
	}
	a.relayMu.Unlock()
	if !wasAvailable && a.logger != nil {
		a.logger.Printf("relay path confirmed: transport=%s server=%v", transport, server)
	}
}

func (a *app) relayAvailable() bool {
	udp, wss := a.relayTransports()
	return udp || wss
}

func (a *app) relayTransports() (udp, wss bool) {
	a.relayMu.RLock()
	udpAck, webSocketAck := a.relayLastAck, a.relayWSAck
	a.relayMu.RUnlock()
	now := time.Now()
	return a.relay != nil && !udpAck.IsZero() && now.Sub(udpAck) <= 12*time.Second,
		a.relayWSURL != "" && !webSocketAck.IsZero() && now.Sub(webSocketAck) <= 12*time.Second
}

func (a *app) sendToPeer(peerID string, payload []byte) {
	if err := a.sendPayload(peerID, packet.TypeData, payload); err != nil {
		a.logger.Printf("send to peer=%s: %v", peerID, err)
	}
}

func (a *app) sendPayload(peerID, packetType string, payload []byte) error {
	sealed, err := a.crypto.Seal(peerID, payload)
	if err != nil {
		return fmt.Errorf("encrypt: %w", err)
	}
	return a.sendTransportPacket(peerID, packetType, sealed)
}

func (a *app) sendWireGuard(peerID string, datagram []byte) error {
	return a.sendTransportPacket(peerID, packet.TypeWireGuard, datagram)
}

func (a *app) sendTransportPacket(peerID, packetType string, payload []byte) error {
	inner, err := packet.Encode(packet.Packet{
		Type: packetType, Room: a.room, Source: a.nodeID, Target: peerID, Payload: payload,
	})
	if err != nil {
		return err
	}
	if direct, ok := a.paths.Direct(peerID); ok {
		_, err := a.conn.WriteToUDP(inner, direct)
		return err
	}
	if a.udpRelayAvailable() {
		outer, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayData, Room: a.room, Source: a.nodeID, Target: peerID, Payload: inner,
		})
		if err != nil {
			return err
		}
		_, err = a.conn.WriteToUDP(outer, a.relay)
		return err
	}
	if a.wssRelayAvailable() {
		outer, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayData, Room: a.room, Source: a.nodeID, Target: peerID, Payload: inner,
		})
		if err != nil {
			return err
		}
		a.relayMu.RLock()
		conn := a.relayWS
		a.relayMu.RUnlock()
		if conn != nil {
			return a.writeRelayWebSocket(conn, outer)
		}
	}
	if a.relay != nil {
		outer, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayData, Room: a.room, Source: a.nodeID, Target: peerID, Payload: inner,
		})
		if err != nil {
			return err
		}
		_, err = a.conn.WriteToUDP(outer, a.relay)
		return err
	}
	a.logger.Printf("no validated path to peer=%s", peerID)
	return errors.New("no validated transport path")
}

func (a *app) udpRelayAvailable() bool {
	udp, _ := a.relayTransports()
	return udp
}

func (a *app) wssRelayAvailable() bool {
	_, wss := a.relayTransports()
	return wss
}

func (a *app) broadcast(payload []byte) {
	a.peersMu.RLock()
	ids := make([]string, 0, len(a.peers))
	for id := range a.peers {
		ids = append(ids, id)
	}
	a.peersMu.RUnlock()
	for _, id := range ids {
		a.sendToPeer(id, payload)
	}
}

func (a *app) interactiveLoop(ctx context.Context) {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
			a.broadcast([]byte(scanner.Text()))
		}
	}
}

func (a *app) automaticMessageLoop(ctx context.Context, message string, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.broadcast([]byte(message))
		}
	}
}

type stunDiscovery struct {
	Server string
	Addr   *net.UDPAddr
}

func (a *app) candidateRefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	lastSTUNRefresh := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		port := a.conn.LocalAddr().(*net.UDPAddr).Port
		hostCandidates, err := candidates.Local(port)
		if err != nil {
			a.logger.Printf("refresh local candidates: %v", err)
			continue
		}
		current := a.currentCandidates()
		hostChanged := !sameCandidateSet(hostCandidates, candidatesOfType(current, "host"))
		if a.stunServers == "" {
			if hostChanged {
				a.replaceCandidates(hostCandidates, "local interface changed")
			}
			continue
		}
		if !hostChanged && time.Since(lastSTUNRefresh) < 45*time.Second {
			continue
		}
		discovered, discoverErr := a.discoverSTUNServersAsync(ctx, a.stunServers, 1500*time.Millisecond)
		if discoverErr != nil {
			if hostChanged {
				// Old server-reflexive addresses belong to the previous interface
				// and must not remain advertised after a network switch.
				a.replaceCandidates(hostCandidates, "local interface changed; STUN refresh pending")
			}
			a.logger.Printf("refresh STUN candidates: %v", discoverErr)
			continue
		}
		lastSTUNRefresh = time.Now()
		next := append([]protocol.Candidate(nil), hostCandidates...)
		for _, result := range discovered {
			next = appendUniqueCandidate(next, protocol.Candidate{Type: "srflx", Addr: result.Addr.String()})
		}
		a.replaceCandidates(next, "interface or NAT mapping changed")
	}
}

func (a *app) currentCandidates() []protocol.Candidate {
	a.candidatesMu.RLock()
	defer a.candidatesMu.RUnlock()
	return append([]protocol.Candidate(nil), a.candidates...)
}

func (a *app) replaceCandidates(next []protocol.Candidate, reason string) {
	if sameCandidateSet(a.currentCandidates(), next) {
		return
	}
	a.candidatesMu.Lock()
	a.candidates = append([]protocol.Candidate(nil), next...)
	a.candidatesMu.Unlock()
	removed := a.paths.Clear()
	a.logger.Printf("network candidates changed: reason=%s candidates=%v reset_paths=%d", reason, next, len(removed))
	a.peersMu.RLock()
	peers := make([]protocol.Peer, 0, len(a.peers))
	for _, peer := range a.peers {
		if !peer.UpdatedAt.IsZero() {
			peers = append(peers, peer)
		}
	}
	a.peersMu.RUnlock()
	for _, peer := range peers {
		a.punch(peer)
	}
}

func candidatesOfType(values []protocol.Candidate, candidateType string) []protocol.Candidate {
	result := make([]protocol.Candidate, 0, len(values))
	for _, candidate := range values {
		if candidate.Type == candidateType {
			result = append(result, candidate)
		}
	}
	return result
}

func sameCandidateSet(first, second []protocol.Candidate) bool {
	if len(first) != len(second) {
		return false
	}
	seen := make(map[string]int, len(first))
	for _, candidate := range first {
		seen[candidate.Type+"\x00"+candidate.Addr]++
	}
	for _, candidate := range second {
		key := candidate.Type + "\x00" + candidate.Addr
		if seen[key] == 0 {
			return false
		}
		seen[key]--
	}
	return true
}

func (a *app) discoverSTUNServersAsync(ctx context.Context, value string, timeout time.Duration) ([]stunDiscovery, error) {
	servers := parseSTUNServers(value)
	if len(servers) == 0 {
		return nil, errors.New("no STUN server configured")
	}
	var failures []string
	for _, server := range servers {
		results, err := a.discoverSTUNServerAsync(ctx, server, timeout)
		if err == nil && len(results) > 0 {
			return results, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", server, err))
	}
	return nil, fmt.Errorf("all STUN servers failed (%s)", strings.Join(failures, "; "))
}

func (a *app) discoverSTUNServerAsync(ctx context.Context, server string, timeout time.Duration) ([]stunDiscovery, error) {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	resolveContext, cancelResolve := context.WithTimeout(ctx, timeout)
	targets, err := resolveSTUNTargets(resolveContext, server)
	cancelResolve()
	if err != nil {
		return nil, err
	}
	responses := make(chan stunDiscovery, len(targets))
	transactions := make([][12]byte, 0, len(targets))
	for _, target := range targets {
		request, transaction, requestErr := stun.NewBindingRequest()
		if requestErr != nil {
			return nil, requestErr
		}
		targetCopy := *target
		a.stunMu.Lock()
		a.stunWaiters[transaction] = stunWaiter{expected: &targetCopy, server: server, response: responses}
		a.stunMu.Unlock()
		transactions = append(transactions, transaction)
		if _, sendErr := a.conn.WriteToUDP(request, target); sendErr != nil {
			a.stunMu.Lock()
			delete(a.stunWaiters, transaction)
			a.stunMu.Unlock()
		}
	}
	defer func() {
		a.stunMu.Lock()
		for _, transaction := range transactions {
			delete(a.stunWaiters, transaction)
		}
		a.stunMu.Unlock()
	}()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var grace *time.Timer
	var graceChannel <-chan time.Time
	seen := make(map[string]bool)
	results := make([]stunDiscovery, 0, len(targets))
	for len(results) < len(targets) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			if len(results) == 0 {
				return nil, errors.New("STUN refresh timed out")
			}
			return results, nil
		case <-graceChannel:
			return results, nil
		case result := <-responses:
			if !seen[result.Addr.String()] {
				seen[result.Addr.String()] = true
				results = append(results, result)
			}
			if grace == nil {
				grace = time.NewTimer(250 * time.Millisecond)
				defer grace.Stop()
				graceChannel = grace.C
			}
		}
	}
	return results, nil
}

func (a *app) dispatchSTUNResponse(datagram []byte, remote *net.UDPAddr) bool {
	transaction, recognizable := stun.BindingResponseTransaction(datagram)
	if !recognizable {
		return false
	}
	a.stunMu.Lock()
	waiter, waiting := a.stunWaiters[transaction]
	if waiting && sameUDPAddr(remote, waiter.expected) {
		mapped, err := stun.ParseBindingResponse(datagram, transaction)
		if err == nil {
			delete(a.stunWaiters, transaction)
			a.stunMu.Unlock()
			select {
			case waiter.response <- stunDiscovery{Server: waiter.server, Addr: net.UDPAddrFromAddrPort(mapped)}:
			default:
			}
			return true
		}
	}
	a.stunMu.Unlock()
	return true
}

func discoverSTUNServers(conn *net.UDPConn, value string, timeout time.Duration) ([]stunDiscovery, error) {
	servers := parseSTUNServers(value)
	if len(servers) == 0 {
		return nil, errors.New("no STUN server configured")
	}
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	var failures []string
	for _, server := range servers {
		results, err := discoverSTUNServer(conn, server, timeout)
		if err == nil && len(results) > 0 {
			return results, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", server, err))
	}
	return nil, fmt.Errorf("all STUN servers failed (%s)", strings.Join(failures, "; "))
}

func discoverSTUNServer(conn *net.UDPConn, server string, timeout time.Duration) ([]stunDiscovery, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	targets, err := resolveSTUNTargets(ctx, server)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	defer conn.SetDeadline(time.Time{})

	pending := make(map[[12]byte]*net.UDPAddr, len(targets))
	var sendErrors []string
	for _, target := range targets {
		req, tx, err := stun.NewBindingRequest()
		if err != nil {
			return nil, err
		}
		if _, err := conn.WriteToUDP(req, target); err != nil {
			sendErrors = append(sendErrors, fmt.Sprintf("%s: %v", target, err))
			continue
		}
		pending[tx] = target
	}
	if len(pending) == 0 {
		return nil, fmt.Errorf("send binding request: %s", strings.Join(sendErrors, "; "))
	}

	seen := make(map[string]bool)
	var results []stunDiscovery
	buf := make([]byte, 1500)
	for len(pending) > 0 {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			if len(results) > 0 {
				break
			}
			return nil, err
		}
		if n < 20 {
			continue
		}
		var tx [12]byte
		copy(tx[:], buf[8:20])
		target, ok := pending[tx]
		if !ok || !sameUDPAddr(remote, target) {
			continue
		}
		delete(pending, tx)
		mapped, err := stun.ParseBindingResponse(buf[:n], tx)
		if err != nil {
			continue
		}
		addr := net.UDPAddrFromAddrPort(mapped)
		if !seen[addr.String()] {
			seen[addr.String()] = true
			results = append(results, stunDiscovery{Server: server, Addr: addr})
		}
		if len(results) == 1 && len(pending) > 0 {
			graceDeadline := time.Now().Add(250 * time.Millisecond)
			if graceDeadline.Before(deadline) {
				_ = conn.SetDeadline(graceDeadline)
			}
		}
	}
	if len(results) == 0 {
		return nil, errors.New("no valid binding response")
	}
	sort.Slice(results, func(i, j int) bool {
		leftV6 := results[i].Addr.IP.To4() == nil
		rightV6 := results[j].Addr.IP.To4() == nil
		if leftV6 != rightV6 {
			return leftV6
		}
		return results[i].Addr.String() < results[j].Addr.String()
	})
	return results, nil
}

func parseSTUNServers(value string) []string {
	normalized := strings.NewReplacer(",", " ", ";", " ").Replace(value)
	seen := make(map[string]bool)
	var servers []string
	for _, server := range strings.Fields(normalized) {
		if !seen[server] {
			seen[server] = true
			servers = append(servers, server)
		}
	}
	return servers
}

func parseRelayServers(value string) (*net.UDPAddr, string, error) {
	var udpAddress *net.UDPAddr
	var webSocketURL string
	for _, entry := range strings.FieldsFunc(value, func(value rune) bool {
		return value == ',' || value == ';' || value == '\n' || value == '\r' || value == '\t' || value == ' '
	}) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(entry), "ws://") || strings.HasPrefix(strings.ToLower(entry), "wss://") {
			parsed, err := url.ParseRequestURI(entry)
			if err != nil || parsed.Host == "" || parsed.Path == "" {
				return nil, "", fmt.Errorf("invalid WebSocket relay URL %q", entry)
			}
			if webSocketURL == "" {
				webSocketURL = parsed.String()
			}
			continue
		}
		entry = strings.TrimPrefix(strings.TrimPrefix(entry, "udp://"), "UDP://")
		if udpAddress == nil {
			resolved, err := net.ResolveUDPAddr("udp", entry)
			if err != nil {
				return nil, "", fmt.Errorf("resolve UDP relay %q: %w", entry, err)
			}
			udpAddress = resolved
		}
	}
	return udpAddress, webSocketURL, nil
}

func resolveSTUNTargets(ctx context.Context, server string) ([]*net.UDPAddr, error) {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(server))
	if err != nil {
		return nil, fmt.Errorf("invalid STUN address: %w", err)
	}
	port, err := net.LookupPort("udp", portText)
	if err != nil {
		return nil, fmt.Errorf("invalid STUN port: %w", err)
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	var addresses []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{literal}
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve STUN host: %w", err)
		}
	}
	sort.SliceStable(addresses, func(i, j int) bool {
		return addresses[i].Is6() && !addresses[j].Is6()
	})
	seen := make(map[string]bool)
	var targets []*net.UDPAddr
	for _, address := range addresses {
		if !address.IsValid() || address.IsUnspecified() || address.IsMulticast() || address.IsLinkLocalUnicast() {
			continue
		}
		target := net.UDPAddrFromAddrPort(netip.AddrPortFrom(address, uint16(port)))
		if !seen[target.String()] {
			seen[target.String()] = true
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("STUN host has no usable IPv4 or IPv6 address")
	}
	return targets, nil
}

func appendUniqueCandidate(existing []protocol.Candidate, candidate protocol.Candidate) []protocol.Candidate {
	for _, item := range existing {
		if item.Addr == candidate.Addr {
			return existing
		}
	}
	return append(existing, candidate)
}

func hostname() string {
	name, err := os.Hostname()
	if err != nil || name == "" {
		return "virtual-lan-node"
	}
	return name
}

func writeClientStatus(path string, status protocol.ClientStatus) error {
	if path == "" {
		return errors.New("client status path is empty")
	}
	encoded, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".network-status-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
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
	return os.Rename(temporaryPath, path)
}

func defaultIdentityPath() string {
	configDir, err := os.UserConfigDir()
	if err != nil || configDir == "" {
		return filepath.Join(".virtual-lan", "identity.json")
	}
	return filepath.Join(configDir, "virtual-lan", "identity.json")
}

func (a *app) startTun(ctx context.Context) error {
	a.tunMu.Lock()
	if a.tunStarted {
		a.tunMu.Unlock()
		return nil
	}
	a.tunStarted = true
	a.tunMu.Unlock()
	failed := func(err error) error {
		a.tunMu.Lock()
		a.tunStarted = false
		a.tunMu.Unlock()
		return err
	}

	address, network, ok := a.routes.Local()
	if !ok {
		return failed(errors.New("virtual address has not been assigned"))
	}
	mtu, err := a.wireGuardMTU()
	if err != nil {
		return failed(err)
	}
	// OpenWintun reuses this named adapter after an unclean shutdown. Keeping the
	// configured name stable also prevents retries from leaving hidden adapters.
	adapterName := strings.TrimSpace(a.tunName)
	packetDevice, err := virtualtun.OpenWintun(a.tunDLL, adapterName)
	if err != nil {
		return failed(fmt.Errorf("open Wintun: %w", err))
	}
	// Windows can expose the adapter handle before the IP Helper/netsh layers
	// have finished registering the interface. Give those layers time to catch
	// up, while still allowing shutdown to cancel immediately.
	registrationDelay := time.NewTimer(time.Second)
	select {
	case <-ctx.Done():
		if !registrationDelay.Stop() {
			<-registrationDelay.C
		}
		_ = packetDevice.Close()
		return failed(ctx.Err())
	case <-registrationDelay.C:
	}
	if err := virtualtun.ConfigureIPv4(ctx, adapterName, address, network, mtu); err != nil {
		_ = packetDevice.Close()
		return failed(fmt.Errorf("configure Wintun: %w", err))
	}
	intercept := func(ipPacket []byte) (bool, error) {
		targets, fanout, discard, err := classifyTUNPacket(a.routes, ipPacket)
		if err != nil || discard || !fanout {
			return discard, err
		}
		for _, peerID := range targets {
			if err := a.sendPayload(peerID, packet.TypeIP, ipPacket); err != nil {
				a.logger.Printf("send broadcast packet to peer=%s: %v", peerID, err)
			}
		}
		return true, nil
	}
	engine, err := overlaywg.NewEngine(
		a.identity.PrivateKey(), packetDevice, adapterName, mtu,
		a.sendWireGuard, intercept, a.logger.Printf,
	)
	if err != nil {
		// NewEngine normally closes an adapter after a partial wireguard-go
		// startup. Close defensively as well for validation failures that happen
		// before ownership is transferred.
		_ = packetDevice.Close()
		return failed(fmt.Errorf("initialize WireGuard: %w", err))
	}
	minecraftLANReady := false
	if err := virtualtun.ConfigureMinecraftLANRoute(ctx, adapterName); err != nil {
		a.logger.Printf("Minecraft LAN discovery unavailable: %v", err)
	} else {
		minecraftLANReady = true
		a.logger.Printf("Minecraft LAN discovery ready: multicast=224.0.2.60:4445 adapter=%s", adapterName)
	}
	a.tunMu.Lock()
	a.wgEngine = engine
	a.tunAddress = address
	a.tunNetwork = network
	a.minecraftLAN = minecraftLANReady
	a.tunMu.Unlock()
	a.logger.Printf("WireGuard ready: adapter=%s address=%s network=%s mtu=%d", adapterName, address, network, mtu)
	return nil
}

// classifyTUNPacket discards non-IPv4 and malformed packets without returning
// a fatal TUN read error to wireguard-go. Windows may emit IPv6 control traffic
// on a Wintun adapter even though Virtual LAN configures only IPv4.
func classifyTUNPacket(routes *routing.Table, ipPacket []byte) (targets []string, fanout, discard bool, err error) {
	targets, fanout, err = routes.FanoutTargets(ipPacket)
	if errors.Is(err, routing.ErrInvalidIPv4Packet) {
		return nil, false, true, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	return targets, fanout, false, nil
}

func (a *app) ensureTun(ctx context.Context) error {
	address, network, ok := a.routes.Local()
	if !ok {
		return errors.New("virtual address has not been assigned")
	}
	a.tunMu.RLock()
	started := a.tunStarted
	currentAddress := a.tunAddress
	currentNetwork := a.tunNetwork
	a.tunMu.RUnlock()
	if started && currentAddress == address && currentNetwork == network {
		return nil
	}
	if started {
		a.logger.Printf(
			"virtual network changed: old_address=%s old_network=%s new_address=%s new_network=%s; restarting adapter",
			currentAddress, currentNetwork, address, network,
		)
		a.closeTun()
	}
	return a.startTun(ctx)
}

func (a *app) wireGuardMTU() (int, error) {
	const (
		maxMTU                = 1280
		minimumMTU            = 576
		udpPayloadBudget      = 1200
		wireGuardDataOverhead = 32
	)
	// Size the carrier for a future maximum-length peer so joining peers cannot
	// silently exceed MTU.
	longestPeerID := strings.Repeat("x", protocol.MaxNodeIDLength)
	inner, err := packet.Encode(packet.Packet{
		Type: packet.TypeWireGuard, Room: a.room, Source: a.nodeID, Target: longestPeerID,
	})
	if err != nil {
		return 0, fmt.Errorf("calculate WireGuard carrier size: %w", err)
	}
	carrierOverhead := len(inner)
	if a.relay != nil {
		outer, err := packet.Encode(packet.Packet{
			Type: packet.TypeRelayData, Room: a.room, Source: a.nodeID,
			Target: longestPeerID, Payload: inner,
		})
		if err != nil {
			return 0, fmt.Errorf("calculate relay carrier size: %w", err)
		}
		carrierOverhead = len(outer)
	}
	mtu := udpPayloadBudget - carrierOverhead - wireGuardDataOverhead
	if mtu > maxMTU {
		mtu = maxMTU
	}
	if mtu < minimumMTU {
		return 0, fmt.Errorf("transport metadata leaves no safe WireGuard MTU: calculated %d", mtu)
	}
	return mtu, nil
}

func (a *app) authCredential() string {
	a.credentialMu.RLock()
	roomTicket := a.roomTicket
	a.credentialMu.RUnlock()
	if roomTicket != "" {
		return roomTicket
	}
	return a.token
}

func (a *app) ticketRefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	hadReadError := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			value, err := readRoomTicket(a.ticketFile)
			if err != nil {
				if !hadReadError {
					a.logger.Printf("reload room ticket: %v", err)
					hadReadError = true
				}
				continue
			}
			hadReadError = false
			a.credentialMu.Lock()
			changed := value != a.roomTicket
			a.roomTicket = value
			a.credentialMu.Unlock()
			if changed {
				a.logger.Printf("room ticket reloaded")
			}
		}
	}
}

func readRoomTicket(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" || len(value) > 2048 || strings.ContainsAny(value, "\x00\r\n") {
		return "", errors.New("room ticket file is invalid")
	}
	return value, nil
}

func (a *app) closeTun() {
	a.tunMu.Lock()
	engine := a.wgEngine
	minecraftLAN := a.minecraftLAN
	a.wgEngine = nil
	a.tunStarted = false
	a.tunAddress = netip.Addr{}
	a.tunNetwork = netip.Prefix{}
	a.minecraftLAN = false
	a.tunMu.Unlock()
	if minecraftLAN {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := virtualtun.RemoveMinecraftLANRoute(ctx, a.tunName); err != nil && a.logger != nil {
			a.logger.Printf("remove Minecraft LAN discovery route: %v", err)
		}
		cancel()
	}
	if engine != nil {
		_ = engine.Close()
	}
}

func sameUDPAddr(a, b *net.UDPAddr) bool {
	return a != nil && b != nil && a.Port == b.Port && a.IP.Equal(b.IP)
}

func watchStopFile(ctx context.Context, cancel context.CancelFunc, path string) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(path); err == nil {
				cancel()
				return
			}
		}
	}
}
