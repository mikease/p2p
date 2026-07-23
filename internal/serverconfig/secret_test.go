package serverconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretUsesEnvironmentValue(t *testing.T) {
	t.Setenv("TEST_SERVER_SECRET", "  value-from-env  ")
	t.Setenv("TEST_SERVER_SECRET_FILE", "")
	got, err := Secret("TEST_SERVER_SECRET")
	if err != nil || got != "value-from-env" {
		t.Fatalf("Secret() = %q, %v", got, err)
	}
}

func TestSecretUsesMountedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SERVER_SECRET", "")
	t.Setenv("TEST_SERVER_SECRET_FILE", path)
	got, err := Secret("TEST_SERVER_SECRET")
	if err != nil || got != "file-secret" {
		t.Fatalf("Secret() = %q, %v", got, err)
	}
}

func TestSecretRejectsAmbiguousOrEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SERVER_SECRET", "inline")
	t.Setenv("TEST_SERVER_SECRET_FILE", path)
	if _, err := Secret("TEST_SERVER_SECRET"); err == nil || !strings.Contains(err.Error(), "must not both") {
		t.Fatalf("expected ambiguous configuration error, got %v", err)
	}
	t.Setenv("TEST_SERVER_SECRET", "")
	if _, err := Secret("TEST_SERVER_SECRET"); err == nil || !strings.Contains(err.Error(), "empty secret") {
		t.Fatalf("expected empty secret error, got %v", err)
	}
}
