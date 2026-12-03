package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
	"flagcraft/internal/service"
)

// AnomalyHandler processes incoming Sentry, Prometheus Alertmanager, and custom anomaly webhooks
type AnomalyHandler struct {
	flagService      *service.FlagService
	webhookSecret    string
	requireSignature bool
}

// NewAnomalyHandler creates a new AnomalyHandler
func NewAnomalyHandler(flagService *service.FlagService, webhookSecret string) *AnomalyHandler {
	return &AnomalyHandler{
		flagService:   flagService,
		webhookSecret: webhookSecret,
	}
}

// WithRequireSignature enforces fail-closed HMAC-SHA256 verification even if webhookSecret is empty
func (h *AnomalyHandler) WithRequireSignature(required bool) *AnomalyHandler {
	h.requireSignature = required
	return h
}

// normalizedAnomaly is the internal canonical representation parsed from any supported provider
type normalizedAnomaly struct {
	Source        string
	TenantID      string
	EnvironmentID string
	FlagKey       string
	Details       string
	Ignore        bool
}

// customAnomalyPayload represents a direct FlagCraft webhook alert
type customAnomalyPayload struct {
	FlagKey       string  `json:"flag_key"`
	TenantID      string  `json:"tenant_id"`
	EnvironmentID string  `json:"environment_id"`
	Env           string  `json:"env"`
	Source        string  `json:"source"`
	Metric        string  `json:"metric"`
	Value         float64 `json:"value"`
	Threshold     float64 `json:"threshold"`
	Severity      string  `json:"severity"`
	Reason        string  `json:"reason"`
	Status        string  `json:"status"`
}

// prometheusPayload represents a Prometheus Alertmanager webhook notification
type prometheusPayload struct {
	Status       string            `json:"status"` // "firing" or "resolved"
	CommonLabels map[string]string `json:"commonLabels"`
	Alerts       []struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"alerts"`
}

// sentryPayload represents a Sentry Issue/Metric Alert webhook payload
type sentryPayload struct {
	Action string `json:"action"` // e.g. "triggered", "resolved"
	Data   struct {
		Event *struct {
			Title string `json:"title"`
			Tags  any    `json:"tags"` // Sentry sends [["key","val"],...] or map[string]string
		} `json:"event"`
		MetricAlert *struct {
			Title string `json:"title"`
		} `json:"metric_alert"`
		TriggeredRule string `json:"triggered_rule"`
	} `json:"data"`
}

// HandleAnomaly handles POST /api/v1/webhooks/anomalies
func (h *AnomalyHandler) HandleAnomaly(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // 1MB limit
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}

	if h.requireSignature && h.webhookSecret == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "Webhook signature verification is required but WEBHOOK_SECRET is not configured")
		return
	}

	if h.webhookSecret != "" {
		if !h.verifySignature(r, body) {
			writeJSONError(w, http.StatusUnauthorized, "Invalid webhook signature")
			return
		}
	}

	defaultTenant, defaultEnv := extractTenantAndEnv(r)
	targets, ignored, err := parseAnomalyTargets(body, defaultTenant, defaultEnv, r.Header.Get("X-Webhook-Source"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if ignored {
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"status":  "ignored",
			"message": "Alert is not in firing/triggered state; no rollback executed",
		})
		return
	}

	rolledBack := make([]*domain.Flag, 0, len(targets))
	for _, target := range targets {
		flag, err := h.flagService.AutoRollback(
			r.Context(),
			target.TenantID,
			target.EnvironmentID,
			target.FlagKey,
			target.Source,
			target.Details,
		)
		if err != nil {
			if errors.Is(err, repository.ErrFlagNotFound) {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Flag %q not found for rollback", target.FlagKey))
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		rolledBack = append(rolledBack, flag)
	}

	writeJSONResponse(w, http.StatusOK, map[string]any{
		"status":           "rolled_back",
		"message":          "Auto-rolled back due to metric spike",
		"rolled_back_count": len(rolledBack),
		"flags":            rolledBack,
	})
}

func (h *AnomalyHandler) verifySignature(r *http.Request, body []byte) bool {
	sigHeader := r.Header.Get("X-FlagCraft-Signature")
	if sigHeader == "" {
		sigHeader = r.Header.Get("X-Hub-Signature-256")
	}
	if sigHeader == "" {
		sigHeader = r.Header.Get("Sentry-Hook-Signature")
	}
	if sigHeader == "" {
		return false
	}

	sigHex := strings.TrimPrefix(strings.TrimSpace(sigHeader), "sha256=")
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}

	mac := hmac.New(sha256.New, []byte(h.webhookSecret))
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(sigBytes, expected)
}

func parseAnomalyTargets(body []byte, defaultTenant, defaultEnv, sourceHint string) ([]normalizedAnomaly, bool, error) {
	// 1. Check Prometheus Alertmanager format (contains "alerts" array or "commonLabels")
	var prom promProbe
	if err := json.Unmarshal(body, &prom); err == nil && (len(prom.Alerts) > 0 || len(prom.CommonLabels) > 0) {
		var p prometheusPayload
		_ = json.Unmarshal(body, &p)

		if strings.EqualFold(p.Status, "resolved") {
			return nil, true, nil
		}

		var targets []normalizedAnomaly
		seen := make(map[string]bool)

		for _, alert := range p.Alerts {
			if strings.EqualFold(alert.Status, "resolved") {
				continue
			}
			flagKey := firstNonEmpty(alert.Labels["flag_key"], alert.Labels["feature_flag"], p.CommonLabels["flag_key"])
			if flagKey == "" {
				continue
			}
			tenantID := firstNonEmpty(alert.Labels["tenant_id"], p.CommonLabels["tenant_id"], defaultTenant)
			envID := firstNonEmpty(alert.Labels["env"], alert.Labels["environment_id"], p.CommonLabels["env"], defaultEnv)
			dedup := tenantID + ":" + envID + ":" + flagKey
			if seen[dedup] {
				continue
			}
			seen[dedup] = true

			alertName := firstNonEmpty(alert.Labels["alertname"], p.CommonLabels["alertname"], "prometheus_alert")
			summary := firstNonEmpty(alert.Annotations["summary"], alert.Annotations["description"])
			details := alertName
			if summary != "" {
				details = fmt.Sprintf("%s: %s", alertName, summary)
			}

			targets = append(targets, normalizedAnomaly{
				Source:        "prometheus",
				TenantID:      tenantID,
				EnvironmentID: envID,
				FlagKey:       flagKey,
				Details:       details,
			})
		}

		// Fallback to commonLabels if alerts array was empty
		if len(targets) == 0 && p.CommonLabels["flag_key"] != "" {
			targets = append(targets, normalizedAnomaly{
				Source:        "prometheus",
				TenantID:      firstNonEmpty(p.CommonLabels["tenant_id"], defaultTenant),
				EnvironmentID: firstNonEmpty(p.CommonLabels["env"], p.CommonLabels["environment_id"], defaultEnv),
				FlagKey:       p.CommonLabels["flag_key"],
				Details:       firstNonEmpty(p.CommonLabels["alertname"], "prometheus_alert"),
			})
		}

		if len(targets) == 0 {
			if p.Status == "firing" || len(p.Alerts) > 0 {
				return nil, false, errors.New("prometheus payload missing flag_key label")
			}
			return nil, true, nil
		}
		return targets, false, nil
	}

	// 2. Check Sentry Webhook format (contains "data" with "event" or "metric_alert")
	var sentry sentryPayload
	if err := json.Unmarshal(body, &sentry); err == nil && (sentry.Data.Event != nil || sentry.Data.MetricAlert != nil) {
		if strings.EqualFold(sentry.Action, "resolved") {
			return nil, true, nil
		}

		tags := extractSentryTags(sentry)
		flagKey := firstNonEmpty(tags["flag_key"], tags["feature_flag"], tags["flag"])
		if flagKey == "" {
			return nil, false, errors.New("sentry payload missing flag_key tag")
		}

		tenantID := firstNonEmpty(tags["tenant_id"], defaultTenant)
		envID := firstNonEmpty(tags["env"], tags["environment"], tags["environment_id"], defaultEnv)

		title := sentry.Data.TriggeredRule
		if sentry.Data.Event != nil && sentry.Data.Event.Title != "" {
			title = sentry.Data.Event.Title
		} else if sentry.Data.MetricAlert != nil && sentry.Data.MetricAlert.Title != "" {
			title = sentry.Data.MetricAlert.Title
		}

		return []normalizedAnomaly{{
			Source:        "sentry",
			TenantID:      tenantID,
			EnvironmentID: envID,
			FlagKey:       flagKey,
			Details:       title,
		}}, false, nil
	}

	// 3. Fallback to Custom Webhook format
	var custom customAnomalyPayload
	if err := json.Unmarshal(body, &custom); err != nil {
		return nil, false, errors.New("invalid anomaly webhook JSON payload")
	}

	if strings.EqualFold(custom.Status, "resolved") {
		return nil, true, nil
	}

	if strings.TrimSpace(custom.FlagKey) == "" {
		return nil, false, errors.New("flag_key is required in anomaly payload")
	}

	source := firstNonEmpty(custom.Source, sourceHint, "custom")
	tenantID := firstNonEmpty(custom.TenantID, defaultTenant)
	envID := firstNonEmpty(custom.EnvironmentID, custom.Env, defaultEnv)

	var details string
	switch {
	case custom.Reason != "":
		details = custom.Reason
	case custom.Metric != "" && (custom.Value != 0 || custom.Threshold != 0):
		details = fmt.Sprintf("metric=%s value=%.2f threshold=%.2f", custom.Metric, custom.Value, custom.Threshold)
	case custom.Metric != "":
		details = fmt.Sprintf("metric=%s", custom.Metric)
	}

	return []normalizedAnomaly{{
		Source:        source,
		TenantID:      tenantID,
		EnvironmentID: envID,
		FlagKey:       strings.TrimSpace(custom.FlagKey),
		Details:       details,
	}}, false, nil
}

type promProbe struct {
	CommonLabels map[string]string `json:"commonLabels"`
	Alerts       []json.RawMessage `json:"alerts"`
}

func extractSentryTags(s sentryPayload) map[string]string {
	res := make(map[string]string)
	if s.Data.Event == nil || s.Data.Event.Tags == nil {
		return res
	}

	switch t := s.Data.Event.Tags.(type) {
	case map[string]any:
		for k, v := range t {
			res[k] = fmt.Sprintf("%v", v)
		}
	case []any:
		for _, pair := range t {
			if arr, ok := pair.([]any); ok && len(arr) >= 2 {
				res[fmt.Sprintf("%v", arr[0])] = fmt.Sprintf("%v", arr[1])
			}
		}
	}
	return res
}

func extractTenantAndEnv(r *http.Request) (string, string) {
	q := r.URL.Query()
	tenantID := firstNonEmpty(q.Get("tenant_id"), q.Get("tenantId"), r.Header.Get("X-Tenant-ID"), "default-tenant")
	envID := firstNonEmpty(q.Get("env"), q.Get("environment_id"), r.Header.Get("X-Environment-ID"), "production")
	return strings.TrimSpace(tenantID), strings.TrimSpace(envID)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func writeJSONResponse(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	if status == http.StatusInternalServerError {
		log.Printf("[FlagCraft][Webhook] Internal error (%d): %s", status, message)
		message = "Internal server error"
	}
	writeJSONResponse(w, status, map[string]any{
		"error":  message,
		"status": status,
	})
}
