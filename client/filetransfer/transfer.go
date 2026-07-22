// Package filetransfer implements consent-gated, resumable file transfer over
// a virtual-LAN TCP connection. Coordination metadata never carries file bytes.
package filetransfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	ProtocolVersion = 1
	ChunkSize       = int64(1 << 20)
	MaxFileSize     = int64(4 << 30)
	maxFrameSize    = 16 << 10
)

var (
	ErrInvalidManifest = errors.New("invalid file transfer manifest")
	ErrUnauthorized    = errors.New("file transfer authorization failed")
	ErrSourceChanged   = errors.New("source file changed after it was offered")
	ErrHashMismatch    = errors.New("file hash verification failed")
)

type Manifest struct {
	TransferID  string `json:"transfer_id"`
	FileName    string `json:"file_name"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ChunkSize   int64  `json:"chunk_size"`
	TotalChunks int    `json:"total_chunks"`
	AccessToken string `json:"-"`
}

type Source struct {
	Manifest Manifest
	Path     string
	ModTime  time.Time
}

type Progress struct {
	CompletedChunks int
	TotalChunks     int
	CompletedBytes  int64
	TotalBytes      int64
	BytesPerSecond  float64
}

type ReceiveOptions struct {
	AllowOverwrite bool
	Progress       func(Progress)
}

type chunkRequest struct {
	Version     int    `json:"version"`
	TransferID  string `json:"transfer_id"`
	AccessToken string `json:"access_token"`
	ChunkIndex  int    `json:"chunk_index"`
}

type chunkResponse struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	ChunkIndex int    `json:"chunk_index"`
	Size       int    `json:"size"`
	SHA256     string `json:"sha256,omitempty"`
}

type resumeState struct {
	Version     int               `json:"version"`
	TransferID  string            `json:"transfer_id"`
	FileName    string            `json:"file_name"`
	Size        int64             `json:"size"`
	SHA256      string            `json:"sha256"`
	ChunkSize   int64             `json:"chunk_size"`
	TotalChunks int               `json:"total_chunks"`
	Completed   []bool            `json:"completed"`
	ChunkHashes map[string]string `json:"chunk_hashes"`
}

type Server struct {
	mu       sync.RWMutex
	listener net.Listener
	bindIP   string
	offers   map[string]Source
	closed   chan struct{}
	sem      chan struct{}
}

func NewServer() *Server {
	return &Server{offers: make(map[string]Source), closed: make(chan struct{}), sem: make(chan struct{}, 2)}
}

func (s *Server) Listen(bindIP string) (int, error) {
	ip := net.ParseIP(bindIP)
	if ip == nil || ip.To4() == nil {
		return 0, errors.New("file server requires a virtual IPv4 address")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil && s.bindIP == ip.String() {
		return s.listener.Addr().(*net.TCPAddr).Port, nil
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip, Port: 0})
	if err != nil {
		return 0, err
	}
	s.listener = listener
	s.bindIP = ip.String()
	go s.acceptLoop(listener)
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func (s *Server) AddOffer(source Source) error {
	if err := ValidateManifest(source.Manifest); err != nil || source.Manifest.AccessToken == "" || source.Path == "" {
		return ErrInvalidManifest
	}
	info, err := os.Stat(source.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != source.Manifest.Size {
		return ErrSourceChanged
	}
	if source.ModTime.IsZero() {
		source.ModTime = info.ModTime()
	}
	s.mu.Lock()
	s.offers[source.Manifest.TransferID] = source
	s.mu.Unlock()
	return nil
}

func (s *Server) RemoveOffer(transferID string) {
	s.mu.Lock()
	delete(s.offers, transferID)
	s.mu.Unlock()
}

func (s *Server) Close() error {
	s.mu.Lock()
	listener := s.listener
	s.listener = nil
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	s.mu.Unlock()
	if listener != nil {
		return listener.Close()
	}
	return nil
}

func (s *Server) acceptLoop(listener net.Listener) {
	for {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case s.sem <- struct{}{}:
			go func() {
				defer func() { <-s.sem }()
				s.serve(connection)
			}()
		default:
			_ = connection.Close()
		}
	}
}

func (s *Server) serve(connection net.Conn) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(45 * time.Second))
	var request chunkRequest
	if err := readFrame(connection, &request); err != nil || request.Version != ProtocolVersion || request.TransferID == "" || request.ChunkIndex < 0 {
		_ = writeFrame(connection, chunkResponse{Error: "invalid request"})
		return
	}
	s.mu.RLock()
	source, exists := s.offers[request.TransferID]
	s.mu.RUnlock()
	if !exists || subtle.ConstantTimeCompare([]byte(source.Manifest.AccessToken), []byte(request.AccessToken)) != 1 {
		_ = writeFrame(connection, chunkResponse{Error: "unauthorized"})
		return
	}
	if request.ChunkIndex >= source.Manifest.TotalChunks {
		_ = writeFrame(connection, chunkResponse{Error: "chunk out of range"})
		return
	}
	info, err := os.Stat(source.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != source.Manifest.Size || !info.ModTime().Equal(source.ModTime) {
		_ = writeFrame(connection, chunkResponse{Error: "source changed"})
		return
	}
	file, err := os.Open(source.Path)
	if err != nil {
		_ = writeFrame(connection, chunkResponse{Error: "source unavailable"})
		return
	}
	defer file.Close()
	offset := int64(request.ChunkIndex) * source.Manifest.ChunkSize
	size := source.Manifest.ChunkSize
	if remaining := source.Manifest.Size - offset; remaining < size {
		size = remaining
	}
	chunk := make([]byte, int(size))
	if _, err := file.ReadAt(chunk, offset); err != nil && !errors.Is(err, io.EOF) {
		_ = writeFrame(connection, chunkResponse{Error: "read failed"})
		return
	}
	hash := sha256.Sum256(chunk)
	if err := writeFrame(connection, chunkResponse{OK: true, ChunkIndex: request.ChunkIndex, Size: len(chunk), SHA256: hex.EncodeToString(hash[:])}); err != nil {
		return
	}
	_, _ = io.Copy(connection, bytes.NewReader(chunk))
}

func Receive(ctx context.Context, endpoint string, manifest Manifest, destination string, options ReceiveOptions) error {
	if err := ValidateManifest(manifest); err != nil || manifest.AccessToken == "" {
		return ErrInvalidManifest
	}
	destination, err := ValidateDestination(destination)
	if err != nil {
		return err
	}
	partPath, metadataPath := PartialPaths(destination)
	state, err := loadResumeState(metadataPath, manifest)
	if err != nil {
		return err
	}
	partial, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := partial.Truncate(manifest.Size); err != nil {
		partial.Close()
		return err
	}
	if err := verifyCompletedChunks(partial, state, manifest); err != nil {
		partial.Close()
		return err
	}
	if err := saveResumeState(metadataPath, state); err != nil {
		partial.Close()
		return err
	}
	started := time.Now()
	var receivedThisRun int64
	report := func() {
		if options.Progress == nil {
			return
		}
		completed, completedBytes := completion(state, manifest)
		elapsed := time.Since(started).Seconds()
		rate := float64(0)
		if elapsed > 0 {
			rate = float64(receivedThisRun) / elapsed
		}
		options.Progress(Progress{CompletedChunks: completed, TotalChunks: manifest.TotalChunks, CompletedBytes: completedBytes, TotalBytes: manifest.Size, BytesPerSecond: rate})
	}
	report()
	for index := 0; index < manifest.TotalChunks; index++ {
		if state.Completed[index] {
			continue
		}
		if err := ctx.Err(); err != nil {
			partial.Close()
			return err
		}
		chunk, hash, err := requestChunk(ctx, endpoint, manifest, index)
		if err != nil {
			partial.Close()
			return err
		}
		offset := int64(index) * manifest.ChunkSize
		if _, err := partial.WriteAt(chunk, offset); err != nil {
			partial.Close()
			return err
		}
		if err := partial.Sync(); err != nil {
			partial.Close()
			return err
		}
		state.Completed[index] = true
		state.ChunkHashes[fmt.Sprintf("%d", index)] = hash
		if err := saveResumeState(metadataPath, state); err != nil {
			partial.Close()
			return err
		}
		receivedThisRun += int64(len(chunk))
		report()
	}
	if err := partial.Sync(); err != nil {
		partial.Close()
		return err
	}
	if _, err := partial.Seek(0, io.SeekStart); err != nil {
		partial.Close()
		return err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, partial); err != nil {
		partial.Close()
		return err
	}
	if hex.EncodeToString(hasher.Sum(nil)) != manifest.SHA256 {
		partial.Close()
		return ErrHashMismatch
	}
	if err := partial.Close(); err != nil {
		return err
	}
	if err := replaceCompletedFile(partPath, destination, options.AllowOverwrite); err != nil {
		return err
	}
	_ = os.Remove(metadataPath)
	report()
	return nil
}

func Inspect(path string) (Manifest, time.Time, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Manifest{}, time.Time{}, err
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxFileSize {
		return Manifest{}, time.Time{}, ErrInvalidManifest
	}
	file, err := os.Open(absolute)
	if err != nil {
		return Manifest{}, time.Time{}, err
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, file)
	closeErr := file.Close()
	if copyErr != nil {
		return Manifest{}, time.Time{}, copyErr
	}
	if closeErr != nil {
		return Manifest{}, time.Time{}, closeErr
	}
	manifest := Manifest{
		FileName: filepath.Base(absolute), Size: info.Size(), SHA256: hex.EncodeToString(hasher.Sum(nil)),
		ChunkSize: ChunkSize, TotalChunks: int((info.Size() + ChunkSize - 1) / ChunkSize),
	}
	return manifest, info.ModTime(), nil
}

func ValidateManifest(manifest Manifest) error {
	if manifest.TransferID == "" || manifest.FileName == "" || manifest.Size <= 0 || manifest.Size > MaxFileSize || manifest.ChunkSize != ChunkSize || manifest.TotalChunks != int((manifest.Size+manifest.ChunkSize-1)/manifest.ChunkSize) || len(manifest.SHA256) != 64 {
		return ErrInvalidManifest
	}
	if _, err := hex.DecodeString(manifest.SHA256); err != nil {
		return ErrInvalidManifest
	}
	return nil
}

func ValidateDestination(destination string) (string, error) {
	destination = strings.TrimSpace(destination)
	if destination == "" || !filepath.IsAbs(destination) {
		return "", errors.New("invalid destination path")
	}
	absolute, err := filepath.Abs(destination)
	if err != nil {
		return "", errors.New("invalid destination path")
	}
	parent := filepath.Dir(absolute)
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() || parent == absolute {
		return "", errors.New("destination directory does not exist")
	}
	if resolvedParent, resolveErr := filepath.EvalSymlinks(parent); resolveErr == nil {
		absolute = filepath.Join(resolvedParent, filepath.Base(absolute))
	}
	if info, err := os.Stat(absolute); err == nil && !info.Mode().IsRegular() {
		return "", errors.New("destination must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("destination is not accessible")
	}
	for _, protected := range protectedDirectories() {
		if pathWithin(absolute, protected) {
			return "", errors.New("system and startup directories are not valid destinations")
		}
	}
	return absolute, nil
}

func PartialPaths(destination string) (string, string) {
	part := destination + ".virtual-lan.part"
	return part, part + ".json"
}

func RemovePartial(destination string) error {
	part, metadata := PartialPaths(destination)
	var result error
	if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
		result = err
	}
	if err := os.Remove(metadata); err != nil && !errors.Is(err, os.ErrNotExist) && result == nil {
		result = err
	}
	return result
}

func requestChunk(ctx context.Context, endpoint string, manifest Manifest, index int) ([]byte, string, error) {
	dialer := net.Dialer{Timeout: 8 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp4", endpoint)
	if err != nil {
		return nil, "", err
	}
	defer connection.Close()
	stopCancellation := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stopCancellation()
	_ = connection.SetDeadline(time.Now().Add(45 * time.Second))
	request := chunkRequest{Version: ProtocolVersion, TransferID: manifest.TransferID, AccessToken: manifest.AccessToken, ChunkIndex: index}
	if err := writeFrame(connection, request); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", err
	}
	var response chunkResponse
	if err := readFrame(connection, &response); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", err
	}
	if !response.OK {
		if response.Error == "unauthorized" {
			return nil, "", ErrUnauthorized
		}
		if response.Error == "source changed" {
			return nil, "", ErrSourceChanged
		}
		return nil, "", errors.New(response.Error)
	}
	expected := manifest.ChunkSize
	offset := int64(index) * manifest.ChunkSize
	if remaining := manifest.Size - offset; remaining < expected {
		expected = remaining
	}
	if response.ChunkIndex != index || response.Size != int(expected) || len(response.SHA256) != 64 {
		return nil, "", ErrHashMismatch
	}
	chunk := make([]byte, response.Size)
	if _, err := io.ReadFull(connection, chunk); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", err
	}
	hash := sha256.Sum256(chunk)
	encodedHash := hex.EncodeToString(hash[:])
	if subtle.ConstantTimeCompare([]byte(encodedHash), []byte(response.SHA256)) != 1 {
		return nil, "", ErrHashMismatch
	}
	return chunk, encodedHash, nil
}

func loadResumeState(path string, manifest Manifest) (*resumeState, error) {
	state := &resumeState{
		Version: ProtocolVersion, TransferID: manifest.TransferID, FileName: manifest.FileName,
		Size: manifest.Size, SHA256: manifest.SHA256, ChunkSize: manifest.ChunkSize,
		TotalChunks: manifest.TotalChunks, Completed: make([]bool, manifest.TotalChunks), ChunkHashes: make(map[string]string),
	}
	encoded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	var stored resumeState
	if err := json.Unmarshal(encoded, &stored); err != nil || stored.Version != ProtocolVersion || stored.TransferID != manifest.TransferID || stored.FileName != manifest.FileName || stored.Size != manifest.Size || stored.SHA256 != manifest.SHA256 || stored.ChunkSize != manifest.ChunkSize || stored.TotalChunks != manifest.TotalChunks || len(stored.Completed) != manifest.TotalChunks {
		return nil, errors.New("partial file metadata does not match this transfer")
	}
	if stored.ChunkHashes == nil {
		stored.ChunkHashes = make(map[string]string)
	}
	return &stored, nil
}

func verifyCompletedChunks(file *os.File, state *resumeState, manifest Manifest) error {
	for index, completed := range state.Completed {
		if !completed {
			continue
		}
		offset := int64(index) * manifest.ChunkSize
		size := manifest.ChunkSize
		if remaining := manifest.Size - offset; remaining < size {
			size = remaining
		}
		chunk := make([]byte, int(size))
		if _, err := file.ReadAt(chunk, offset); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		hash := sha256.Sum256(chunk)
		if hex.EncodeToString(hash[:]) != state.ChunkHashes[fmt.Sprintf("%d", index)] {
			state.Completed[index] = false
			delete(state.ChunkHashes, fmt.Sprintf("%d", index))
		}
	}
	return nil
}

func completion(state *resumeState, manifest Manifest) (int, int64) {
	completed := 0
	var bytes int64
	for index, done := range state.Completed {
		if !done {
			continue
		}
		completed++
		size := manifest.ChunkSize
		if remaining := manifest.Size - int64(index)*manifest.ChunkSize; remaining < size {
			size = remaining
		}
		bytes += size
	}
	return completed, bytes
}

func saveResumeState(path string, state *resumeState) error {
	encoded, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".file-resume-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

func writeFrame(writer io.Writer, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(encoded) > maxFrameSize {
		return errors.New("file transfer frame too large")
	}
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, uint32(len(encoded)))
	if _, err := io.Copy(writer, bytes.NewReader(header)); err != nil {
		return err
	}
	_, err = io.Copy(writer, bytes.NewReader(encoded))
	return err
}

func readFrame(reader io.Reader, target any) error {
	header := make([]byte, 4)
	if _, err := io.ReadFull(reader, header); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header)
	if size == 0 || size > maxFrameSize {
		return errors.New("invalid file transfer frame size")
	}
	encoded := make([]byte, int(size))
	if _, err := io.ReadFull(reader, encoded); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func protectedDirectories() []string {
	values := []string{os.Getenv("WINDIR"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData")}
	if appData := os.Getenv("APPDATA"); appData != "" {
		values = append(values, filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"))
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			if absolute, err := filepath.Abs(value); err == nil {
				result = append(result, absolute)
			}
		}
	}
	return result
}

func pathWithin(path, directory string) bool {
	relative, err := filepath.Rel(directory, path)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		relative = strings.ToLower(relative)
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func NewAccessToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
