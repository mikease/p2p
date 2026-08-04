package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	quic "github.com/quic-go/quic-go"
	"golang.org/x/net/websocket"
	"virtual-lan/control/ticket"
	"virtual-lan/internal/serverconfig"
	"virtual-lan/transport/packet"
	"virtual-lan/transport/relay"
)

func main() {
	deploymentToken, err := serverconfig.Secret("VIRTUAL_LAN_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	ticketSecretValue, err := serverconfig.Secret("VIRTUAL_LAN_TICKET_SECRET")
	if err != nil {
		log.Fatal(err)
	}
	internalTokenValue, err := serverconfig.Secret("VIRTUAL_LAN_INTERNAL_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	defaultIntrospectionURL := os.Getenv("VIRTUAL_LAN_TICKET_INTROSPECTION_URL")
	if defaultIntrospectionURL == "" {
		defaultIntrospectionURL = "http://127.0.0.1:8080/v1/tickets/introspect"
	}
	listen := flag.String("listen", ":3479", "UDP listen address")
	httpListen := flag.String("http-listen", ":8081", "HTTP listen address for health checks and WebSocket relay")
	quicListen := flag.String("quic-listen", "", "optional QUIC datagram relay listen address, for example :3480")
	quicCert := flag.String("quic-cert", "", "TLS certificate PEM for the QUIC relay")
	quicKey := flag.String("quic-key", "", "TLS private key PEM for the QUIC relay")
	region := flag.String("region", "", "operator-defined relay region shown in health checks and logs")
	token := flag.String("token", deploymentToken, "shared relay token")
	ticketSecret := flag.String("ticket-secret", ticketSecretValue, "server-only room ticket signing secret (32+ characters)")
	ticketTTL := flag.Duration("ticket-ttl", 10*time.Minute, "maximum accepted room ticket duration")
	introspectionURL := flag.String("ticket-introspection-url", defaultIntrospectionURL, "coordinator room ticket introspection endpoint")
	internalToken := flag.String("internal-token", internalTokenValue, "server-only introspection token (defaults to ticket secret)")
	bandwidthRate := flag.Int64("bandwidth-rate", 32<<20, "per-node relayed payload bytes per second; 0 disables")
	bandwidthBurst := flag.Int64("bandwidth-burst", 4<<20, "per-node relay burst bytes (minimum 65536)")
	flag.Parse()
	logger := log.New(os.Stdout, "relay: ", log.LstdFlags|log.Lmicroseconds)
	addr, err := net.ResolveUDPAddr("udp", *listen)
	if err != nil {
		logger.Fatal(err)
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		logger.Fatal(err)
	}
	defer conn.Close()
	logger.Printf("listening on %s region=%q room-ticket-enforcement=%t", conn.LocalAddr(), *region, *ticketSecret != "")

	var authorize func(room, source, credential string) bool
	if *ticketSecret != "" {
		manager, err := ticket.New(*ticketSecret, *ticketTTL)
		if err != nil {
			logger.Fatalf("configure room tickets: %v", err)
		}
		if *internalToken == "" {
			*internalToken = *ticketSecret
		}
		introspector := &relay.Introspector{
			URL: *introspectionURL, InternalToken: *internalToken,
			Client: &http.Client{Timeout: 3 * time.Second},
		}
		authorize = func(room, source, credential string) bool {
			if _, err := manager.Verify(credential, room, source); err != nil {
				return false
			}
			return introspector.Check(room, source, credential) == nil
		}
	} else {
		authorize = func(_, _, credential string) bool {
			return *token == "" || subtle.ConstantTimeCompare([]byte(credential), []byte(*token)) == 1
		}
	}
	registry := relay.NewAuthorizedRegistry(authorize, 30*time.Second)
	webSocketHub := relay.NewAuthorizedWebSocketHub(authorize, 30*time.Second)
	quicHub := relay.NewAuthorizedQUICHub(authorize, 30*time.Second)
	if *bandwidthRate < 0 || *bandwidthBurst < 0 {
		logger.Fatal("relay bandwidth values must not be negative")
	}
	registry.SetBandwidthLimit(*bandwidthRate, *bandwidthBurst)
	webSocketHub.SetBandwidthLimit(*bandwidthRate, *bandwidthBurst)
	quicHub.SetBandwidthLimit(*bandwidthRate, *bandwidthBurst)
	logger.Printf("per-node bandwidth rate=%dB/s burst=%dB", *bandwidthRate, *bandwidthBurst)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(struct {
			Status    string `json:"status"`
			Region    string `json:"region,omitempty"`
			UDP       bool   `json:"udp"`
			QUIC      bool   `json:"quic"`
			WebSocket bool   `json:"websocket"`
		}{Status: "ok", Region: *region, UDP: true, QUIC: *quicListen != "", WebSocket: true})
	})
	mux.Handle("/v1/relay", websocket.Handler(webSocketHub.Serve))
	httpServer := &http.Server{
		Addr:              *httpListen,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       45 * time.Second,
	}
	go func() {
		logger.Printf("WebSocket relay listening on %s path=/v1/relay", *httpListen)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatalf("WebSocket relay: %v", err)
		}
	}()
	if *quicListen != "" {
		if *quicCert == "" || *quicKey == "" {
			logger.Fatal("QUIC relay requires both -quic-cert and -quic-key")
		}
		certificate, err := tls.LoadX509KeyPair(*quicCert, *quicKey)
		if err != nil {
			logger.Fatalf("load QUIC TLS certificate: %v", err)
		}
		listener, err := quic.ListenAddr(*quicListen, &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certificate}, NextProtos: []string{relay.QUICALPN},
		}, &quic.Config{EnableDatagrams: true, MaxIdleTimeout: 45 * time.Second, KeepAlivePeriod: 10 * time.Second})
		if err != nil {
			logger.Fatalf("listen QUIC relay: %v", err)
		}
		logger.Printf("QUIC datagram relay listening on %s", listener.Addr())
		go func() {
			for {
				connection, err := listener.Accept(context.Background())
				if err != nil {
					logger.Printf("accept QUIC relay connection: %v", err)
					return
				}
				go quicHub.ServeConn(connection.Context(), connection)
			}
		}()
	}
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			registry.Prune()
		}
	}()
	buf := make([]byte, 64<<10)
	registrationSlots := make(chan struct{}, 32)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			logger.Printf("read: %v", err)
			continue
		}
		if decoded, decodeErr := packet.Decode(buf[:n]); decodeErr == nil && decoded.Type == packet.TypeRelayRegister {
			datagram := append([]byte(nil), buf[:n]...)
			remoteCopy := *remote
			select {
			case registrationSlots <- struct{}{}:
				go func() {
					defer func() { <-registrationSlots }()
					ack, accepted := registry.Handle(datagram, &remoteCopy)
					if accepted {
						if _, err := conn.WriteToUDP(ack.Payload, ack.Target); err != nil {
							logger.Printf("acknowledge registration to %s: %v", ack.Target, err)
						}
					}
				}()
			default:
				// Drop excess registration work instead of letting external
				// introspection stall encrypted relay data forwarding.
			}
			continue
		}
		forward, ok := registry.Handle(buf[:n], remote)
		if ok {
			if _, err := conn.WriteToUDP(forward.Payload, forward.Target); err != nil {
				logger.Printf("forward to %s: %v", forward.Target, err)
			}
		}
	}
}
