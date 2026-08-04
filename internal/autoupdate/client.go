// Package autoupdate verifies signed release manifests and downloads an exact
// installer artifact. It never executes the installer; the desktop platform
// layer performs Authenticode verification immediately before launch.
package autoupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	maxManifestBytes  = 64 << 10
	maxSignatureBytes = 4 << 10
	maxInstallerBytes = 512 << 20
)

type Manifest struct {
	Version     string    `json:"version"`
	URL         string    `json:"url"`
	SHA256      string    `json:"sha256"`
	Size        int64     `json:"size"`
	PublishedAt time.Time `json:"published_at"`
}

type Status struct {
	Enabled          bool      `json:"enabled"`
	CurrentVersion   string    `json:"current_version"`
	Available        bool      `json:"available"`
	AvailableVersion string    `json:"available_version,omitempty"`
	Downloaded       bool      `json:"downloaded"`
	InstallerPath    string    `json:"installer_path,omitempty"`
	CheckedAt        time.Time `json:"checked_at,omitempty"`
	Error            string    `json:"error,omitempty"`
}

type Client struct {
	currentVersion string
	manifestURL    string
	publicKey      ed25519.PublicKey
	http           *http.Client
}

func New(currentVersion, manifestURL, publicKeyBase64 string) (*Client, error) {
	if _, err := parseVersion(currentVersion); err != nil {
		return nil, fmt.Errorf("current version: %w", err)
	}
	manifestURL = strings.TrimSpace(manifestURL)
	if err := requireSecureURL(manifestURL); err != nil {
		return nil, fmt.Errorf("manifest URL: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKeyBase64))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("update public key must be a base64 Ed25519 public key")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many update redirects")
		}
		return requireSecureURL(req.URL.String())
	}
	return &Client{currentVersion: currentVersion, manifestURL: manifestURL, publicKey: ed25519.PublicKey(key), http: client}, nil
}

func (c *Client) Check(ctx context.Context) (Manifest, Status, error) {
	status := Status{Enabled: true, CurrentVersion: c.currentVersion, CheckedAt: time.Now().UTC()}
	manifestBytes, err := c.get(ctx, c.manifestURL, maxManifestBytes)
	if err != nil {
		status.Error = err.Error()
		return Manifest{}, status, err
	}
	signatureBytes, err := c.get(ctx, c.manifestURL+".sig", maxSignatureBytes)
	if err != nil {
		status.Error = err.Error()
		return Manifest{}, status, err
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signatureBytes)))
	if err != nil || len(signature) != ed25519.SignatureSize || !ed25519.Verify(c.publicKey, manifestBytes, signature) {
		err = errors.New("update manifest signature is invalid")
		status.Error = err.Error()
		return Manifest{}, status, err
	}
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(manifestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		status.Error = "decode update manifest: " + err.Error()
		return Manifest{}, status, errors.New(status.Error)
	}
	if err := validateManifest(manifest); err != nil {
		status.Error = err.Error()
		return Manifest{}, status, err
	}
	available, err := newerThan(manifest.Version, c.currentVersion)
	if err != nil {
		status.Error = err.Error()
		return Manifest{}, status, err
	}
	status.Available = available
	status.AvailableVersion = manifest.Version
	return manifest, status, nil
}

func (c *Client) Download(ctx context.Context, manifest Manifest, directory string) (string, error) {
	if err := validateManifest(manifest); err != nil {
		return "", err
	}
	if directory == "" {
		return "", errors.New("update directory is empty")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	// Include the signed digest in the filename so a republished version can
	// never silently replace an already verified artifact. Reuse an existing
	// exact match; this also avoids os.Rename failing when Windows already has
	// the destination file open.
	finalPath := filepath.Join(directory, "Virtual-LAN-"+manifest.Version+"-"+strings.ToLower(manifest.SHA256[:12])+"-setup.exe")
	if matches, err := fileMatchesManifest(finalPath, manifest); err != nil {
		return "", err
	} else if matches {
		return finalPath, nil
	}
	temporary, err := os.CreateTemp(directory, ".virtual-lan-update-*.tmp")
	if err != nil {
		return "", err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, manifest.URL, nil)
	if err != nil {
		temporary.Close()
		return "", err
	}
	response, err := c.http.Do(request)
	if err != nil {
		temporary.Close()
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		temporary.Close()
		return "", fmt.Errorf("update server returned %s", response.Status)
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(temporary, hash), io.LimitReader(response.Body, maxInstallerBytes+1))
	if copyErr != nil {
		temporary.Close()
		return "", copyErr
	}
	if written > maxInstallerBytes || written != manifest.Size {
		temporary.Close()
		return "", fmt.Errorf("installer size mismatch: got %d want %d", written, manifest.Size)
	}
	actualHash := hex.EncodeToString(hash.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(strings.ToLower(manifest.SHA256))) != 1 {
		temporary.Close()
		return "", errors.New("installer SHA-256 mismatch")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(temporaryPath, finalPath); err != nil {
		return "", err
	}
	return finalPath, nil
}

func fileMatchesManifest(path string, manifest Manifest) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() != manifest.Size {
		return false, nil
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return false, err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(actual), []byte(strings.ToLower(manifest.SHA256))) == 1, nil
}

func (c *Client) get(ctx context.Context, target string, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update server returned %s for %s", response.Status, target)
	}
	value, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(value)) > limit {
		return nil, errors.New("update response is too large")
	}
	return value, nil
}

func validateManifest(manifest Manifest) error {
	if _, err := parseVersion(manifest.Version); err != nil {
		return fmt.Errorf("manifest version: %w", err)
	}
	if err := requireSecureURL(manifest.URL); err != nil {
		return fmt.Errorf("installer URL: %w", err)
	}
	decoded, err := hex.DecodeString(manifest.SHA256)
	if err != nil || len(decoded) != sha256.Size {
		return errors.New("manifest SHA-256 is invalid")
	}
	if manifest.Size <= 0 || manifest.Size > maxInstallerBytes {
		return errors.New("manifest installer size is invalid")
	}
	if manifest.PublishedAt.IsZero() {
		return errors.New("manifest publish time is missing")
	}
	return nil
}

func requireSecureURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return errors.New("URL is invalid")
	}
	if parsed.Scheme == "https" {
		return nil
	}
	host := parsed.Hostname()
	if parsed.Scheme == "http" && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()) {
		return nil
	}
	return errors.New("URL must use HTTPS (HTTP is allowed only on loopback for tests)")
}

type version [3]int

func parseVersion(value string) (version, error) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return version{}, errors.New("version must contain three numeric components")
	}
	var result version
	for index, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return version{}, errors.New("version component is invalid")
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 || number > 1_000_000 {
			return version{}, errors.New("version component is invalid")
		}
		result[index] = number
	}
	return result, nil
}

func newerThan(candidate, current string) (bool, error) {
	left, err := parseVersion(candidate)
	if err != nil {
		return false, err
	}
	right, err := parseVersion(current)
	if err != nil {
		return false, err
	}
	for index := range left {
		if left[index] != right[index] {
			return left[index] > right[index], nil
		}
	}
	return false, nil
}
