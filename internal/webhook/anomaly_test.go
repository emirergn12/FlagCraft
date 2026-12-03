package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
	"flagcraft/internal/service"
)

func setupWebhookTest(secret string) (*AnomalyHandler, *service.FlagService, *repository.MemoryAuditRepo, *repository.MemoryCachePubSub) {
	flagRepo := repository.NewMemoryFlagRepo()
	auditRepo := repository.NewMemoryAuditRepo()
	cachePubSub := repository.NewMemoryCachePubSub()
	svc := service.NewFlagService(flagRepo, auditRepo, cachePubSub, cachePubSub, 5*time.Minute)
	handler := NewAnomalyHandler(svc, secret)
	return handler, svc, auditRepo, cachePubSub
}

func seedFlag(t *testing.T, svc *service.FlagService, tenantID, envID, key string, rollout int) {
	t.Helper()
	err := svc.CreateFlag(context.Background(), &domain.Flag{
		TenantID:          tenantID,
		EnvironmentID:     envID,
		Key:               key,
		Name:              key,
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: rollout,
		DefaultValue:      false,
	}, "admin@flagcraft.io", "Seed flag")
	if err != nil {
		t.Fatalf("failed to seed flag: %v", err)
	}
}

func TestCustomAnomalyTriggersAutoRollback(t *testing.T) {
	handler, svc, auditRepo, pubsub := setupWebhookTest("")
	ctx := context.Background()
	seedFlag(t, svc, "tenant-1", "production", "checkout-v2", 50)

	eventsCh, cleanup, err := pubsub.Subscribe(ctx, service.ChannelName("tenant-1", "production"))
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}
	defer cleanup()

	payload := `{
		"flag_key": "checkout-v2",
		"tenant_id": "tenant-1",
		"environment_id": "production",
		"metric": "http_500_rate",
		"value": 8.4,
		"threshold": 1.0,
		"severity": "critical"
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleAnomaly(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify flag is disabled and rollout is 0%
	updated, err := svc.GetFlag(ctx, "tenant-1", "production", "checkout-v2")
	if err != nil {
		t.Fatalf("GetFlag failed: %v", err)
	}
	if updated.Enabled || updated.RolloutPercentage != 0 {
		t.Fatalf("expected flag rolled back to disabled/0%%, got enabled=%v rollout=%d", updated.Enabled, updated.RolloutPercentage)
	}

	// Verify audit log message
	logs, err := auditRepo.ListByFlag(ctx, "tenant-1", "checkout-v2", 10)
	if err != nil || len(logs) == 0 {
		t.Fatalf("expected audit log, got err=%v len=%d", err, len(logs))
	}
	latest := logs[0]
	if latest.Action != domain.EventAutoRollback {
		t.Fatalf("expected action %s, got %s", domain.EventAutoRollback, latest.Action)
	}
	if !strings.Contains(latest.Reason, "Auto-rolled back due to metric spike") {
		t.Fatalf("expected audit reason to contain 'Auto-rolled back due to metric spike', got %q", latest.Reason)
	}

	// Verify Pub/Sub AUTO_ROLLBACK event emitted
	select {
	case msg := <-eventsCh:
		var ev domain.FlagEvent
		if err := json.Unmarshal(msg, &ev); err != nil {
			t.Fatalf("failed to unmarshal event: %v", err)
		}
		if ev.Type != domain.EventAutoRollback || ev.FlagKey != "checkout-v2" {
			t.Fatalf("unexpected pubsub event: %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for AUTO_ROLLBACK pubsub event")
	}
}

func TestPrometheusAlertmanagerWebhook(t *testing.T) {
	handler, svc, auditRepo, _ := setupWebhookTest("")
	ctx := context.Background()
	seedFlag(t, svc, "tenant-prom", "prod", "search-rerank", 100)

	// 1. Resolved alert should be ignored
	resolvedBody := `{
		"status": "resolved",
		"commonLabels": {"flag_key": "search-rerank", "tenant_id": "tenant-prom", "env": "prod"}
	}`
	reqRes := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", strings.NewReader(resolvedBody))
	recRes := httptest.NewRecorder()
	handler.HandleAnomaly(recRes, reqRes)
	if recRes.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for resolved alert, got %d", recRes.Code)
	}
	flagAfterResolved, _ := svc.GetFlag(ctx, "tenant-prom", "prod", "search-rerank")
	if !flagAfterResolved.Enabled {
		t.Fatalf("resolved alert must not disable flag")
	}

	// 2. Firing alert must trigger auto-rollback
	firingBody := `{
		"status": "firing",
		"commonLabels": {"alertname": "High5xxSpike", "tenant_id": "tenant-prom", "env": "prod"},
		"alerts": [
			{
				"status": "firing",
				"labels": {"flag_key": "search-rerank"},
				"annotations": {"summary": "5xx error rate jumped to 15%"}
			}
		]
	}`
	reqFire := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", strings.NewReader(firingBody))
	recFire := httptest.NewRecorder()
	handler.HandleAnomaly(recFire, reqFire)
	if recFire.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for firing alert, got %d: %s", recFire.Code, recFire.Body.String())
	}

	flagAfterFiring, _ := svc.GetFlag(ctx, "tenant-prom", "prod", "search-rerank")
	if flagAfterFiring.Enabled || flagAfterFiring.RolloutPercentage != 0 {
		t.Fatalf("expected firing alert to rollback flag, got enabled=%v rollout=%d",
			flagAfterFiring.Enabled, flagAfterFiring.RolloutPercentage)
	}

	logs, _ := auditRepo.ListByFlag(ctx, "tenant-prom", "search-rerank", 5)
	if len(logs) == 0 || !strings.Contains(logs[0].Reason, "Auto-rolled back due to metric spike") {
		t.Fatalf("expected auto-rollback audit entry, got %+v", logs)
	}
}

func TestSentryWebhook(t *testing.T) {
	handler, svc, _, _ := setupWebhookTest("")
	ctx := context.Background()
	seedFlag(t, svc, "tenant-sentry", "production", "new-payment-sdk", 25)

	sentryBody := `{
		"action": "triggered",
		"data": {
			"event": {
				"title": "TypeError: Cannot read properties of undefined",
				"tags": [
					["flag_key", "new-payment-sdk"],
					["tenant_id", "tenant-sentry"],
					["environment", "production"]
				]
			}
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", strings.NewReader(sentryBody))
	rec := httptest.NewRecorder()
	handler.HandleAnomaly(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	flag, _ := svc.GetFlag(ctx, "tenant-sentry", "production", "new-payment-sdk")
	if flag.Enabled || flag.RolloutPercentage != 0 {
		t.Fatalf("expected Sentry alert to disable flag, got %+v", flag)
	}
}

func TestWebhookHMACSignatureVerification(t *testing.T) {
	secret := "super-secret-signing-key"
	handler, svc, _, _ := setupWebhookTest(secret)
	seedFlag(t, svc, "t-sec", "prod", "billing-v3", 100)

	payload := []byte(`{"flag_key":"billing-v3","tenant_id":"t-sec","env":"prod","metric":"errors","value":50}`)

	// 1. Missing signature -> 401
	reqNoSig := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", bytes.NewReader(payload))
	recNoSig := httptest.NewRecorder()
	handler.HandleAnomaly(recNoSig, reqNoSig)
	if recNoSig.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without signature, got %d", recNoSig.Code)
	}

	// 2. Valid HMAC-SHA256 signature -> 200
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	reqValid := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", bytes.NewReader(payload))
	reqValid.Header.Set("X-FlagCraft-Signature", sig)
	recValid := httptest.NewRecorder()
	handler.HandleAnomaly(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid signature, got %d: %s", recValid.Code, recValid.Body.String())
	}
}

func TestWebhookFailClosedWhenSignatureRequired(t *testing.T) {
	handler, svc, _, _ := setupWebhookTest("")
	handler.WithRequireSignature(true)
	seedFlag(t, svc, "t-failclosed", "prod", "critical-flag", 100)

	payload := []byte(`{"flag_key":"critical-flag","tenant_id":"t-failclosed","env":"prod","metric":"errors","value":50}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	handler.HandleAnomaly(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 fail-closed when secret missing and required, got %d", rec.Code)
	}
	flag, _ := svc.GetFlag(context.Background(), "t-failclosed", "prod", "critical-flag")
	if !flag.Enabled {
		t.Fatalf("flag must remain enabled when fail-closed rejects unsigned webhook")
	}
}
