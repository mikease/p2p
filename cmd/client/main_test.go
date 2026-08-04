package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"virtual-lan/client/device"
	"virtual-lan/client/gameprofile"
	"virtual-lan/client/routing"
	"virtual-lan/control/protocol"
	"virtual-lan/transport/packet"
	"virtual-lan/transport/pathmanager"
	"virtual-lan/transport/relaypath"
	"virtual-lan/transport/stun"
	"virtual-lan/tunnel/secure"
)

func TestHeartbeatQueuesVirtualAdapterWork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/heartbeat" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(protocol.HeartbeatResponse{
			VirtualIP: "10.231.0.2",
			Network:   "10.231.0.0/16",
		})
	}))
	defer server.Close()

	identity, err := device.LoadOrCreate(filepath.Join(t.TempDir(), "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	cryptoManager, err := secure.New(identity.PrivateKey(), "alice", "room")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{
		room: "room", nodeID: "alice", name: "Alice", coordURL: server.URL,
		http: server.Client(), logger: log.New(io.Discard, "", 0), crypto: cryptoManager,
		routes: routing.New(), paths: pathmanager.New(time.Minute), peers: make(map[string]protocol.Peer),
		tunEnabled: true, tunUpdates: make(chan struct{}, 1),
	}

	if err := a.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(a.tunUpdates) != 1 {
		t.Fatal("heartbeat did not queue virtual adapter work")
	}
	if a.tunStarted || a.wgEngine != nil {
		t.Fatal("heartbeat started Wintun synchronously")
	}
}

func TestStatusPeerSnapshotStripsICECredentials(t *testing.T) {
	peers := []protocol.Peer{{
		NodeID: "bob", Candidates: []protocol.Candidate{{Type: "host", Addr: "192.0.2.1:1234"}},
		ICE:       &protocol.ICESession{Generation: "g", Ufrag: "u", Password: "secret", Candidates: []string{"candidate"}},
		ICEOffers: map[string]protocol.ICESession{"alice": {Generation: "g", Ufrag: "u", Password: "secret"}},
	}}
	got := statusPeerSnapshot(peers)
	if len(got) != 1 || got[0].ICE != nil || got[0].ICEOffers != nil {
		t.Fatalf("ICE credentials remained in status: %#v", got)
	}
	got[0].Candidates[0].Addr = "changed"
	if peers[0].Candidates[0].Addr == "changed" {
		t.Fatal("status snapshot aliases peer candidates")
	}
}

func TestWireGuardMTUFitsRelayedDatagramBudget(t *testing.T) {
	a := &app{
		room: "game-1", nodeID: "0123456789abcdef",
		token: "local-development-only", relays: map[string]*relayRuntime{"udp-1": {}},
	}
	mtu, err := a.wireGuardMTU()
	if err != nil {
		t.Fatal(err)
	}
	longestPeerID := strings.Repeat("x", 128)
	inner, err := packet.Encode(packet.Packet{
		Type: packet.TypeWireGuard, Room: a.room, Source: a.nodeID,
		Target: longestPeerID, Payload: make([]byte, mtu+32),
	})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := packet.Encode(packet.Packet{
		Type: packet.TypeRelayData, Room: a.room, Source: a.nodeID,
		Target: longestPeerID, Payload: inner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(outer) > 1200 {
		t.Fatalf("relayed packet size=%d mtu=%d; want <= 1200", len(outer), mtu)
	}
}

func TestWireGuardCarrierUsesDirectPath(t *testing.T) {
	sender := listenTestUDP(t)
	receiver := listenTestUDP(t)
	a := &app{
		room: "room", nodeID: "alice", conn: sender,
		paths: pathmanager.New(time.Minute),
	}
	a.paths.Observe("bob", receiver.LocalAddr().(*net.UDPAddr), 0)
	want := []byte{1, 2, 3, 4}
	if err := a.sendWireGuard("bob", want); err != nil {
		t.Fatal(err)
	}
	received := readTestPacket(t, receiver)
	if received.Type != packet.TypeWireGuard || received.Source != "alice" || received.Target != "bob" || string(received.Payload) != string(want) {
		t.Fatalf("unexpected direct packet: %#v", received)
	}
}

func TestWireGuardCarrierUsesRelayFallback(t *testing.T) {
	sender := listenTestUDP(t)
	relay := listenTestUDP(t)
	a := &app{
		room: "room", nodeID: "alice", token: "secret", conn: sender,
		paths: pathmanager.New(time.Minute),
	}
	configureTestUDPRelay(a, relay.LocalAddr().(*net.UDPAddr))
	want := []byte{5, 6, 7, 8}
	if err := a.sendWireGuard("bob", want); err != nil {
		t.Fatal(err)
	}
	outer := readTestPacket(t, relay)
	if outer.Type != packet.TypeRelayData || outer.Token != "" || outer.Target != "bob" {
		t.Fatalf("unexpected relay packet: %#v", outer)
	}
	inner, err := packet.Decode(outer.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if inner.Type != packet.TypeWireGuard || inner.Source != "alice" || inner.Target != "bob" || string(inner.Payload) != string(want) {
		t.Fatalf("unexpected relayed WireGuard packet: %#v", inner)
	}
}

func TestScopedRoomTicketTakesPrecedenceOverLegacyToken(t *testing.T) {
	a := &app{token: "legacy", roomTicket: "scoped-ticket"}
	if got := a.authCredential(); got != "scoped-ticket" {
		t.Fatalf("credential=%q; want scoped ticket", got)
	}
	a.roomTicket = ""
	if got := a.authCredential(); got != "legacy" {
		t.Fatalf("credential=%q; want legacy fallback", got)
	}
}

func TestRoomTicketFileReloadsWithoutRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "room-ticket.txt")
	if err := os.WriteFile(path, []byte("first-ticket"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &app{
		token: "legacy", roomTicket: "first-ticket", ticketFile: path,
		logger: log.New(io.Discard, "", 0),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.ticketRefreshLoop(ctx)
	if err := os.WriteFile(path, []byte("second-ticket"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.authCredential() == "second-ticket" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("ticket was not reloaded; credential=%q", a.authCredential())
}

func TestClientStatusIsAtomicallyReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network-status.json")
	first := protocol.ClientStatus{RoomID: "room-1", NodeID: "alice", VirtualIP: "10.231.0.2", UpdatedAt: time.Now().UTC()}
	if err := writeClientStatus(path, first); err != nil {
		t.Fatal(err)
	}
	second := protocol.ClientStatus{
		RoomID: "room-1", NodeID: "alice", VirtualIP: "10.231.0.3", DirectPeers: []string{"bob"},
		RelayAvailable: true, UpdatedAt: time.Now().UTC(),
	}
	if err := writeClientStatus(path, second); err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored protocol.ClientStatus
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.VirtualIP != second.VirtualIP {
		t.Fatalf("stored status=%#v", stored)
	}
	if !stored.RelayAvailable || len(stored.DirectPeers) != 1 || stored.DirectPeers[0] != "bob" {
		t.Fatalf("stored path metadata=%#v", stored)
	}
}

func TestExpiredDirectPathFallsBackToRelay(t *testing.T) {
	sender := listenTestUDP(t)
	staleDirect := listenTestUDP(t)
	relay := listenTestUDP(t)
	a := &app{
		room: "room", nodeID: "alice", token: "secret", conn: sender,
		paths: pathmanager.New(-time.Second),
	}
	configureTestUDPRelay(a, relay.LocalAddr().(*net.UDPAddr))
	a.paths.Observe("bob", staleDirect.LocalAddr().(*net.UDPAddr), 0)
	if err := a.sendWireGuard("bob", []byte{9, 8, 7}); err != nil {
		t.Fatal(err)
	}
	outer := readTestPacket(t, relay)
	if outer.Type != packet.TypeRelayData || outer.Target != "bob" {
		t.Fatalf("unexpected fallback packet: %#v", outer)
	}
}

func TestClassifyTUNPacketDiscardsNonIPv4WithoutClosingWireGuard(t *testing.T) {
	table := routing.New()
	if err := table.Update("10.231.0.1", "10.231.0.0/24", []protocol.Peer{{NodeID: "bob", VirtualIP: "10.231.0.2"}}); err != nil {
		t.Fatal(err)
	}

	for _, packet := range [][]byte{
		{0x60, 0, 0, 0}, // IPv6 traffic emitted by Windows on the adapter.
		{0x45},          // Truncated IPv4 packet.
	} {
		targets, fanout, discard, err := classifyTUNPacket(table, nil, packet)
		if err != nil || !discard || fanout || len(targets) != 0 {
			t.Fatalf("targets=%v fanout=%v discard=%v err=%v", targets, fanout, discard, err)
		}
	}
}

func TestClassifyTUNPacketFansOutMinecraftLANAnnouncement(t *testing.T) {
	table := routing.New()
	if err := table.Update("10.231.0.1", "10.231.0.0/24", []protocol.Peer{{NodeID: "bob", VirtualIP: "10.231.0.2"}}); err != nil {
		t.Fatal(err)
	}
	announcement := make([]byte, 28)
	announcement[0] = 0x45
	announcement[2], announcement[3] = 0, 28
	announcement[9] = 17
	copy(announcement[12:16], []byte{10, 231, 0, 1})
	copy(announcement[16:20], []byte{224, 0, 2, 60})
	announcement[22], announcement[23] = 0x11, 0x5d
	announcement[24], announcement[25] = 0, 8
	profiles, err := gameprofile.Parse("minecraft-java")
	if err != nil {
		t.Fatal(err)
	}

	targets, fanout, discard, err := classifyTUNPacket(table, profiles, announcement)
	if err != nil || discard || !fanout || len(targets) != 1 || targets[0] != "bob" {
		t.Fatalf("targets=%v fanout=%v discard=%v err=%v", targets, fanout, discard, err)
	}
	announcement[23]++
	targets, fanout, discard, err = classifyTUNPacket(table, profiles, announcement)
	if err != nil || !discard || fanout || len(targets) != 0 {
		t.Fatalf("unauthorized discovery targets=%v fanout=%v discard=%v err=%v", targets, fanout, discard, err)
	}
}

func TestDiscoverSTUNServersFallsBackWithoutWaitingForEveryTarget(t *testing.T) {
	server := listenTestUDP(t)
	go func() {
		buffer := make([]byte, 1500)
		n, remote, err := server.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		observed, ok := stun.AddrPortFromUDP(remote)
		if !ok {
			return
		}
		response, err := stun.BindingResponse(buffer[:n], observed)
		if err == nil {
			_, _ = server.WriteToUDP(response, remote)
		}
	}()

	client := listenTestUDP(t)
	dead := "127.0.0.1:1"
	value := dead + ", " + server.LocalAddr().String()
	started := time.Now()
	results, err := discoverSTUNServers(client, value, 120*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Server != server.LocalAddr().String() {
		t.Fatalf("unexpected discoveries: %#v", results)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("fallback took too long: %v", elapsed)
	}
}

func TestAsynchronousSTUNRefreshSharesTransportSocket(t *testing.T) {
	server := listenTestUDP(t)
	go func() {
		buffer := make([]byte, 1500)
		n, remote, err := server.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		observed, ok := stun.AddrPortFromUDP(remote)
		if !ok {
			return
		}
		response, err := stun.BindingResponse(buffer[:n], observed)
		if err == nil {
			_, _ = server.WriteToUDP(response, remote)
		}
	}()
	client := listenTestUDP(t)
	a := &app{conn: client, stunWaiters: make(map[[12]byte]stunWaiter), logger: log.New(io.Discard, "", 0)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.readLoop(ctx)
	results, err := a.discoverSTUNServersAsync(ctx, server.LocalAddr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Server != server.LocalAddr().String() || results[0].Addr.Port != client.LocalAddr().(*net.UDPAddr).Port {
		t.Fatalf("asynchronous discoveries=%#v", results)
	}
}

func TestParseSTUNServersDeduplicatesCommaSemicolonAndWhitespace(t *testing.T) {
	got := parseSTUNServers("one.example:3478, two.example:19302;one.example:3478\n[2001:db8::1]:3478")
	want := []string{"one.example:3478", "two.example:19302", "[2001:db8::1]:3478"}
	if len(got) != len(want) {
		t.Fatalf("servers=%v; want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("servers=%v; want %v", got, want)
		}
	}
}

func TestRelayAvailabilityRequiresRecentAcknowledgement(t *testing.T) {
	endpoint := relaypath.Endpoint{ID: "udp-1", Transport: relaypath.TransportUDP, Address: "192.0.2.50:3479"}
	a := &app{relays: map[string]*relayRuntime{endpoint.ID: {endpoint: endpoint, udp: &net.UDPAddr{IP: net.ParseIP("192.0.2.50"), Port: 3479}}}, relayPaths: relaypath.New([]relaypath.Endpoint{endpoint}, 12*time.Second)}
	if a.relayAvailable() {
		t.Fatal("configured relay was reported available before acknowledgement")
	}
	a.relayPaths.Probe(endpoint.ID, time.Now().Add(-20*time.Millisecond))
	a.observeRelayAck(endpoint.ID)
	if !a.relayAvailable() {
		t.Fatal("recent relay acknowledgement was not reported available")
	}
	a.relayPaths.Ack(endpoint.ID, time.Now().Add(-13*time.Second))
	if a.relayAvailable() {
		t.Fatal("expired relay acknowledgement remained available")
	}
}

func TestParseRelayServersSupportsUDPAndWebSocketFallback(t *testing.T) {
	endpoints, runtimes, err := parseRelayEndpoints("192.0.2.50:3479, wss://relay.example.test/v1/relay")
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 2 || runtimes[endpoints[0].ID].udp.String() != "192.0.2.50:3479" || endpoints[1].Address != "wss://relay.example.test/v1/relay" {
		t.Fatalf("unexpected relay endpoints: endpoints=%#v runtimes=%#v", endpoints, runtimes)
	}
}

func TestRelayAvailabilityAcceptsRecentWebSocketAcknowledgement(t *testing.T) {
	endpoint := relaypath.Endpoint{ID: "wss-1", Transport: relaypath.TransportWSS, Address: "wss://relay.example.test/v1/relay"}
	a := &app{relays: map[string]*relayRuntime{endpoint.ID: {endpoint: endpoint}}, relayPaths: relaypath.New([]relaypath.Endpoint{endpoint}, 12*time.Second)}
	if a.relayAvailable() {
		t.Fatal("configured WebSocket relay was reported available before acknowledgement")
	}
	a.relayPaths.Probe(endpoint.ID, time.Now().Add(-20*time.Millisecond))
	a.observeRelayAck(endpoint.ID)
	if !a.relayAvailable() {
		t.Fatal("recent WebSocket relay acknowledgement was not reported available")
	}
}

func TestPeerTransportPathReportsExactTransport(t *testing.T) {
	online := protocol.Peer{NodeID: "peer", UpdatedAt: time.Now()}
	offline := protocol.Peer{NodeID: "peer"}
	for _, test := range []struct {
		name      string
		peer      protocol.Peer
		direct    bool
		relayPath string
		want      string
	}{
		{name: "p2p", peer: online, direct: true, relayPath: protocol.PeerPathWSSRelay, want: protocol.PeerPathP2P},
		{name: "udp relay", peer: online, relayPath: protocol.PeerPathUDPRelay, want: protocol.PeerPathUDPRelay},
		{name: "quic relay", peer: online, relayPath: protocol.PeerPathQUICRelay, want: protocol.PeerPathQUICRelay},
		{name: "wss relay", peer: online, relayPath: protocol.PeerPathWSSRelay, want: protocol.PeerPathWSSRelay},
		{name: "no path", peer: online, want: protocol.PeerPathOffline},
		{name: "offline beats relay", peer: offline, relayPath: protocol.PeerPathUDPRelay, want: protocol.PeerPathOffline},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := peerTransportPath(test.peer, test.direct, test.relayPath); got != test.want {
				t.Fatalf("path=%q; want %q", got, test.want)
			}
		})
	}
}

func listenTestUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func configureTestUDPRelay(a *app, address *net.UDPAddr) {
	endpoint := relaypath.Endpoint{ID: "udp-1", Transport: relaypath.TransportUDP, Address: address.String()}
	a.relays = map[string]*relayRuntime{endpoint.ID: {endpoint: endpoint, udp: address}}
	a.relayPaths = relaypath.New([]relaypath.Endpoint{endpoint}, 12*time.Second)
}

func readTestPacket(t *testing.T, conn *net.UDPConn) packet.Packet {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 64<<10)
	n, _, err := conn.ReadFromUDP(buffer)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := packet.Decode(buffer[:n])
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}
