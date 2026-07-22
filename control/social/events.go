package social

import (
	"sync"
	"time"
)

type Event struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	RoomID    string            `json:"room_id,omitempty"`
	Message   *ChatMessageView  `json:"message,omitempty"`
	Transfer  *FileTransferView `json:"transfer,omitempty"`
	Voice     *VoiceSignalView  `json:"voice,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// EventHub fans small control-plane notifications out to authenticated desktop
// subscribers. Message history remains authoritative and is fetched over HTTP
// after reconnecting or when an event is dropped.
type EventHub struct {
	mu          sync.Mutex
	subscribers map[string]map[chan Event]struct{}
}

func NewEventHub() *EventHub {
	return &EventHub{subscribers: make(map[string]map[chan Event]struct{})}
}

func (h *EventHub) Subscribe(userID string) (<-chan Event, func()) {
	channel := make(chan Event, 64)
	h.mu.Lock()
	if h.subscribers[userID] == nil {
		h.subscribers[userID] = make(map[chan Event]struct{})
	}
	h.subscribers[userID][channel] = struct{}{}
	h.mu.Unlock()
	return channel, func() {
		h.mu.Lock()
		if subscribers := h.subscribers[userID]; subscribers != nil {
			if _, exists := subscribers[channel]; exists {
				delete(subscribers, channel)
				close(channel)
			}
			if len(subscribers) == 0 {
				delete(h.subscribers, userID)
			}
		}
		h.mu.Unlock()
	}
}

func (h *EventHub) Publish(userIDs []string, event Event) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, userID := range userIDs {
		for channel := range h.subscribers[userID] {
			select {
			case channel <- event:
			default:
				// Preserve the newest notification. The HTTP history endpoint
				// fills any gap after a slow consumer catches up.
				select {
				case <-channel:
				default:
				}
				select {
				case channel <- event:
				default:
				}
			}
		}
	}
}
