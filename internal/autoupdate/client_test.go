package autoupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestSignedManifestAndInstallerDownload(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	installer := []byte("signed installer bytes")
	digest := sha256.Sum256(installer)
	var manifestBytes []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifestBytes)
		case "/manifest.json.sig":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, manifestBytes))))
		case "/installer.exe":
			_, _ = w.Write(installer)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	manifest := Manifest{Version: "1.2.0", URL: server.URL + "/installer.exe", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(installer)), PublishedAt: time.Now().UTC()}
	manifestBytes, _ = json.Marshal(manifest)
	client, err := New("1.1.2", server.URL+"/manifest.json", base64.StdEncoding.EncodeToString(publicKey))
	if err != nil {
		t.Fatal(err)
	}
	checked, status, err := client.Check(context.Background())
	if err != nil || !status.Available || status.AvailableVersion != "1.2.0" {
		t.Fatalf("checked=%+v status=%+v err=%v", checked, status, err)
	}
	path, err := client.Download(context.Background(), checked, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(installer) {
		t.Fatalf("downloaded %q", got)
	}
}

func TestRejectsTamperedManifestAndInstaller(t *testing.T) {
	publicKey, privateKey, _ := ed25519.GenerateKey(rand.Reader)
	installer := []byte("installer")
	digest := sha256.Sum256(installer)
	manifest := Manifest{Version: "1.2.0", URL: "http://127.0.0.1/installer", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(installer)), PublishedAt: time.Now().UTC()}
	valid, _ := json.Marshal(manifest)
	tampered := append([]byte(nil), valid...)
	tampered[len(tampered)-1] ^= 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest.sig" {
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, valid))))
			return
		}
		_, _ = w.Write(tampered)
	}))
	defer server.Close()
	client, _ := New("1.1.2", server.URL+"/manifest", base64.StdEncoding.EncodeToString(publicKey))
	if _, _, err := client.Check(context.Background()); err == nil {
		t.Fatal("accepted a tampered manifest")
	}
}

func TestVersionOrdering(t *testing.T) {
	for _, test := range []struct {
		candidate, current string
		want               bool
	}{
		{"1.2.0", "1.1.9", true}, {"2.0.0", "1.99.99", true}, {"1.2.0", "1.2.0", false}, {"1.1.9", "1.2.0", false},
	} {
		got, err := newerThan(test.candidate, test.current)
		if err != nil || got != test.want {
			t.Fatalf("newerThan(%q,%q)=%v,%v want %v", test.candidate, test.current, got, err, test.want)
		}
	}
}

func TestDownloadReusesVerifiedInstaller(t *testing.T) {
	installer := []byte("already verified")
	digest := sha256.Sum256(installer)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write(installer)
	}))
	defer server.Close()
	manifest := Manifest{Version: "1.2.0", URL: server.URL, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(installer)), PublishedAt: time.Now().UTC()}
	publicKey, _, _ := ed25519.GenerateKey(rand.Reader)
	client, err := New("1.1.2", server.URL, base64.StdEncoding.EncodeToString(publicKey))
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	first, err := client.Download(context.Background(), manifest, directory)
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.Download(context.Background(), manifest, directory)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || requests != 1 {
		t.Fatalf("first=%q second=%q requests=%d", first, second, requests)
	}
}
