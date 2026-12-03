package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds the application configuration
type Config struct {
	Port                  string
	Environment           string
	DBHost                string
	DBPort                string
	DBUser                string
	DBPassword            string
	DBName                string
	DBSSLMode             string
	RedisAddr             string
	RedisPassword         string
	RedisDB               int
	CacheTTL              time.Duration
	SSEHeartbeat          time.Duration
	APIKeys               []string
	CORSAllowedOrigins    []string
	RateLimitRPS          int
	RateLimitBurst        int
	MaxSSEConnections     int
	WebhookSecret         string
	RequireWebhookSecret  bool
	DeadFlagStaleDays     int
	DeadFlagCheckInterval time.Duration
	GitHubToken           string
	GitHubOwner           string
	GitHubRepo            string
	GitHubBaseBranch      string
	GitHubAPIURL          string
}

// LoadConfig loads configuration from environment variables with fallback defaults
func LoadConfig() *Config {
	env := getEnv("ENV", "development")
	return &Config{
		Port:                  getEnv("PORT", "8080"),
		Environment:           env,
		DBHost:                getEnv("DB_HOST", "localhost"),
		DBPort:                getEnv("DB_PORT", "5432"),
		DBUser:                getEnv("DB_USER", "postgres"),
		DBPassword:            getEnv("DB_PASSWORD", "postgres"),
		DBName:                getEnv("DB_NAME", "flagcraft"),
		DBSSLMode:             getEnv("DB_SSLMODE", "disable"),
		RedisAddr:             getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:         getEnv("REDIS_PASSWORD", ""),
		RedisDB:               getEnvInt("REDIS_DB", 0),
		CacheTTL:              time.Duration(getEnvInt("CACHE_TTL_SECONDS", 300)) * time.Second,
		SSEHeartbeat:          time.Duration(getEnvInt("SSE_HEARTBEAT_SECONDS", 15)) * time.Second,
		APIKeys:               getEnvCSV("API_KEYS"),
		CORSAllowedOrigins:    getEnvCSV("CORS_ALLOWED_ORIGINS"),
		RateLimitRPS:          getEnvInt("RATE_LIMIT_RPS", 100),
		RateLimitBurst:        getEnvInt("RATE_LIMIT_BURST", 200),
		MaxSSEConnections:     getEnvInt("MAX_SSE_CONNECTIONS", 1000),
		WebhookSecret:         getEnv("WEBHOOK_SECRET", ""),
		RequireWebhookSecret:  getEnvBool("REQUIRE_WEBHOOK_SECRET", env == "production"),
		DeadFlagStaleDays:     getEnvInt("DEAD_FLAG_STALE_DAYS", 14),
		DeadFlagCheckInterval: time.Duration(getEnvInt("DEAD_FLAG_CHECK_INTERVAL_MINUTES", 60)) * time.Minute,
		GitHubToken:           getEnv("GITHUB_TOKEN", ""),
		GitHubOwner:           getEnv("GITHUB_OWNER", ""),
		GitHubRepo:            getEnv("GITHUB_REPO", ""),
		GitHubBaseBranch:      getEnv("GITHUB_BASE_BRANCH", "main"),
		GitHubAPIURL:          getEnv("GITHUB_API_URL", "https://api.github.com"),
	}
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	valStr := os.Getenv(key)
	if valStr == "" {
		return fallback
	}
	val, err := strconv.Atoi(valStr)
	if err != nil {
		return fallback
	}
	return val
}

func getEnvBool(key string, fallback bool) bool {
	valStr := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if valStr == "" {
		return fallback
	}
	return valStr == "true" || valStr == "1" || valStr == "yes"
}

func getEnvCSV(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

