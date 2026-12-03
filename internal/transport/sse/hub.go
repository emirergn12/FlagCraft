package sse

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
)

// Client represents an active SSE subscriber
type Client struct {
	ID            string
	TenantID      string
	EnvironmentID string
	Send          chan []byte
	Done          chan struct{}
}

// Hub manages active SSE connections and broadcasts events received via Pub/Sub
type Hub struct {
	clientsMu         sync.RWMutex
	clients           map[string]*Client           // clientID -> Client
	envClients        map[string]map[string]*Client // "tenant:env" -> clientID -> Client
	register          chan *Client
	unregister        chan *Client
	pubsub            repository.PubSubBroker
	heartbeatInterval time.Duration
	stopCh            chan struct{}
}

// NewHub creates a new SSE Hub
func NewHub(pubsub repository.PubSubBroker, heartbeatInterval time.Duration) *Hub {
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}
	return &Hub{
		clients:           make(map[string]*Client),
		envClients:        make(map[string]map[string]*Client),
		register:          make(chan *Client, 128),
		unregister:        make(chan *Client, 128),
		pubsub:            pubsub,
		heartbeatInterval: heartbeatInterval,
		stopCh:            make(chan struct{}),
	}
}

func envKey(tenantID, envID string) string {
	return fmt.Sprintf("%s:%s", tenantID, envID)
}

// RegisterClient adds a client to the hub
func (h *Hub) RegisterClient(c *Client) {
	h.register <- c
}

// UnregisterClient removes a client from the hub
func (h *Hub) UnregisterClient(c *Client) {
	h.unregister <- c
}

// ConnectedCount returns total active SSE connections
func (h *Hub) ConnectedCount() int {
	h.clientsMu.RLock()
	defer h.clientsMu.RUnlock()
	return len(h.clients)
}

// Start begins the event processing loop and heartbeat ticker
func (h *Hub) Start(ctx context.Context) {
	ticker := time.NewTicker(h.heartbeatInterval)
	defer ticker.Stop()

	// Subscribe to all flagcraft events if pubsub is available
	var subCh <-chan []byte
	var unsub func()
	if h.pubsub != nil {
		var err error
		subCh, unsub, err = h.pubsub.Subscribe(ctx, "*")
		if err == nil && unsub != nil {
			defer unsub()
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-h.stopCh:
			return

		case client := <-h.register:
			h.clientsMu.Lock()
			h.clients[client.ID] = client
			ek := envKey(client.TenantID, client.EnvironmentID)
			if _, exists := h.envClients[ek]; !exists {
				h.envClients[ek] = make(map[string]*Client)
			}
			h.envClients[ek][client.ID] = client
			h.clientsMu.Unlock()

		case client := <-h.unregister:
			h.clientsMu.Lock()
			if _, exists := h.clients[client.ID]; exists {
				delete(h.clients, client.ID)
				ek := envKey(client.TenantID, client.EnvironmentID)
				if m, ok := h.envClients[ek]; ok {
					delete(m, client.ID)
					if len(m) == 0 {
						delete(h.envClients, ek)
					}
				}
				close(client.Send)
			}
			h.clientsMu.Unlock()

		case payload := <-subCh:
			h.broadcastPayload(payload)

		case <-ticker.C:
			h.broadcastHeartbeat()
		}
	}
}

// Stop stops the hub
func (h *Hub) Stop() {
	close(h.stopCh)
}

// BroadcastToTenantEnv sends an event directly to all clients of a tenant/env
func (h *Hub) BroadcastToTenantEnv(tenantID, envID string, eventName string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	frame := FormatSSE(eventName, raw)

	h.clientsMu.RLock()
	defer h.clientsMu.RUnlock()

	ek := envKey(tenantID, envID)
	if clients, ok := h.envClients[ek]; ok {
		for _, client := range clients {
			select {
			case client.Send <- frame:
			default:
				// Client buffer is full; skip to maintain low latency
			}
		}
	}
}

func (h *Hub) broadcastPayload(payload []byte) {
	var event domain.FlagEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return
	}

	frame := FormatSSE("flag_update", payload)

	h.clientsMu.RLock()
	defer h.clientsMu.RUnlock()

	ek := envKey(event.TenantID, event.EnvironmentID)
	if clients, ok := h.envClients[ek]; ok {
		for _, client := range clients {
			select {
			case client.Send <- frame:
			default:
			}
		}
	}
}

func (h *Hub) broadcastHeartbeat() {
	pingFrame := []byte(": ping\n\n")

	h.clientsMu.RLock()
	defer h.clientsMu.RUnlock()

	for _, client := range h.clients {
		select {
		case client.Send <- pingFrame:
		default:
		}
	}
}

// FormatSSE formats an event into a compliant SSE message block
func FormatSSE(event string, data []byte) []byte {
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, data)
}

