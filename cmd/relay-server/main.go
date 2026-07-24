package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"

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
	logger.Printf("listening on %s room-ticket-enforcement=%t", conn.LocalAddr(), *ticketSecret != "")

	var registry *relay.Registry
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
		registry = relay.NewAuthorizedRegistry(func(room, source, credential string) bool {
			if _, err := manager.Verify(credential, room, source); err != nil {
				return false
			}
			return introspector.Check(room, source, credential) == nil
		}, 30*time.Second)
	} else {
		registry = relay.NewRegistry(*token, 30*time.Second)
	}
	if *bandwidthRate < 0 || *bandwidthBurst < 0 {
		logger.Fatal("relay bandwidth values must not be negative")
	}
	registry.SetBandwidthLimit(*bandwidthRate, *bandwidthBurst)
	logger.Printf("per-node bandwidth rate=%dB/s burst=%dB", *bandwidthRate, *bandwidthBurst)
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
