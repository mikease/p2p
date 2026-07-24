package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"virtual-lan/internal/networkservice"
)

const windowsServiceName = "VirtualLANNetwork"

func main() {
	listen := flag.String("listen", "127.0.0.1:47821", "authenticated loopback control address")
	stateDirectory := flag.String("state-dir", "", "fixed per-user Virtual LAN state directory")
	tokenFile := flag.String("token-file", "", "file containing the local service bearer token")
	serviceMode := flag.Bool("service", false, "run under the Windows Service Control Manager")
	flag.Parse()

	executable, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	stateDir := strings.TrimSpace(*stateDirectory)
	if stateDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			log.Fatal(err)
		}
		stateDir = filepath.Join(base, "virtual-lan")
	}
	stateDir, err = filepath.Abs(stateDir)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		log.Fatal(err)
	}
	serviceLog, err := os.OpenFile(filepath.Join(stateDir, "network-service.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	defer serviceLog.Close()
	log.SetOutput(serviceLog)
	log.SetPrefix("network-service: ")
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	localTokenFile := strings.TrimSpace(*tokenFile)
	if localTokenFile == "" {
		localTokenFile = filepath.Join(stateDir, "network-service.token")
	}
	run := func(ctx context.Context) error {
		return serve(ctx, *listen, filepath.Dir(executable), stateDir, localTokenFile)
	}
	if *serviceMode {
		if err := runWindowsService(windowsServiceName, run); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context, listen, runtimeDir, stateDir, tokenFile string) error {
	token, err := readServiceToken(tokenFile)
	if err != nil {
		return err
	}
	manager, err := networkservice.NewManager(runtimeDir, stateDir)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, map[string]any{"status": "ok", "service": windowsServiceName})
	})
	mux.HandleFunc("GET /v1/status", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, manager.State())
	})
	mux.HandleFunc("POST /v1/start", func(response http.ResponseWriter, request *http.Request) {
		var body networkservice.StartRequest
		if !decodeJSON(response, request, &body) {
			return
		}
		if err := manager.Start(body); err != nil {
			writeJSON(response, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(response, http.StatusAccepted, manager.State())
	})
	mux.HandleFunc("POST /v1/stop", func(response http.ResponseWriter, _ *http.Request) {
		manager.Stop()
		writeJSON(response, http.StatusOK, map[string]bool{"stopping": true})
	})
	handler := authenticate(token, mux)
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listen, err)
	}
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second,
	}
	log.Printf("%s ready on %s state=%s", windowsServiceName, listener.Addr(), stateDir)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		manager.Close(shutdownContext)
		_ = server.Shutdown(shutdownContext)
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func authenticate(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		host, _, _ := net.SplitHostPort(request.RemoteAddr)
		ip := net.ParseIP(host)
		credential := strings.TrimSpace(strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "))
		if ip == nil || !ip.IsLoopback() || subtle.ConstantTimeCompare([]byte(credential), []byte(token)) != 1 {
			writeJSON(response, http.StatusUnauthorized, map[string]string{"error": "unauthorized local service request"})
			return
		}
		next.ServeHTTP(response, request)
	})
}

func readServiceToken(path string) (string, error) {
	encoded, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read local service token: %w", err)
	}
	token := strings.TrimSpace(string(encoded))
	if len(token) < 32 || strings.ContainsAny(token, "\r\n\x00") {
		return "", errors.New("local service token must contain at least 32 characters")
	}
	return token, nil
}

func decodeJSON(response http.ResponseWriter, request *http.Request, target any) bool {
	decoder := json.NewDecoder(io.LimitReader(request.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeJSON(response, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return false
	}
	return true
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}
