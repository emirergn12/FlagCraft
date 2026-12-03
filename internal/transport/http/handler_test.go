package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
	"flagcraft/internal/service"
	"flagcraft/internal/transport/sse"
)

type ssePipeWriter struct {
	header http.Header
	writer *io.PipeWriter
	status int
}

func newSSEPipeWriter() (*ssePipeWriter, *io.PipeReader) {
	pr, pw := io.Pipe()
	return &ssePipeWriter{
		header: make(http.Header),
		writer: pw,
		status: http.StatusOK,
	}, pr
}

func (p *ssePipeWriter) Header() http.Header {
	return p.header
}

func (p *ssePipeWriter) Write(b []byte) (int, error) {
	return p.writer.Write(b)
}

func (p *ssePipeWriter) WriteHeader(statusCode int) {
	p.status = statusCode
}

func (p *ssePipeWriter) Flush() {
	// in-memory flush
}

func setupTestHandler() (*Handler, *service.FlagService, *sse.Hub, func()) {
	flagRepo := repository.NewMemoryFlagRepo()
	auditRepo := repository.NewMemoryAuditRepo()
	cachePubSub := repository.NewMemoryCachePubSub()

	flagService := service.NewFlagService(flagRepo, auditRepo, cachePubSub, cachePubSub, 5*time.Minute)
	sseHub := sse.NewHub(cachePubSub, 10*time.Second)

	hubCtx, hubCancel := context.WithCancel(context.Background())
	go sseHub.Start(hubCtx)

	handler := NewHandler(flagService, sseHub)

	cleanup := func() {
		hubCancel()
		sseHub.Stop()
	}

	return handler, flagService, sseHub, cleanup
}

func TestSSELiveStreamAndFlagToggle(t *testing.T) {
	handler, svc, _, cleanup := setupTestHandler()
	defer cleanup()

	tenantID := "tenant-test"
	envID := "production"

	// 1. Pre-create an initial flag
	initialFlag := &domain.Flag{
		TenantID:      tenantID,
		EnvironmentID: envID,
		Key:           "banner-promo",
		Name:          "Promo Banner",
		Type:          domain.FlagTypeBoolean,
		Enabled:       false,
		DefaultValue:  false,
	}
	_ = svc.CreateFlag(context.Background(), initialFlag, "admin@flagcraft.io", "Initial")

	// 2. Setup in-memory SSE stream pipe
	pipeWriter, pipeReader := newSSEPipeWriter()
	defer pipeReader.Close()
	defer pipeWriter.writer.Close()

	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()

	streamReq := httptest.NewRequest("GET", "/api/v1/stream?tenant_id="+tenantID+"&env="+envID, nil)
	streamReq = streamReq.WithContext(reqCtx)

	// Run SSE stream handler in background goroutine
	go func() {
		handler.StreamSSE(pipeWriter, streamReq)
	}()

	reader := bufio.NewReader(pipeReader)

	// 3. Read initial sync message from SSE stream
	syncCh := make(chan bool, 1)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "event: sync") {
				syncCh <- true
				return
			}
		}
	}()

	select {
	case <-syncCh:
		// Initial sync received successfully
	case <-time.After(1 * time.Second):
		t.Fatalf("Timed out waiting for initial SSE sync frame")
	}

	// 4. Trigger a Flag Toggle via REST API
	toggleBody, _ := json.Marshal(map[string]any{"enabled": true, "reason": "Flash sale started"})
	toggleReq := httptest.NewRequest("POST", "/api/v1/flags/banner-promo/toggle?tenant_id="+tenantID+"&env="+envID, bytes.NewBuffer(toggleBody))
	toggleReq.SetPathValue("key", "banner-promo")
	toggleReq.Header.Set("Content-Type", "application/json")

	toggleRec := httptest.NewRecorder()
	handler.ToggleFlag(toggleRec, toggleReq)

	if toggleRec.Code != http.StatusOK {
		t.Fatalf("Toggle request failed, status: %d, body: %s", toggleRec.Code, toggleRec.Body.String())
	}

	// 5. Verify SSE stream received real-time "flag_update" event
	updateCh := make(chan bool, 1)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "event: flag_update") {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.Contains(dataLine, "banner-promo") && strings.Contains(dataLine, "FLAG_TOGGLED") {
					updateCh <- true
					return
				}
			}
		}
	}()

	select {
	case <-updateCh:
		// Real-time update frame received
	case <-time.After(2 * time.Second):
		t.Fatalf("Timed out waiting for real-time SSE flag_update frame")
	}
}

func TestEvaluateEndpoint(t *testing.T) {
	handler, svc, _, cleanup := setupTestHandler()
	defer cleanup()

	tenantID := "t-eval"
	envID := "prod"

	// Create targeted flag
	flag := &domain.Flag{
		TenantID:          tenantID,
		EnvironmentID:     envID,
		Key:               "new-checkout",
		Name:              "New Checkout",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 0,
		DefaultValue:      false,
		Rules: []domain.Rule{
			{
				ID:         "rule-vip",
				Order:      1,
				Attribute:  "role",
				Operator:   domain.OpEquals,
				Values:     []string{"vip"},
				ServeValue: true,
				Enabled:    true,
			},
		},
	}
	_ = svc.CreateFlag(context.Background(), flag, "admin", "test")

	// 1. Evaluate for VIP user
	vipContext, _ := json.Marshal(domain.EvaluationContext{
		UserID: "user-1",
		Role:   "vip",
	})
	reqVIP := httptest.NewRequest("POST", "/api/v1/evaluate/new-checkout?tenant_id="+tenantID+"&env="+envID, bytes.NewBuffer(vipContext))
	reqVIP.SetPathValue("key", "new-checkout")
	recVIP := httptest.NewRecorder()
	handler.EvaluateFlag(recVIP, reqVIP)

	if recVIP.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK, got %d", recVIP.Code)
	}

	var resVIP domain.EvaluationResult
	_ = json.NewDecoder(recVIP.Body).Decode(&resVIP)
	if !resVIP.Enabled || resVIP.MatchedRuleID != "rule-vip" {
		t.Fatalf("Expected VIP to match rule-vip, got: %+v", resVIP)
	}

	// 2. Evaluate for Standard user
	stdContext, _ := json.Marshal(domain.EvaluationContext{
		UserID: "user-2",
		Role:   "standard",
	})
	reqStd := httptest.NewRequest("POST", "/api/v1/evaluate/new-checkout?tenant_id="+tenantID+"&env="+envID, bytes.NewBuffer(stdContext))
	reqStd.SetPathValue("key", "new-checkout")
	recStd := httptest.NewRecorder()
	handler.EvaluateFlag(recStd, reqStd)

	if recStd.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK, got %d", recStd.Code)
	}

	var resStd domain.EvaluationResult
	_ = json.NewDecoder(recStd.Body).Decode(&resStd)
	if resStd.Enabled {
		t.Fatalf("Expected standard user to be disabled, got: %+v", resStd)
	}
}

func TestListAndCreateFlags(t *testing.T) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()

	tenantID := "t-list"
	envID := "dev"

	// 1. Create a flag via HTTP POST
	newFlag := domain.Flag{
		TenantID:      tenantID,
		EnvironmentID: envID,
		Key:           "feature-x",
		Name:          "Feature X",
		Type:          domain.FlagTypeBoolean,
		Enabled:       true,
		DefaultValue:  false,
	}
	body, _ := json.Marshal(newFlag)
	req := httptest.NewRequest("POST", "/api/v1/flags?tenant_id="+tenantID+"&env="+envID, bytes.NewBuffer(body))
	rec := httptest.NewRecorder()
	handler.CreateFlag(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. List flags
	listReq := httptest.NewRequest("GET", "/api/v1/flags?tenant_id="+tenantID+"&env="+envID, nil)
	listRec := httptest.NewRecorder()
	handler.ListFlags(listRec, listReq)

	if listRec.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK, got %d", listRec.Code)
	}

	var listResp struct {
		Flags []*domain.Flag `json:"flags"`
		Count int            `json:"count"`
	}
	_ = json.NewDecoder(listRec.Body).Decode(&listResp)
	if listResp.Count != 1 || listResp.Flags[0].Key != "feature-x" {
		t.Fatalf("Unexpected list response: %+v", listResp)
	}
}

func TestAnomalyWebhookAndAuditRoute(t *testing.T) {
	handler, svc, _, cleanup := setupTestHandler()
	defer cleanup()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	tenantID := "t-hook"
	envID := "prod"

	_ = svc.CreateFlag(context.Background(), &domain.Flag{
		TenantID:          tenantID,
		EnvironmentID:     envID,
		Key:               "ai-search",
		Name:              "AI Search",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 75,
		DefaultValue:      false,
	}, "admin", "Launch")

	// Trigger POST /api/v1/webhooks/anomalies through full mux
	anomalyPayload := `{"flag_key":"ai-search","tenant_id":"t-hook","environment_id":"prod","metric":"http_5xx","value":9.2}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/anomalies", strings.NewReader(anomalyPayload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK from anomaly webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify flag disabled & rolled back to 0%
	f, err := svc.GetFlag(context.Background(), tenantID, envID, "ai-search")
	if err != nil || f.Enabled || f.RolloutPercentage != 0 {
		t.Fatalf("Expected flag rolled back, got err=%v flag=%+v", err, f)
	}

	// Verify GET /api/v1/flags/{key}/audit returns the auto-rollback audit entry
	auditReq := httptest.NewRequest(http.MethodGet, "/api/v1/flags/ai-search/audit?tenant_id="+tenantID, nil)
	auditRec := httptest.NewRecorder()
	mux.ServeHTTP(auditRec, auditReq)

	if auditRec.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK from audit endpoint, got %d", auditRec.Code)
	}
	if !strings.Contains(auditRec.Body.String(), "Auto-rolled back due to metric spike") {
		t.Fatalf("Expected audit log reason in response: %s", auditRec.Body.String())
	}
}
