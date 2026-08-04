package dockerdeploy

import (
	"os"
	"strings"
	"testing"
)

func TestComposeKeepsControlPlanePrivate(t *testing.T) {
	data, err := os.ReadFile("compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	compose := string(data)
	required := []string{
		"VIRTUAL_LAN_TOKEN_FILE: /run/secrets/deployment_token",
		"VIRTUAL_LAN_TICKET_SECRET_FILE: /run/secrets/ticket_secret",
		"VIRTUAL_LAN_INTERNAL_TOKEN_FILE: /run/secrets/internal_token",
		"- server_data:/data",
		"internal: true",
		"condition: service_healthy",
		"-network-policy=${VIRTUAL_LAN_NETWORK_POLICY:-social}",
		"3478/udp",
		"3479/udp",
		"127.0.0.1:${VIRTUAL_LAN_RELAY_HTTP_PORT:-18081}:8081/tcp",
		"- -http-listen=:8081",
		"- -region=${VIRTUAL_LAN_RELAY_REGION:-default}",
	}
	for _, value := range required {
		if !strings.Contains(compose, value) {
			t.Errorf("compose.yml must contain %q", value)
		}
	}
	if strings.Contains(compose, "8080:8080") {
		t.Fatal("coordinator port 8080 must not be published directly")
	}
}

func TestCaddyBlocksInternalAndAdminRoutes(t *testing.T) {
	data, err := os.ReadFile("Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	config := string(data)
	for _, route := range []string{"/v1/tickets/introspect", "/v1/admin/*"} {
		if !strings.Contains(config, route) {
			t.Errorf("Caddyfile must block %s", route)
		}
	}
	if !strings.Contains(config, "reverse_proxy coordinator:8080") {
		t.Fatal("Caddyfile must proxy public API to the coordinator")
	}
	if !strings.Contains(config, "@relay path /v1/relay") || !strings.Contains(config, "reverse_proxy @relay relay:8081") {
		t.Fatal("Caddyfile must proxy the public WebSocket relay path to relay:8081")
	}
}

func TestOpenRestyOverlayPublishesCoordinatorOnlyOnLoopback(t *testing.T) {
	data, err := os.ReadFile("compose.openresty.yml")
	if err != nil {
		t.Fatal(err)
	}
	config := string(data)
	if !strings.Contains(config, `127.0.0.1:${VIRTUAL_LAN_COORDINATOR_HTTP_PORT:-18080}:8080/tcp`) {
		t.Fatal("OpenResty overlay must publish the coordinator on loopback")
	}
	if strings.Contains(config, `0.0.0.0:`) {
		t.Fatal("OpenResty overlay must not publish the coordinator on a public interface")
	}
	if !strings.Contains(config, "- edge") || !strings.Contains(config, "- backend") {
		t.Fatal("OpenResty overlay must attach the coordinator to edge and backend networks")
	}
}

func TestDockerfileBuildsOnlyServerPrograms(t *testing.T) {
	data, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	file := string(data)
	for _, program := range []string{"./cmd/coordinator", "./cmd/stun-server", "./cmd/relay-server"} {
		if !strings.Contains(file, program) {
			t.Errorf("Dockerfile must build %s", program)
		}
	}
	for _, forbidden := range []string{"./cmd/client", "./cmd/desktop", "./cmd/wails-desktop"} {
		if strings.Contains(file, forbidden) {
			t.Errorf("Dockerfile must not build Windows/client program %s", forbidden)
		}
	}
}

func TestOptionalQUICOverlayRequiresCertificateAndPublishesUDP(t *testing.T) {
	data, err := os.ReadFile("compose.quic.yml")
	if err != nil {
		t.Fatal(err)
	}
	config := string(data)
	for _, required := range []string{
		"-quic-listen=:3480", "-quic-cert=/run/certs/quic.crt", "-quic-key=/run/certs/quic.key",
		"VIRTUAL_LAN_RELAY_QUIC_PORT:-3480", "VIRTUAL_LAN_QUIC_CERT_PATH", "VIRTUAL_LAN_QUIC_KEY_PATH",
		"-region=${VIRTUAL_LAN_RELAY_REGION:-default}",
	} {
		if !strings.Contains(config, required) {
			t.Errorf("compose.quic.yml must contain %q", required)
		}
	}
}

func TestSecretInitializerSupportsNonRootContainers(t *testing.T) {
	data, err := os.ReadFile("init-secrets.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, "chmod 700 \"$SECRET_DIR\"") {
		t.Fatal("secret directory must be private on the host")
	}
	if !strings.Contains(script, "chmod 444 \"$path\"") {
		t.Fatal("file-backed Compose secrets must be readable by the non-root container user")
	}
}
