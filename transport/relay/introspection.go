package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Introspector asks the coordinator whether a cryptographically valid ticket
// still represents a live room membership. The relay fails closed if the
// control plane cannot confirm the grant.
type Introspector struct {
	URL           string
	InternalToken string
	Client        *http.Client
}

func (i *Introspector) Check(roomID, nodeID, credential string) error {
	if strings.TrimSpace(i.URL) == "" || i.InternalToken == "" || credential == "" {
		return errors.New("ticket introspection is not configured")
	}
	body, err := json.Marshal(map[string]string{"room_id": roomID, "node_id": nodeID})
	if err != nil {
		return err
	}
	request, err := http.NewRequest(http.MethodPost, i.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set("X-Virtual-LAN-Internal-Token", i.InternalToken)
	client := i.Client
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("ticket introspection: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 8<<10))
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("ticket introspection returned %s", response.Status)
	}
	return nil
}
