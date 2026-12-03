package service

import (
	"context"
	"testing"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
)

func setupTestService() (*FlagService, *repository.MemoryFlagRepo, *repository.MemoryAuditRepo, *repository.MemoryCachePubSub) {
	flagRepo := repository.NewMemoryFlagRepo()
	auditRepo := repository.NewMemoryAuditRepo()
	cachePubSub := repository.NewMemoryCachePubSub()
	svc := NewFlagService(flagRepo, auditRepo, cachePubSub, cachePubSub, 1*time.Minute)
	return svc, flagRepo, auditRepo, cachePubSub
}

func TestFlagServiceCacheAside(t *testing.T) {
	svc, _, _, cache := setupTestService()
	ctx := context.Background()

	flag := &domain.Flag{
		TenantID:      "t1",
		EnvironmentID: "prod",
		Key:           "new-ui",
		Name:          "New UI Feature",
		Type:          domain.FlagTypeBoolean,
		Enabled:       true,
		DefaultValue:  true,
	}

	// 1. Create flag
	err := svc.CreateFlag(ctx, flag, "user:dev@flagcraft.io", "Initial rollout")
	if err != nil {
		t.Fatalf("Failed to create flag: %v", err)
	}

	// 2. Cache should now have the flag
	cachedFlag, err := cache.GetFlag(ctx, "t1", "prod", "new-ui")
	if err != nil || cachedFlag == nil {
		t.Fatalf("Flag was not populated in cache")
	}
	if cachedFlag.Key != "new-ui" || !cachedFlag.Enabled {
		t.Fatalf("Cached flag mismatch: %+v", cachedFlag)
	}

	// 3. Toggle flag
	toggled, err := svc.ToggleFlag(ctx, "t1", "prod", "new-ui", false, "user:dev@flagcraft.io", "Emergency disable")
	if err != nil {
		t.Fatalf("Failed to toggle flag: %v", err)
	}
	if toggled.Enabled {
		t.Fatalf("Expected flag to be disabled")
	}

	// 4. Verify cache updated
	cachedAfterToggle, err := cache.GetFlag(ctx, "t1", "prod", "new-ui")
	if err != nil || cachedAfterToggle.Enabled {
		t.Fatalf("Cache was not updated after toggle: %+v", cachedAfterToggle)
	}
}

func TestFlagServicePubSubAndAudit(t *testing.T) {
	svc, _, auditRepo, cachePubSub := setupTestService()
	ctx := context.Background()

	// Subscribe to pubsub channel
	eventsCh, cleanup, err := cachePubSub.Subscribe(ctx, ChannelName("t1", "prod"))
	if err != nil {
		t.Fatalf("Failed to subscribe: %v", err)
	}
	defer cleanup()

	flag := &domain.Flag{
		TenantID:      "t1",
		EnvironmentID: "prod",
		Key:           "rate-limiter-v2",
		Name:          "Rate Limiter V2",
		Type:          domain.FlagTypeBoolean,
		Enabled:       true,
		DefaultValue:  true,
	}

	// Create flag
	_ = svc.CreateFlag(ctx, flag, "admin@flagcraft.io", "New feature")

	// Verify Pub/Sub event received
	select {
	case payload := <-eventsCh:
		if len(payload) == 0 {
			t.Fatalf("Received empty payload")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Timed out waiting for Pub/Sub event")
	}

	// Verify Audit Log was recorded
	logs, err := auditRepo.ListByFlag(ctx, "t1", "rate-limiter-v2", 10)
	if err != nil || len(logs) == 0 {
		t.Fatalf("Expected audit log entry, found: %v", logs)
	}
	if logs[0].Action != domain.EventFlagCreated {
		t.Fatalf("Expected action FLAG_CREATED, got %s", logs[0].Action)
	}
}

