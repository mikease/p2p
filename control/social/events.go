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
	subscribers map[string]map[chan Event]string
}

func NewEventHub() *EventHub {
	return &EventHub{subscribers: make(map[string]map[chan Event]string)}
}

func (h *EventHub) Subscribe(userID string) (<-chan Event, func()) {
	return h.SubscribeDevice(userID, "")
}

func (h *EventHub) SubscribeDevice(userID, deviceID string) (<-chan Event, func()) {
	channel := make(chan Event, 64)
	h.mu.Lock()
	if h.subscribers[userID] == nil {
		h.subscribers[userID] = make(map[chan Event]string)
	}
	h.subscribers[userID][channel] = deviceID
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
	h.publish(userIDs, "", event)
}

func (h *EventHub) PublishDevice(userID, deviceID string, event Event) {
	h.publish([]string{userID}, deviceID, event)
}

func (h *EventHub) publish(userIDs []string, deviceID string, event Event) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, userID := range userIDs {
		for channel, subscriberDeviceID := range h.subscribers[userID] {
			// Empty subscriber IDs are legacy single-device connections and stay
			// eligible during rolling upgrades. New sessions are device-bound.
			if deviceID != "" && subscriberDeviceID != "" && subscriberDeviceID != deviceID {
				continue
			}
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
