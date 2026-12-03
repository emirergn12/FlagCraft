<div align="center">

# FlagCraft

**Real-Time Feature Management, Nanosecond Rule Evaluation & Autonomous Governance Engine**

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![TypeScript SDK](https://img.shields.io/badge/SDK-TypeScript-3178C6?style=flat-square&logo=typescript&logoColor=white)](sdk/typescript/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?style=flat-square&logo=postgresql&logoColor=white)](migrations/000001_init_schema.up.sql)
[![Redis](https://img.shields.io/badge/Redis-7%20Pub%2FSub-DC382D?style=flat-square&logo=redis&logoColor=white)](internal/repository/redis.go)
[![Docker](https://img.shields.io/badge/Docker-Scratch%200--CVE-2496ED?style=flat-square&logo=docker&logoColor=white)](deployments/Dockerfile)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg?style=flat-square)](#license)

**English** · [Türkçe](README.tr.md)

</div>

---

## Overview

**FlagCraft** is a high-performance, multi-tenant **Feature Flagging & Dynamic Configuration Platform** written in Go with an offline-first TypeScript SDK. It evaluates targeting rules and deterministic MurmurHash3 percentage rollouts in **nanoseconds**, streams updates to connected clients in real time via **Redis Pub/Sub + Server-Sent Events (SSE)**, and automates the entire feature lifecycle from safe rollout to code cleanup.

### What Sets FlagCraft Apart (3 Core USPs)

1. **Autonomous Auto-Rollback (Self-Healing Kill Switch):**
   Listens for metric-spike alerts from **Sentry**, **Prometheus Alertmanager**, or **Custom Webhooks** (`POST /api/v1/webhooks/anomalies`). When an anomaly fires, FlagCraft immediately disables the flag (`0%` rollout) without human intervention, broadcasts `AUTO_ROLLBACK` over SSE to all SDKs, and records `"Auto-rolled back due to metric spike"` in `audit_logs`.
2. **Automated Dead-Flag Cleanup (GitHub Refactoring PRs):**
   A background worker (`CleanupWorker`) scans for flags stuck at `100%` rollout and untouched for `>= 14 days` (configurable). It opens a cleanup branch via GitHub REST API, strips dead `if (isFeatureEnabled(...)) { ... } else { ... }` guards using a brace-depth AST-safe refactorer, commits the cleaned code, and opens an automated Pull Request.
3. **GitOps & Config-as-Code:**
   Manage flags and targeting rules declaratively in [`flags.yaml`](flags.yaml) and synchronize changes automatically to the control plane via [`.github/workflows/flagcraft-sync.yml`](.github/workflows/flagcraft-sync.yml).

---

## System Architecture

```mermaid
flowchart LR
    subgraph Clients["Applications & SDKs"]
        TS["TypeScript SDK (@flagcraft/sdk)\nLocal Cache + Murmur3 + SSE"]
        REST["REST / GitOps Clients"]
    end

    subgraph ControlPlane["FlagCraft Control Plane (Go)"]
        SEC["Security Middleware\nAPI Key, Rate Limit, CORS, Body Limit"]
        API["HTTP & SSE Router\n(/api/v1/stream, /flags, /evaluate)"]
        EVAL["MurmurHash3 Evaluator\n(Zero-Alloc, ~199 ns/op)"]
        SVC["FlagService & Audit Trail"]
        HOOK["Anomaly Webhook Handler\n(Sentry / Prometheus / Custom + HMAC)"]
        WORKER["Dead-Flag Cleanup Worker\n(14+ Day 100% Scanner)"]
    end

    subgraph Infra["Infrastructure & External"]
        REDIS[("Redis 7\nCache-Aside + Pub/Sub")]
        PG[("PostgreSQL 16\nMulti-Tenant Schema + Audit Logs")]
        GH["GitHub REST API\n(Branch + Refactor + PR)"]
    end

    TS -- "SSE /api/v1/stream" --> SEC
    REST -- "HTTPS REST API" --> SEC
    SEC --> API
    API --> SVC
    SVC --> EVAL
    SVC <-- "Fast Cache & Events" --> REDIS
    SVC <-- "Persistent State" --> PG
    REDIS -- "Live Broadcast" --> API
    HOOK -- "Metric Spike -> 0% Rollback" --> SVC
    WORKER -- "Periodic Scan" --> PG
    WORKER -- "Automated Cleanup PR" --> GH
```

---

## Project Structure

```text
flagcraft/
├── cmd/server/                    # Main entrypoint (HTTP/SSE server, -healthcheck, background workers)
├── internal/
│   ├── config/                    # Environment-based configuration loader
│   ├── domain/                    # Multi-tenant entities (Tenant, Environment, Flag, Rule, AuditLog, Events)
│   ├── evaluator/                 # Pure-Go 32-bit MurmurHash3 & deterministic rule evaluation engine
│   ├── repository/                # PostgreSQL, Redis (Cache + Pub/Sub), and In-Memory fallback stores
│   ├── service/                   # FlagService, Dead-Flag CleanupWorker, code refactorer, GitHub REST client
│   ├── transport/
│   │   ├── http/                  # REST handlers, security middleware, and throughput benchmarks
│   │   └── sse/                   # Tenant/Environment isolated SSE Hub with periodic heartbeats
│   └── webhook/                   # Sentry, Prometheus Alertmanager, and Custom anomaly listener
├── sdk/typescript/                # Zero-runtime-dependency, offline-first TypeScript SDK (@flagcraft/sdk)
├── migrations/                    # PostgreSQL multi-tenant schema & default seed data
├── deployments/                   # Hardened 0-CVE scratch Dockerfile & Docker Compose stack
├── benchmarks/                    # k6 load-testing scenario
├── docs/                          # OpenAPI 3.0.3 spec (openapi.yaml) & SaaS roadmap (SAAS_ROADMAP.md)
├── flags.yaml                     # Declarative GitOps configuration example
└── .github/workflows/             # GitHub Actions GitOps sync pipeline
```

---

## Quick Start

### Option 1: Docker Compose (Recommended — PostgreSQL 16 + Redis 7 + API)

```bash
docker compose -f deployments/docker-compose.yml up --build
```

Verify the service is live:

```bash
curl http://localhost:8080/health
```

### Option 2: Local Development (Zero-Dependency In-Memory Fallback)

If PostgreSQL or Redis are not running locally, FlagCraft automatically falls back to its thread-safe in-memory store and Pub/Sub broker:

```bash
# Run Go backend
go run -mod=vendor ./cmd/server

# Run all Go unit, integration, and security tests
go test -v -count=1 -mod=vendor ./...

# Build & test TypeScript SDK
cd sdk/typescript
npm install
npm test
```

---

## TypeScript SDK (`@flagcraft/sdk`)

The SDK follows an **offline-first** architecture: it evaluates flags locally in microseconds using a bit-identical TypeScript port of Go's `Murmur3_32` hashing algorithm, syncs live updates over `/api/v1/stream` with exponential backoff reconnect, and gracefully serves bootstrapped/default values if the control plane is unreachable.

```typescript
import { FlagCraftClient } from "@flagcraft/sdk";

const client = new FlagCraftClient({
  baseUrl: "http://localhost:8080",
  tenantId: "default-tenant",
  environmentId: "production",
  apiKey: process.env.FLAGCRAFT_API_KEY,
  bootstrapFlags: [
    {
      key: "new-checkout-v2",
      type: "BOOLEAN",
      enabled: true,
      rollout_percentage: 25,
      rollout_attribute: "userId",
      default_value: false,
    },
  ],
  defaultValues: { "new-checkout-v2": false },
});

client.onFlagChange((event) => {
  console.log(`[FlagCraft] ${event.type} -> ${event.flag_key}`);
});

await client.init();

// Zero-network microsecond evaluation
if (
  client.isFeatureEnabled("new-checkout-v2", {
    userId: "user-1029",
    country: "TR",
    role: "vip",
  })
) {
  renderCheckoutV2();
}
```

---

## API & Governance Examples

Full OpenAPI 3.0.3 specification is available in [`docs/openapi.yaml`](docs/openapi.yaml).

### Create a Targeted Flag

```bash
curl -X POST "http://localhost:8080/api/v1/flags?tenant_id=default-tenant&env=production" \
  -H "Content-Type: application/json" \
  -H "X-API-Key: $API_KEY" \
  -d '{
    "key": "new-checkout-v2",
    "name": "New Checkout V2",
    "type": "BOOLEAN",
    "enabled": true,
    "rollout_percentage": 25,
    "default_value": false
  }'
```

### Trigger Autonomous Auto-Rollback (Webhook)

```bash
curl -X POST "http://localhost:8080/api/v1/webhooks/anomalies" \
  -H "Content-Type: application/json" \
  -H "X-FlagCraft-Signature: sha256=<hmac-hex>" \
  -d '{
    "flag_key": "new-checkout-v2",
    "tenant_id": "default-tenant",
    "environment_id": "production",
    "metric": "http_500_rate",
    "value": 12.5,
    "threshold": 1.0
  }'
```

Inspect the persisted audit trail:

```bash
curl "http://localhost:8080/api/v1/flags/new-checkout-v2/audit?tenant_id=default-tenant"
```

---

## Security & Hardening

FlagCraft ships with defense-in-depth security controls out of the box:

* **Constant-Time API Key Auth:** `X-API-Key` / `Authorization: Bearer` verified via `crypto/subtle.ConstantTimeCompare` (`API_KEYS`).
* **Fail-Closed Webhook Verification:** HMAC-SHA256 signature verification (`WEBHOOK_SECRET`, `REQUIRE_WEBHOOK_SECRET=true` in production).
* **DoS & Slowloris Protection:** Per-IP token-bucket rate limiting (`RATE_LIMIT_RPS`, `RATE_LIMIT_BURST`), `MAX_SSE_CONNECTIONS` cap, `1 MB` request body limit (`http.MaxBytesReader`), and `ReadHeaderTimeout: 5s`.
* **Strict CORS & Security Headers:** Configurable `CORS_ALLOWED_ORIGINS` allowlist, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, and sanitized `500` error responses.
* **Path Traversal Protection:** Repository paths in the GitHub cleanup client reject `..` segments and escape path components.
* **Hardened Container Image:** Multi-stage build using `cgr.dev/chainguard/go:latest` and a `FROM scratch` non-root (`UID 65532`) runtime image with **0 OS packages**.

---

## Benchmarks & Performance

Measured on `AMD Ryzen 7 6800H (16 logical cores)`, Go 1.26 (`-mod=vendor`):

| Benchmark / Test | Throughput / Latency | Allocations |
| :--- | :--- | :--- |
| `BenchmarkMurmur3_32-16` | **13.76 ns/op** | `0 B/op`, `0 allocs/op` |
| `BenchmarkEvaluator-16` | **198.9 ns/op** (`0.0002 ms`) | `120 B/op`, `5 allocs/op` |
| `BenchmarkHTTPEvaluateHandler-16` | **4,587 ns/op** (`4.59 µs`) | `8,152 B/op`, `42 allocs/op` |
| `TestHTTPThroughputAndLatencyReport` (16 goroutines, 24k reqs) | **237,873 req/s** | **p95:** `534.2 µs` · **p99:** `1.056 ms` |

Run load tests against a live Docker instance with **k6**:

```bash
k6 run benchmarks/k6-load-test.js
```

---

## Configuration Reference

| Variable | Default | Description |
| :--- | :--- | :--- |
| `PORT` | `8080` | HTTP/SSE listen port |
| `ENV` | `development` | Runtime environment (`development` / `production`) |
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME` | `localhost`, `5432`, `postgres`, ... | PostgreSQL connection settings |
| `REDIS_ADDR`, `REDIS_PASSWORD` | `localhost:6379`, `""` | Redis cache & Pub/Sub broker |
| `API_KEYS` | `""` | Comma-separated API keys protecting `/api/v1/*` |
| `CORS_ALLOWED_ORIGINS` | `""` | Comma-separated allowed CORS origins |
| `RATE_LIMIT_RPS` / `RATE_LIMIT_BURST` | `100` / `200` | Per-IP token-bucket rate limit |
| `MAX_SSE_CONNECTIONS` | `1000` | Maximum concurrent SSE streams |
| `WEBHOOK_SECRET` / `REQUIRE_WEBHOOK_SECRET` | `""` / `true` in prod | HMAC-SHA256 key & fail-closed toggle for anomaly webhooks |
| `DEAD_FLAG_STALE_DAYS` / `DEAD_FLAG_CHECK_INTERVAL_MINUTES` | `14` / `60` | Dead-flag detection threshold & scan interval |
| `GITHUB_TOKEN`, `GITHUB_OWNER`, `GITHUB_REPO`, `GITHUB_BASE_BRANCH` | `""`, `main` | GitHub REST API credentials for automated cleanup PRs |

---

## Roadmap

See [`docs/SAAS_ROADMAP.md`](docs/SAAS_ROADMAP.md) for upcoming SaaS milestones (Admin Dashboard, Multi-Tenant RBAC, Usage Metering & Billing, OpenTelemetry/Prometheus metrics, and Go/Python SDKs).

## License

MIT
