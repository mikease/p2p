package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoggerWritesSanitizedJSONLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "security.jsonl")
	logger, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 22, 3, 0, 0, 0, time.UTC)
	logger.now = func() time.Time { return now }
	if err := logger.Record(Event{Action: "account_disable\n", Outcome: "success", TargetID: "user-1", Detail: strings.Repeat("x", 300)}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		t.Fatal("audit log is empty")
	}
	var event Event
	if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.Action != "account_disable" || event.Timestamp != now || len(event.Detail) != 256 {
		t.Fatalf("unexpected audit event: %#v", event)
	}
	if scanner.Scan() {
		t.Fatal("unexpected second audit record")
	}
}
