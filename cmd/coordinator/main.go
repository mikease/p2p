package main

import (
	"flag"
	"log"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"virtual-lan/control/audit"
	"virtual-lan/control/protocol"
	controlserver "virtual-lan/control/server"
	"virtual-lan/control/social"
	"virtual-lan/control/ticket"
	"virtual-lan/internal/serverconfig"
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
	adminTokenValue, err := serverconfig.Secret("VIRTUAL_LAN_ADMIN_TOKEN")
	if err != nil {
		log.Fatal(err)
	}
	defaultSocialState := os.Getenv("VIRTUAL_LAN_SOCIAL_STATE")
	if defaultSocialState == "" {
		defaultSocialState = "bin/coordinator-social.json"
	}
	defaultAuditLog := os.Getenv("VIRTUAL_LAN_AUDIT_LOG")
	if defaultAuditLog == "" {
		defaultAuditLog = "bin/coordinator-audit.jsonl"
	}
	defaultLeaseState := os.Getenv("VIRTUAL_LAN_LEASE_STATE")
	if defaultLeaseState == "" {
		defaultLeaseState = "bin/coordinator-leases.json"
	}
	defaultNetworkPolicy := strings.ToLower(strings.TrimSpace(os.Getenv("VIRTUAL_LAN_NETWORK_POLICY")))
	if defaultNetworkPolicy == "" {
		defaultNetworkPolicy = protocol.NetworkPolicySocial
	}
	listen := flag.String("listen", ":8080", "HTTP listen address")
	token := flag.String("token", deploymentToken, "shared API token")
	peerTTL := flag.Duration("peer-ttl", 15*time.Second, "time before an offline peer is removed")
	ipPool := flag.String("ip-pool", "10.231.0.0/16", "virtual IPv4 allocation pool")
	socialState := flag.String("social-state", defaultSocialState, "persistent user, friend, and room state")
	auditLog := flag.String("audit-log", defaultAuditLog, "append-only security audit JSONL path")
	leaseState := flag.String("lease-state", defaultLeaseState, "persistent virtual IP lease state")
	networkPolicy := flag.String("network-policy", defaultNetworkPolicy, "global mesh access policy: all, social, or account")
	ticketSecret := flag.String("ticket-secret", ticketSecretValue, "server-only room ticket signing secret (32+ characters)")
	internalToken := flag.String("internal-token", internalTokenValue, "server-only relay introspection token (defaults to ticket secret)")
	adminToken := flag.String("admin-token", adminTokenValue, "server-only account administration token (32+ characters enables admin API)")
	introspectionRate := flag.Int("introspection-rate", 200, "ticket introspection requests per second per source")
	introspectionBurst := flag.Int("introspection-burst", 400, "ticket introspection burst per source")
	registerRate := flag.Int("register-rate", 1, "account registrations per second per source")
	registerBurst := flag.Int("register-burst", 3, "account registration burst per source")
	loginRate := flag.Int("login-rate", 5, "account login attempts per second per source")
	loginBurst := flag.Int("login-burst", 10, "account login burst per source")
	ticketTTL := flag.Duration("ticket-ttl", 10*time.Minute, "short-lived room ticket duration")
	flag.Parse()
	*networkPolicy = strings.ToLower(strings.TrimSpace(*networkPolicy))
	if *networkPolicy != protocol.NetworkPolicyAll && *networkPolicy != protocol.NetworkPolicySocial && *networkPolicy != protocol.NetworkPolicyAccount {
		log.Fatalf("invalid global network policy %q: use all, social, or account", *networkPolicy)
	}

	logger := log.New(os.Stdout, "coordinator: ", log.LstdFlags|log.Lmicroseconds)
	prefix, err := netip.ParsePrefix(*ipPool)
	if err != nil {
		logger.Fatalf("invalid IP pool: %v", err)
	}
	store, err := controlserver.NewStoreWithPersistentLeases(*peerTTL, prefix, *leaseState)
	if err != nil {
		logger.Fatal(err)
	}
	socialStore, err := social.NewStore(*socialState)
	if err != nil {
		logger.Fatalf("load social state: %v", err)
	}
	var ticketManager *ticket.Manager
	if *ticketSecret != "" {
		ticketManager, err = ticket.New(*ticketSecret, *ticketTTL)
		if err != nil {
			logger.Fatalf("configure room tickets: %v", err)
		}
	}
	if ticketManager != nil && *internalToken == "" {
		*internalToken = *ticketSecret
	}
	if ticketManager != nil && len(*internalToken) < 32 {
		logger.Fatal("internal token must contain at least 32 characters when room tickets are enabled")
	}
	if *adminToken != "" && len(*adminToken) < 32 {
		logger.Fatal("admin token must contain at least 32 characters")
	}
	auditLogger, err := audit.New(*auditLog)
	if err != nil {
		logger.Fatalf("configure security audit: %v", err)
	}
	registerLimiter := controlserver.NewRateLimiter(*registerRate, *registerBurst)
	loginLimiter := controlserver.NewRateLimiter(*loginRate, *loginBurst)
	socialAPI := &social.API{
		Store: socialStore, DeploymentToken: *token, Logger: logger,
		Audit: auditLogger, Tickets: ticketManager, Events: social.NewEventHub(),
		AllowRegister: registerLimiter.Allow, AllowLogin: loginLimiter.Allow,
	}
	api := &controlserver.HTTP{
		Store: store, Token: *token, InternalToken: *internalToken, AdminToken: *adminToken,
		Logger: logger, Audit: auditLogger, Social: socialAPI, Tickets: ticketManager, NetworkPolicy: *networkPolicy,
		IntrospectionLimiter: controlserver.NewRateLimiter(*introspectionRate, *introspectionBurst),
	}
	server := &http.Server{
		Addr:              *listen,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	logger.Printf("listening on %s virtual-ip-pool=%s network-policy=%s room-ticket-enforcement=%t admin-api=%t audit=%s", *listen, prefix.Masked(), *networkPolicy, ticketManager != nil, *adminToken != "", *auditLog)
	logger.Fatal(server.ListenAndServe())
}
