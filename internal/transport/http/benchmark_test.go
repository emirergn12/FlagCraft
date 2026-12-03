package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"flagcraft/internal/domain"
)

func seedBenchmarkFlag(tb testing.TB, handler *Handler) *http.ServeMux {
	tb.Helper()
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	_ = handler.flagService.CreateFlag(context.Background(), &domain.Flag{
		TenantID:          "bench-tenant",
		EnvironmentID:     "prod",
		Key:               "bench-checkout-v2",
		Name:              "Benchmark Flag",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 35,
		RolloutAttribute:  "userId",
		DefaultValue:      false,
		Rules: []domain.Rule{
			{
				ID:         "r-vip",
				Order:      1,
				Attribute:  "role",
				Operator:   domain.OpIn,
				Values:     []string{"vip", "admin"},
				ServeValue: true,
				Enabled:    true,
			},
		},
	}, "bench", "setup")

	return mux
}

func BenchmarkHTTPEvaluateHandler(b *testing.B) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()
	mux := seedBenchmarkFlag(b, handler)

	payload, _ := json.Marshal(domain.EvaluationContext{
		UserID:  "user-987654",
		Country: "TR",
		Role:    "member",
		IP:      "10.0.1.5",
	})

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/evaluate/bench-checkout-v2?tenant_id=bench-tenant&env=prod",
				bytes.NewReader(payload),
			)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("unexpected status: %d", rec.Code)
			}
		}
	})
}

// TestHTTPThroughputAndLatencyReport measures concurrent HTTP handler throughput (RPS) and p50/p95/p99 latency
func TestHTTPThroughputAndLatencyReport(t *testing.T) {
	handler, _, _, cleanup := setupTestHandler()
	defer cleanup()
	mux := seedBenchmarkFlag(t, handler)

	payload, _ := json.Marshal(domain.EvaluationContext{
		UserID:  "user-latency-check",
		Country: "TR",
		Role:    "member",
		IP:      "192.168.1.10",
	})

	const workers = 16
	const reqsPerWorker = 1500
	const totalReqs = workers * reqsPerWorker

	latencies := make([]time.Duration, totalReqs)
	var wg sync.WaitGroup
	wg.Add(workers)

	startAll := time.Now()
	for w := 0; w < workers; w++ {
		workerID := w
		go func() {
			defer wg.Done()
			baseIdx := workerID * reqsPerWorker
			for i := 0; i < reqsPerWorker; i++ {
				t0 := time.Now()
				req := httptest.NewRequest(
					http.MethodPost,
					"/api/v1/evaluate/bench-checkout-v2?tenant_id=bench-tenant&env=prod",
					bytes.NewReader(payload),
				)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				latencies[baseIdx+i] = time.Since(t0)
				if rec.Code != http.StatusOK {
					t.Errorf("unexpected status %d", rec.Code)
					return
				}
			}
		}()
	}
	wg.Wait()
	totalElapsed := time.Since(startAll)

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[int(float64(totalReqs)*0.50)]
	p95 := latencies[int(float64(totalReqs)*0.95)]
	p99 := latencies[int(float64(totalReqs)*0.99)]
	rps := float64(totalReqs) / totalElapsed.Seconds()

	t.Logf("HTTP Evaluate Load Report (%d requests across %d goroutines in %v):", totalReqs, workers, totalElapsed)
	t.Logf("  Throughput : %.0f req/s", rps)
	t.Logf("  p50 Latency: %v", p50)
	t.Logf("  p95 Latency: %v", p95)
	t.Logf("  p99 Latency: %v", p99)

	if p95 > 5*time.Millisecond {
		t.Fatalf("p95 latency exceeded 5ms: %v", p95)
	}
}
