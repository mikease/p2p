package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigRequiresHTTPSForRemoteHub(t *testing.T) {
	config := validConfig(t)
	config.HubURL = "http://example.test:8091"
	path := writeConfig(t, config)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("remote insecure hub was accepted")
	}
}

func TestLoadConfigAllowsExplicitLoopbackSmokeTest(t *testing.T) {
	config := validConfig(t)
	config.AllowInsecureHTTP = true
	config.HubURL = "http://127.0.0.1:8091"
	config.Coordinator = "http://localhost:8080"
	path := writeConfig(t, config)
	loaded, err := loadConfig(path)
	if err != nil || loaded.AgentID != config.AgentID {
		t.Fatalf("loaded=%#v err=%v", loaded, err)
	}
}

func TestDeviceCredentialIsPersistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials", "device.txt")
	first, err := loadOrCreateCredential(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadOrCreateCredential(path)
	if err != nil || first != second || len(first) < 32 {
		t.Fatalf("first=%q second=%q err=%v", first, second, err)
	}
}

func validConfig(t *testing.T) Config {
	t.Helper()
	directory := t.TempDir()
	token := filepath.Join(directory, "deployment-token.txt")
	if err := os.WriteFile(token, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{
		HubURL: "https://hub.example.test", AgentID: "alice", HubTokenFile: filepath.Join(directory, "hub-token.txt"),
		ClientPath: filepath.Join(directory, "client.exe"), Coordinator: "https://coordinator.example.test", Room: "mesh-global",
		StateFile: filepath.Join(directory, "identity.json"), DeploymentTokenFile: token,
	}
}

func writeConfig(t *testing.T, config Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.json")
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
