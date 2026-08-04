package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"virtual-lan/internal/nattest"
)

func main() {
	listen := flag.String("listen", ":8091", "HTTP listen address; put behind HTTPS for internet tests")
	agentsValue := flag.String("agents", "", "comma-separated expected agent IDs (at least two)")
	tokenFile := flag.String("token-file", "", "file containing the hub bearer token")
	duration := flag.Duration("scenario-duration", 45*time.Second, "measurement time after every agent is ready")
	requireTUN := flag.Bool("require-tun", false, "require Wintun readiness and virtual-IP ping in every scenario")
	reportFile := flag.String("report", "nat-test-report.json", "JSON report output path")
	runTimeout := flag.Duration("run-timeout", 20*time.Minute, "maximum time to wait for all agents and scenarios")
	flag.Parse()

	token, err := readSecret(*tokenFile)
	if err != nil {
		log.Fatal(err)
	}
	agents := splitUnique(*agentsValue)
	hub, err := nattest.NewHub(agents, nattest.DefaultScenarios(*duration, *requireTUN), time.Now().UTC())
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: *listen, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("POST /v1/heartbeat", authorize(token, http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var heartbeat nattest.HeartbeatRequest
		decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 2<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&heartbeat); err != nil {
			writeJSON(response, http.StatusBadRequest, map[string]string{"error": "invalid heartbeat"})
			return
		}
		command, err := hub.Update(heartbeat.Observation, time.Now().UTC())
		if err != nil {
			writeJSON(response, http.StatusForbidden, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(response, http.StatusOK, nattest.HeartbeatResponse{Command: command})
	})))
	mux.Handle("GET /v1/report", authorize(token, http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, hub.Report(time.Now().UTC()))
	})))
	server.Handler = mux

	serverErrors := make(chan error, 1)
	go func() {
		log.Printf("cross-NAT test hub listening on %s agents=%s", *listen, strings.Join(agents, ","))
		serverErrors <- server.ListenAndServe()
	}()
	deadline := time.NewTimer(*runTimeout)
	ticker := time.NewTicker(time.Second)
	var completedAt time.Time
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		select {
		case err := <-serverErrors:
			if err != nil && err != http.ErrServerClosed {
				log.Fatal(err)
			}
			return
		case <-ticker.C:
			report := hub.Report(time.Now().UTC())
			if err := writeReport(*reportFile, report); err != nil {
				log.Printf("write report: %v", err)
			}
			if report.Done {
				if completedAt.IsZero() {
					completedAt = time.Now()
					log.Printf("cross-NAT test completed report=%s; allowing agents to receive final state", *reportFile)
				}
				if time.Since(completedAt) >= 6*time.Second {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					_ = server.Shutdown(ctx)
					cancel()
					return
				}
			}
		case <-deadline.C:
			report := hub.Report(time.Now().UTC())
			_ = writeReport(*reportFile, report)
			log.Fatalf("cross-NAT test timed out; partial report=%s", *reportFile)
		}
	}
}

func authorize(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		provided := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
		if len(provided) != len(token) || subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
			writeJSON(response, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(response, request)
	})
}

func readSecret(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("-token-file is required")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read token file: %w", err)
	}
	value := strings.TrimSpace(string(encoded))
	if len(value) < 32 {
		return "", fmt.Errorf("hub token must contain at least 32 characters")
	}
	return value, nil
}

func splitUnique(value string) []string {
	seen := make(map[string]bool)
	var result []string
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" && !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}
	return result
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func writeReport(path string, report nattest.Report) error {
	if path == "" {
		return nil
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".nat-test-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
