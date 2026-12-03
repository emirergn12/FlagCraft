package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"flagcraft/internal/config"
	"flagcraft/internal/repository"
	"flagcraft/internal/service"
	transporthttp "flagcraft/internal/transport/http"
	"flagcraft/internal/transport/sse"
	"flagcraft/internal/webhook"
	_ "github.com/lib/pq"
)

func main() {
	healthcheckMode := flag.Bool("healthcheck", false, "Run container healthcheck against /health and exit")
	flag.Parse()

	cfg := config.LoadConfig()
	if *healthcheckMode {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://127.0.0.1:" + cfg.Port + "/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		_ = resp.Body.Close()
		os.Exit(0)
	}

	log.Printf("[FlagCraft] Initializing server in %s mode...", cfg.Environment)

	// 1. Initialize Flag & Audit Repositories (PostgreSQL with In-Memory fallback)
	var flagRepo repository.FlagRepository
	var auditRepo repository.AuditRepository

	dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		cfg.DBHost, cfg.DBPort, cfg.DBUser, cfg.DBPassword, cfg.DBName, cfg.DBSSLMode)
	db, err := sql.Open("postgres", dsn)
	if err == nil && db.Ping() == nil {
		log.Printf("[FlagCraft] Connected to PostgreSQL at %s:%s", cfg.DBHost, cfg.DBPort)
		flagRepo = repository.NewPostgresFlagRepo(db)
		auditRepo = repository.NewPostgresAuditRepo(db)
	} else {
		log.Printf("[FlagCraft] Notice: PostgreSQL unavailable (%v). Using high-performance in-memory repository.", err)
		flagRepo = repository.NewMemoryFlagRepo()
		auditRepo = repository.NewMemoryAuditRepo()
	}

	// 2. Initialize Cache & Pub/Sub (Redis with In-Memory fallback)
	var cacheStore repository.CacheStore
	var pubSubBroker repository.PubSubBroker

	redisStore := repository.NewRedisStore(cfg.RedisAddr, cfg.RedisPassword, cfg.RedisDB)
	ctxPing, cancelPing := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelPing()

	if err := redisStore.Ping(ctxPing); err == nil {
		log.Printf("[FlagCraft] Connected to Redis at %s", cfg.RedisAddr)
		cacheStore = redisStore
		pubSubBroker = redisStore
	} else {
		log.Printf("[FlagCraft] Notice: Redis unavailable (%v). Using high-performance in-memory Cache & Pub/Sub.", err)
		memCachePubSub := repository.NewMemoryCachePubSub()
		cacheStore = memCachePubSub
		pubSubBroker = memCachePubSub
	}

	// 3. Initialize FlagService, SSE Hub, AnomalyHandler, and Dead-Flag CleanupWorker
	flagService := service.NewFlagService(flagRepo, auditRepo, cacheStore, pubSubBroker, cfg.CacheTTL)
	sseHub := sse.NewHub(pubSubBroker, cfg.SSEHeartbeat)

	hubCtx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()
	go sseHub.Start(hubCtx)

	var ghClient service.GitHubClient
	if cfg.GitHubToken != "" && cfg.GitHubOwner != "" && cfg.GitHubRepo != "" {
		ghClient = service.NewRESTGitHubClient(cfg.GitHubAPIURL, cfg.GitHubToken)
		log.Printf("[FlagCraft] GitHub Dead-Flag PR integration enabled for %s/%s", cfg.GitHubOwner, cfg.GitHubRepo)
	}

	cleanupWorker := service.NewCleanupWorker(
		flagRepo,
		auditRepo,
		cacheStore,
		pubSubBroker,
		ghClient,
		service.CleanupConfig{
			StaleThreshold: time.Duration(cfg.DeadFlagStaleDays) * 24 * time.Hour,
			CheckInterval:  cfg.DeadFlagCheckInterval,
			GitHubOwner:    cfg.GitHubOwner,
			GitHubRepo:     cfg.GitHubRepo,
			BaseBranch:     cfg.GitHubBaseBranch,
		},
		cfg.CacheTTL,
	)
	go cleanupWorker.Start(hubCtx)

	anomalyHandler := webhook.NewAnomalyHandler(flagService, cfg.WebhookSecret).
		WithRequireSignature(cfg.RequireWebhookSecret)

	if cfg.Environment == "production" {
		if len(cfg.APIKeys) == 0 {
			log.Println("[FlagCraft][SECURITY WARNING] Running in production without API_KEYS configured! Set API_KEYS to protect management endpoints.")
		}
		if cfg.WebhookSecret == "" {
			log.Println("[FlagCraft][SECURITY WARNING] WEBHOOK_SECRET is empty; anomaly webhook will reject unsigned requests when REQUIRE_WEBHOOK_SECRET=true.")
		}
	}

	// 4. Register HTTP & SSE Routes with Security Middleware
	mux := http.NewServeMux()
	handler := transporthttp.NewHandler(flagService, sseHub).
		WithAnomalyHandler(anomalyHandler).
		WithCleanupWorker(cleanupWorker).
		WithMaxSSEConnections(cfg.MaxSSEConnections)
	handler.RegisterRoutes(mux)

	securedHandler := transporthttp.WrapWithSecurity(mux, transporthttp.SecurityOptions{
		APIKeys:            cfg.APIKeys,
		CORSAllowedOrigins: cfg.CORSAllowedOrigins,
		RateLimitRPS:       cfg.RateLimitRPS,
		RateLimitBurst:     cfg.RateLimitBurst,
		MaxBodyBytes:       1 << 20, // 1MB request body limit
	})

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           securedHandler,
		ReadHeaderTimeout: 5 * time.Second, // Slowloris protection
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      0, // 0 for streaming SSE connections
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1MB header limit
	}

	// 5. Graceful Shutdown listener
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)

	go func() {
		log.Printf("[FlagCraft] HTTP & SSE server listening on :%s", cfg.Port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[FlagCraft] Server failed: %v", err)
		}
	}()

	<-shutdown
	log.Println("[FlagCraft] Shutting down gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("[FlagCraft] Forced shutdown: %v", err)
	}

	sseHub.Stop()
	log.Println("[FlagCraft] Server stopped.")
}

