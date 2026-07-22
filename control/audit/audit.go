// Package audit writes append-only, credential-free security events.
package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Event struct {
	Timestamp time.Time `json:"timestamp"`
	Action    string    `json:"action"`
	Outcome   string    `json:"outcome"`
	ActorID   string    `json:"actor_id,omitempty"`
	TargetID  string    `json:"target_id,omitempty"`
	RoomID    string    `json:"room_id,omitempty"`
	NodeID    string    `json:"node_id,omitempty"`
	Remote    string    `json:"remote,omitempty"`
	Detail    string    `json:"detail,omitempty"`
}

type Logger struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func New(path string) (*Logger, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("audit log path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve audit log path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return nil, fmt.Errorf("create audit log directory: %w", err)
	}
	return &Logger{path: absolute, now: time.Now}, nil
}

func (l *Logger) Record(event Event) error {
	if l == nil {
		return nil
	}
	event.Timestamp = l.now().UTC()
	event.Action = clean(event.Action, 64)
	event.Outcome = clean(event.Outcome, 32)
	event.ActorID = clean(event.ActorID, 128)
	event.TargetID = clean(event.TargetID, 128)
	event.RoomID = clean(event.RoomID, 128)
	event.NodeID = clean(event.NodeID, 128)
	event.Remote = clean(event.Remote, 128)
	event.Detail = clean(event.Detail, 256)
	if event.Action == "" || event.Outcome == "" {
		return errors.New("audit action and outcome are required")
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	defer file.Close()
	if _, err := file.Write(encoded); err != nil {
		return fmt.Errorf("write audit log: %w", err)
	}
	return nil
}

func clean(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	if len(value) > limit {
		value = value[:limit]
	}
	return value
}
