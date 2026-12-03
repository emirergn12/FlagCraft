package http

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityAPIKeyAuth(t *testing.T) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	secured := WrapWithSecurity(mux, SecurityOptions{
		APIKeys: []string{"fc_live_secret_123"},
	})

	// 1. /health remains publicly accessible
	healthReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	healthRec := httptest.NewRecorder()
	secured.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected /health 200, got %d", healthRec.Code)
	}

	// 2. Protected route without API key -> 401
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	unauthRec := httptest.NewRecorder()
	secured.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without API key, got %d", unauthRec.Code)
	}

	// 3. Valid X-API-Key -> 200
	authReq := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	authReq.Header.Set("X-API-Key", "fc_live_secret_123")
	authRec := httptest.NewRecorder()
	secured.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with X-API-Key, got %d", authRec.Code)
	}

	// 4. Valid Authorization: Bearer -> 200
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	bearerReq.Header.Set("Authorization", "Bearer fc_live_secret_123")
	bearerRec := httptest.NewRecorder()
	secured.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with Bearer token, got %d", bearerRec.Code)
	}
}

func TestSecurityRateLimiting(t *testing.T) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	secured := WrapWithSecurity(mux, SecurityOptions{
		RateLimitRPS:   2,
		RateLimitBurst: 2,
	})

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
		req.RemoteAddr = "10.0.0.5:12345"
		rec := httptest.NewRecorder()
		secured.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200, got %d", i, rec.Code)
		}
	}

	// 3rd immediate request from same IP must hit 429
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	req3.RemoteAddr = "10.0.0.5:12345"
	rec3 := httptest.NewRecorder()
	secured.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests, got %d", rec3.Code)
	}
}

func TestSecurityHeadersCORSAndInputValidation(t *testing.T) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	secured := WrapWithSecurity(mux, SecurityOptions{
		CORSAllowedOrigins: []string{"https://app.flagcraft.io"},
		MaxBodyBytes:       128,
	})

	// 1. Disallowed origin must NOT be reflected; security headers must be present
	reqEvil := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	reqEvil.Header.Set("Origin", "https://evil.example.com")
	recEvil := httptest.NewRecorder()
	secured.ServeHTTP(recEvil, reqEvil)
	if recEvil.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed CORS origin was reflected: %s", recEvil.Header().Get("Access-Control-Allow-Origin"))
	}
	if recEvil.Header().Get("X-Content-Type-Options") != "nosniff" || recEvil.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers")
	}

	// 2. Allowed origin is reflected cleanly
	reqGood := httptest.NewRequest(http.MethodGet, "/api/v1/flags?tenant_id=t1&env=prod", nil)
	reqGood.Header.Set("Origin", "https://app.flagcraft.io")
	recGood := httptest.NewRecorder()
	secured.ServeHTTP(recGood, reqGood)
	if recGood.Header().Get("Access-Control-Allow-Origin") != "https://app.flagcraft.io" {
		t.Fatalf("allowed CORS origin not set")
	}

	// 3. Oversized body (> 128 bytes) rejected
	hugeBody := bytes.Repeat([]byte("a"), 256)
	reqBig := httptest.NewRequest(http.MethodPost, "/api/v1/flags?tenant_id=t1&env=prod", bytes.NewReader(hugeBody))
	recBig := httptest.NewRecorder()
	secured.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on oversized body, got %d", recBig.Code)
	}

	// 4. Invalid flag key (`../evil`) and invalid rollout (>100) rejected
	badKeyReq := httptest.NewRequest(http.MethodPost, "/api/v1/flags?tenant_id=t1&env=prod",
		strings.NewReader(`{"key":"../evil","type":"BOOLEAN"}`))
	badKeyRec := httptest.NewRecorder()
	secured.ServeHTTP(badKeyRec, badKeyReq)
	if badKeyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid flag key, got %d", badKeyRec.Code)
	}

	badRolloutReq := httptest.NewRequest(http.MethodPost, "/api/v1/flags?tenant_id=t1&env=prod",
		strings.NewReader(`{"key":"valid-key","type":"BOOLEAN","rollout_percentage":150}`))
	badRolloutRec := httptest.NewRecorder()
	secured.ServeHTTP(badRolloutRec, badRolloutReq)
	if badRolloutRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for rollout_percentage > 100, got %d", badRolloutRec.Code)
	}
}
