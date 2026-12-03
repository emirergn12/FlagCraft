package http

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// SecurityOptions configures HTTP security middleware (auth, rate limit, CORS, body limit)
type SecurityOptions struct {
	APIKeys            []string
	CORSAllowedOrigins []string
	RateLimitRPS       int
	RateLimitBurst     int
	MaxBodyBytes       int64
}

// WrapWithSecurity wraps an http.Handler with security headers, CORS, body size limits,
// IP token-bucket rate limiting, and constant-time API key authentication.
func WrapWithSecurity(next http.Handler, opts SecurityOptions) http.Handler {
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = 1 << 20 // 1 MB default
	}

	var limiter *ipRateLimiter
	if opts.RateLimitRPS > 0 {
		burst := opts.RateLimitBurst
		if burst < opts.RateLimitRPS {
			burst = opts.RateLimitRPS
		}
		limiter = newIPRateLimiter(float64(opts.RateLimitRPS), float64(burst))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Standard security response headers
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.URL.Path != "/api/v1/stream" {
			w.Header().Set("Cache-Control", "no-store")
		}

		// 2. Strict CORS allowlist (never blindly reflects arbitrary origins)
		origin := r.Header.Get("Origin")
		if origin != "" && isOriginAllowed(origin, opts.CORSAllowedOrigins) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-API-Key, Authorization, X-Tenant-ID, X-Environment-ID")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// 3. Per-IP Rate Limiting (exempt /health)
		if limiter != nil && r.URL.Path != "/health" {
			ip := extractClientIP(r)
			if !limiter.allow(ip) {
				w.Header().Set("Retry-After", "1")
				writeError(w, http.StatusTooManyRequests, "Rate limit exceeded")
				return
			}
		}

		// 4. Constant-time API Key Authentication (when API_KEYS is configured)
		// /health is public; /api/v1/webhooks/anomalies uses its own HMAC-SHA256 verification.
		if len(opts.APIKeys) > 0 && r.URL.Path != "/health" && r.URL.Path != "/api/v1/webhooks/anomalies" {
			provided := extractAPIKey(r)
			if !matchesAnyKey(provided, opts.APIKeys) {
				writeError(w, http.StatusUnauthorized, "Unauthorized: invalid or missing API key")
				return
			}
		}

		// 5. Enforce request body size limit to prevent memory exhaustion DoS
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, opts.MaxBodyBytes)
		}

		next.ServeHTTP(w, r)
	})
}

func extractAPIKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("X-API-Key")); k != "" {
		return k
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func matchesAnyKey(provided string, allowed []string) bool {
	if provided == "" {
		return false
	}
	pBytes := []byte(provided)
	matched := false
	for _, candidate := range allowed {
		if subtle.ConstantTimeCompare(pBytes, []byte(candidate)) == 1 {
			matched = true
		}
	}
	return matched
}

func isOriginAllowed(origin string, allowlist []string) bool {
	for _, allowed := range allowlist {
		if allowed == "*" || strings.EqualFold(allowed, origin) {
			return true
		}
	}
	return false
}

func extractClientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
}

type ipRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rate    float64
	burst   float64
}

func newIPRateLimiter(rps, burst float64) *ipRateLimiter {
	return &ipRateLimiter{
		buckets: make(map[string]*tokenBucket),
		rate:    rps,
		burst:   burst,
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	// Prevent unbounded map growth under IP spoofing floods
	if len(l.buckets) > 10000 {
		for k, b := range l.buckets {
			if now.Sub(b.lastRefill) > 2*time.Minute {
				delete(l.buckets, k)
			}
		}
	}

	b, exists := l.buckets[ip]
	if !exists {
		l.buckets[ip] = &tokenBucket{tokens: l.burst - 1, lastRefill: now}
		return true
	}

	elapsed := now.Sub(b.lastRefill).Seconds()
	b.tokens += elapsed * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.lastRefill = now

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
