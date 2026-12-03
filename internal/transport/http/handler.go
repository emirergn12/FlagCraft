package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
	"flagcraft/internal/service"
	"flagcraft/internal/transport/sse"
	"flagcraft/internal/webhook"
	"github.com/google/uuid"
)

var validFlagKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// Handler manages HTTP and SSE endpoints
type Handler struct {
	flagService       *service.FlagService
	sseHub            *sse.Hub
	anomalyHandler    *webhook.AnomalyHandler
	cleanupWorker     *service.CleanupWorker
	maxSSEConnections int
}

// NewHandler creates a new HTTP handler
func NewHandler(flagService *service.FlagService, sseHub *sse.Hub) *Handler {
	return &Handler{
		flagService:       flagService,
		sseHub:            sseHub,
		anomalyHandler:    webhook.NewAnomalyHandler(flagService, ""),
		maxSSEConnections: 1000,
	}
}

// WithMaxSSEConnections limits maximum simultaneous SSE streams to prevent FD/RAM exhaustion
func (h *Handler) WithMaxSSEConnections(limit int) *Handler {
	if limit > 0 {
		h.maxSSEConnections = limit
	}
	return h
}

// WithAnomalyHandler configures a custom AnomalyHandler (e.g. with HMAC secret)
func (h *Handler) WithAnomalyHandler(ah *webhook.AnomalyHandler) *Handler {
	if ah != nil {
		h.anomalyHandler = ah
	}
	return h
}

// WithCleanupWorker attaches the Dead-Flag CleanupWorker for manual trigger endpoints
func (h *Handler) WithCleanupWorker(cw *service.CleanupWorker) *Handler {
	h.cleanupWorker = cw
	return h
}

// RegisterRoutes registers all REST and SSE routes on a standard ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /health", h.HealthCheck)
	mux.HandleFunc("GET /api/v1/stream", h.StreamSSE)
	mux.HandleFunc("GET /api/v1/flags", h.ListFlags)
	mux.HandleFunc("GET /api/v1/flags/{key}", h.GetFlag)
	mux.HandleFunc("GET /api/v1/flags/{key}/audit", h.GetFlagAuditLogs)
	mux.HandleFunc("POST /api/v1/flags", h.CreateFlag)
	mux.HandleFunc("PUT /api/v1/flags/{key}", h.UpdateFlag)
	mux.HandleFunc("POST /api/v1/flags/{key}/toggle", h.ToggleFlag)
	mux.HandleFunc("POST /api/v1/evaluate/{key}", h.EvaluateFlag)
	mux.HandleFunc("POST /api/v1/evaluate", h.EvaluateAllFlags)
	mux.HandleFunc("POST /api/v1/webhooks/anomalies", h.HandleAnomalyWebhook)
	mux.HandleFunc("POST /api/v1/cleanup/scan", h.TriggerCleanupScan)
}

// HealthCheck returns service health status
func (h *Handler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"timestamp":   time.Now().UTC(),
		"connections": h.sseHub.ConnectedCount(),
	})
}

// StreamSSE handles real-time Server-Sent Events client connections
func (h *Handler) StreamSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported by client/proxy", http.StatusInternalServerError)
		return
	}

	tenantID, envID := extractTenantAndEnv(r)
	if tenantID == "" || envID == "" {
		http.Error(w, "Missing tenant_id or env query parameter / header", http.StatusBadRequest)
		return
	}

	if h.maxSSEConnections > 0 && h.sseHub.ConnectedCount() >= h.maxSSEConnections {
		writeError(w, http.StatusServiceUnavailable, "Maximum SSE connection limit reached")
		return
	}

	// Set required SSE response headers (CORS is enforced by WrapWithSecurity middleware)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // Disable Nginx proxy buffering
	flusher.Flush()

	client := &sse.Client{
		ID:            uuid.New().String(),
		TenantID:      tenantID,
		EnvironmentID: envID,
		Send:          make(chan []byte, 64),
		Done:          make(chan struct{}),
	}

	h.sseHub.RegisterClient(client)
	defer func() {
		h.sseHub.UnregisterClient(client)
	}()

	// 1. Initial State Sync: send all current flags immediately upon connection
	flags, err := h.flagService.ListFlags(r.Context(), tenantID, envID)
	if err == nil {
		syncPayload, _ := json.Marshal(map[string]any{
			"type":      domain.EventInitialSync,
			"flags":     flags,
			"timestamp": time.Now().UTC(),
		})
		_, _ = w.Write(sse.FormatSSE("sync", syncPayload))
		flusher.Flush()
	}

	// 2. Stream events to client
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-client.Send:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// ListFlags returns all flags for the tenant/env
func (h *Handler) ListFlags(w http.ResponseWriter, r *http.Request) {
	tenantID, envID := extractTenantAndEnv(r)
	if tenantID == "" || envID == "" {
		http.Error(w, "Missing tenant_id or env query parameter / header", http.StatusBadRequest)
		return
	}

	flags, err := h.flagService.ListFlags(r.Context(), tenantID, envID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if flags == nil {
		flags = []*domain.Flag{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"flags": flags,
		"count": len(flags),
	})
}

// GetFlag returns a single flag
func (h *Handler) GetFlag(w http.ResponseWriter, r *http.Request) {
	tenantID, envID := extractTenantAndEnv(r)
	key := r.PathValue("key")
	if key == "" {
		http.Error(w, "Missing flag key", http.StatusBadRequest)
		return
	}

	flag, err := h.flagService.GetFlag(r.Context(), tenantID, envID, key)
	if err != nil {
		if errors.Is(err, repository.ErrFlagNotFound) {
			writeError(w, http.StatusNotFound, "Flag not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, flag)
}

// CreateFlag creates a new flag
func (h *Handler) CreateFlag(w http.ResponseWriter, r *http.Request) {
	var flag domain.Flag
	if err := json.NewDecoder(r.Body).Decode(&flag); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	tenantID, envID := extractTenantAndEnv(r)
	if flag.TenantID == "" {
		flag.TenantID = tenantID
	}
	if flag.EnvironmentID == "" {
		flag.EnvironmentID = envID
	}

	if flag.Key == "" || flag.TenantID == "" || flag.EnvironmentID == "" {
		writeError(w, http.StatusBadRequest, "key, tenant_id, and environment_id are required")
		return
	}
	if !validFlagKeyPattern.MatchString(flag.Key) {
		writeError(w, http.StatusBadRequest, "invalid flag key format (alphanumeric, '.', '_', '-' only, max 128 chars)")
		return
	}
	if flag.RolloutPercentage < 0 || flag.RolloutPercentage > 100 {
		writeError(w, http.StatusBadRequest, "rollout_percentage must be between 0 and 100")
		return
	}

	actor := r.Header.Get("X-User-Email")
	if actor == "" {
		actor = "system:api"
	}

	if err := h.flagService.CreateFlag(r.Context(), &flag, actor, "Created via REST API"); err != nil {
		if errors.Is(err, repository.ErrFlagExists) {
			writeError(w, http.StatusConflict, "Flag already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, flag)
}

// UpdateFlag updates an existing flag
func (h *Handler) UpdateFlag(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var flag domain.Flag
	if err := json.NewDecoder(r.Body).Decode(&flag); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	tenantID, envID := extractTenantAndEnv(r)
	if flag.TenantID == "" {
		flag.TenantID = tenantID
	}
	if flag.EnvironmentID == "" {
		flag.EnvironmentID = envID
	}
	flag.Key = key
	if !validFlagKeyPattern.MatchString(flag.Key) {
		writeError(w, http.StatusBadRequest, "invalid flag key format")
		return
	}
	if flag.RolloutPercentage < 0 || flag.RolloutPercentage > 100 {
		writeError(w, http.StatusBadRequest, "rollout_percentage must be between 0 and 100")
		return
	}

	actor := r.Header.Get("X-User-Email")
	if actor == "" {
		actor = "system:api"
	}

	if err := h.flagService.UpdateFlag(r.Context(), &flag, actor, "Updated via REST API"); err != nil {
		if errors.Is(err, repository.ErrFlagNotFound) {
			writeError(w, http.StatusNotFound, "Flag not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, flag)
}

// ToggleFlag toggles the enabled state of a flag
func (h *Handler) ToggleFlag(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	tenantID, envID := extractTenantAndEnv(r)

	var body struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	actor := r.Header.Get("X-User-Email")
	if actor == "" {
		actor = "system:api"
	}
	reason := body.Reason
	if reason == "" {
		reason = fmt.Sprintf("Flag enabled toggled to %v", body.Enabled)
	}

	flag, err := h.flagService.ToggleFlag(r.Context(), tenantID, envID, key, body.Enabled, actor, reason)
	if err != nil {
		if errors.Is(err, repository.ErrFlagNotFound) {
			writeError(w, http.StatusNotFound, "Flag not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, flag)
}

// EvaluateFlag evaluates a single flag against context
func (h *Handler) EvaluateFlag(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	tenantID, envID := extractTenantAndEnv(r)

	var ctx domain.EvaluationContext
	if r.Body != nil && r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&ctx)
	}

	result, err := h.flagService.Evaluate(r.Context(), tenantID, envID, key, &ctx)
	if err != nil {
		if errors.Is(err, repository.ErrFlagNotFound) {
			writeError(w, http.StatusNotFound, "Flag not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// EvaluateAllFlags evaluates all flags against context
func (h *Handler) EvaluateAllFlags(w http.ResponseWriter, r *http.Request) {
	tenantID, envID := extractTenantAndEnv(r)

	var ctx domain.EvaluationContext
	if r.Body != nil && r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&ctx)
	}

	results, err := h.flagService.EvaluateAll(r.Context(), tenantID, envID, &ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"count":   len(results),
	})
}

// GetFlagAuditLogs returns audit trail for a specific feature flag
func (h *Handler) GetFlagAuditLogs(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	tenantID, _ := extractTenantAndEnv(r)
	if key == "" {
		writeError(w, http.StatusBadRequest, "Missing flag key")
		return
	}

	logs, err := h.flagService.ListAuditLogs(r.Context(), tenantID, key, 50)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if logs == nil {
		logs = []*domain.AuditLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"flag_key": key,
		"logs":     logs,
		"count":    len(logs),
	})
}

// HandleAnomalyWebhook delegates Sentry/Prometheus/Custom anomaly alerts to AnomalyHandler
func (h *Handler) HandleAnomalyWebhook(w http.ResponseWriter, r *http.Request) {
	if h.anomalyHandler == nil {
		writeError(w, http.StatusServiceUnavailable, "Anomaly webhook handler not configured")
		return
	}
	h.anomalyHandler.HandleAnomaly(w, r)
}

// TriggerCleanupScan triggers an on-demand Dead-Flag detection and GitHub PR scan
func (h *Handler) TriggerCleanupScan(w http.ResponseWriter, r *http.Request) {
	if h.cleanupWorker == nil {
		writeError(w, http.StatusServiceUnavailable, "Dead-flag cleanup worker not configured")
		return
	}
	res, err := h.cleanupWorker.RunOnce(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func extractTenantAndEnv(r *http.Request) (string, string) {
	q := r.URL.Query()

	tenantID := q.Get("tenant_id")
	if tenantID == "" {
		tenantID = q.Get("tenantId")
	}
	if tenantID == "" {
		tenantID = r.Header.Get("X-Tenant-ID")
	}
	if tenantID == "" {
		tenantID = "default-tenant"
	}

	envID := q.Get("env")
	if envID == "" {
		envID = q.Get("environment_id")
	}
	if envID == "" {
		envID = r.Header.Get("X-Environment-ID")
	}
	if envID == "" {
		envID = "production"
	}

	return strings.TrimSpace(tenantID), strings.TrimSpace(envID)
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	if status == http.StatusInternalServerError {
		log.Printf("[FlagCraft][HTTP] Internal error (%d): %s", status, message)
		message = "Internal server error"
	}
	writeJSON(w, status, map[string]any{
		"error":  message,
		"status": status,
	})
}

