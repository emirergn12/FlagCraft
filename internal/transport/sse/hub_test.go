package sse

import (
	"context"
	"strings"
	"testing"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
)

func TestSSEHubBroadcastAndFilter(t *testing.T) {
	pubsub := repository.NewMemoryCachePubSub()
	hub := NewHub(pubsub, 10*time.Second) // 10s prevents ping race during test

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)

	// Client 1 for Tenant A, Prod
	c1 := &Client{
		ID:            "client-1",
		TenantID:      "tenant-a",
		EnvironmentID: "prod",
		Send:          make(chan []byte, 10),
		Done:          make(chan struct{}),
	}
	hub.RegisterClient(c1)

	// Client 2 for Tenant B, Dev
	c2 := &Client{
		ID:            "client-2",
		TenantID:      "tenant-b",
		EnvironmentID: "dev",
		Send:          make(chan []byte, 10),
		Done:          make(chan struct{}),
	}
	hub.RegisterClient(c2)

	// Allow goroutine to process registrations
	time.Sleep(50 * time.Millisecond)

	if count := hub.ConnectedCount(); count != 2 {
		t.Fatalf("Expected 2 connected clients, got %d", count)
	}

	// Publish an event specifically for Tenant A, Prod via Pub/Sub
	eventA := domain.FlagEvent{
		Type:          domain.EventFlagToggled,
		TenantID:      "tenant-a",
		EnvironmentID: "prod",
		FlagKey:       "payment-gateway-v3",
		Timestamp:     time.Now(),
	}
	_ = pubsub.Publish(ctx, "*", eventA)

	// Client 1 MUST receive it
	select {
	case msg := <-c1.Send:
		content := string(msg)
		if !strings.Contains(content, "event: flag_update") || !strings.Contains(content, "payment-gateway-v3") {
			t.Fatalf("Client 1 received unexpected message: %s", content)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Client 1 timed out waiting for event")
	}

	// Client 2 MUST NOT receive it (tenant/env isolation)
	select {
	case msg := <-c2.Send:
		t.Fatalf("Client 2 unexpectedly received Tenant A event: %s", string(msg))
	case <-time.After(100 * time.Millisecond):
		// Expected: no event received
	}

	// Test unregister
	hub.UnregisterClient(c1)
	time.Sleep(50 * time.Millisecond)
	if count := hub.ConnectedCount(); count != 1 {
		t.Fatalf("Expected 1 connected client after unregister, got %d", count)
	}
}

// TestSSEHeartbeatPing verifies that the hub periodically sends keep-alive ping frames
func TestSSEHeartbeatPing(t *testing.T) {
	pubsub := repository.NewMemoryCachePubSub()
	// Set 50ms heartbeat interval specifically to test ping frame delivery
	hub := NewHub(pubsub, 50*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Start(ctx)

	client := &Client{
		ID:            "ping-test-client",
		TenantID:      "tenant-ping",
		EnvironmentID: "prod",
		Send:          make(chan []byte, 10),
		Done:          make(chan struct{}),
	}
	hub.RegisterClient(client)

	select {
	case frame := <-client.Send:
		if string(frame) != ": ping\n\n" {
			t.Fatalf("Expected ': ping\\n\\n', got %s", string(frame))
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Timed out waiting for heartbeat ping frame")
	}
}
