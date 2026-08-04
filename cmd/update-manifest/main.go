// Command update-manifest creates the offline Ed25519 key used for update
// manifests and signs one release manifest. The private key must remain outside
// the repository and must never be uploaded as a release asset.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"virtual-lan/internal/autoupdate"
)

func main() {
	generatePath := flag.String("generate-key", "", "generate a new private key at this path and a .pub companion, then exit")
	privateKeyPath := flag.String("private-key", "", "base64 Ed25519 private key file outside the repository")
	installerPath := flag.String("installer", "", "signed Windows installer to describe")
	version := flag.String("version", "", "release version such as 1.2.0")
	downloadURL := flag.String("url", "", "HTTPS release asset URL")
	outputPath := flag.String("output", "update-manifest.json", "manifest output path; signature uses .sig suffix")
	flag.Parse()
	if *generatePath != "" {
		if err := generateKey(*generatePath); err != nil {
			fatal(err)
		}
		return
	}
	if err := signManifest(*privateKeyPath, *installerPath, *version, *downloadURL, *outputPath); err != nil {
		fatal(err)
	}
}

func generateKey(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("key path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(absolute); err == nil {
		return fmt.Errorf("refusing to overwrite existing private key %s", absolute)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return err
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(absolute, []byte(base64.StdEncoding.EncodeToString(privateKey)+"\n"), 0o600); err != nil {
		return err
	}
	publicPath := absolute + ".pub"
	if err := os.WriteFile(publicPath, []byte(base64.StdEncoding.EncodeToString(publicKey)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Printf("Private key: %s\nPublic key: %s\n", absolute, publicPath)
	return nil
}

func signManifest(privateKeyPath, installerPath, version, downloadURL, outputPath string) error {
	parsed, err := url.Parse(downloadURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("release URL must be absolute HTTPS")
	}
	privateEncoded, err := os.ReadFile(privateKeyPath)
	if err != nil {
		return err
	}
	privateKey, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(privateEncoded)))
	if err != nil || len(privateKey) != ed25519.PrivateKeySize {
		return errors.New("private key file is not a base64 Ed25519 private key")
	}
	installer, err := os.Open(installerPath)
	if err != nil {
		return err
	}
	defer installer.Close()
	info, err := installer.Stat()
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return errors.New("installer is invalid")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, installer); err != nil {
		return err
	}
	manifest := autoupdate.Manifest{
		Version: version, URL: downloadURL, SHA256: hex.EncodeToString(hash.Sum(nil)),
		Size: info.Size(), PublishedAt: time.Now().UTC(),
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.PrivateKey(privateKey), manifestBytes)) + "\n"
	if err := writeAtomic(outputPath, manifestBytes, 0o644); err != nil {
		return err
	}
	if err := writeAtomic(outputPath+".sig", []byte(signature), 0o644); err != nil {
		return err
	}
	fmt.Printf("Manifest: %s\nSignature: %s.sig\n", outputPath, outputPath)
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(absolute), ".manifest-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	_ = os.Remove(absolute)
	return os.Rename(temporaryPath, absolute)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "update-manifest:", err)
	os.Exit(1)
}
