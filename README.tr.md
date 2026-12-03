<div align="center">

# FlagCraft

**Gerçek Zamanlı Feature Flag Yönetimi, Nanosaniye Kural Motoru ve Otonom Yönetişim Platformu**

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![TypeScript SDK](https://img.shields.io/badge/SDK-TypeScript-3178C6?style=flat-square&logo=typescript&logoColor=white)](sdk/typescript/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-4169E1?style=flat-square&logo=postgresql&logoColor=white)](migrations/000001_init_schema.up.sql)
[![Redis](https://img.shields.io/badge/Redis-7%20Pub%2FSub-DC382D?style=flat-square&logo=redis&logoColor=white)](internal/repository/redis.go)
[![Docker](https://img.shields.io/badge/Docker-Scratch%200--CVE-2496ED?style=flat-square&logo=docker&logoColor=white)](deployments/Dockerfile)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg?style=flat-square)](#lisans)

[English](README.md) · **Türkçe**

</div>

---

## Genel Bakış

**FlagCraft**, Go ile geliştirilmiş, **offline-first** TypeScript SDK'sına sahip, çok kiracılı (multi-tenant) ve yüksek performanslı bir **Feature Flag & Dinamik Konfigürasyon Platformudur**. Hedefleme kurallarını ve deterministik MurmurHash3 yüzdesel dağıtımlarını **nanosaniyeler içinde** değerlendirir, **Redis Pub/Sub + Server-Sent Events (SSE)** ile bağlı tüm istemcilere anında yayar ve bir özelliğin güvenli yayından kod temizliğine kadar tüm yaşam döngüsünü otonom olarak yönetir.

### FlagCraft'ı Farklı Kılan 3 Ana Özellik (USPs)

1. **Otonom Auto-Rollback (Kendini İyileştiren Kill-Switch):**
   **Sentry**, **Prometheus Alertmanager** veya **özel izleme webhook**'larından (`POST /api/v1/webhooks/anomalies`) metrik sıçraması sinyali geldiğinde insan müdahalesi olmadan bayrağı anında **pasife (`%0`)** çeker, SSE üzerinden tüm SDK'lara `AUTO_ROLLBACK` olayı yayınlar ve `audit_logs` tablosuna `"Auto-rolled back due to metric spike"` kaydını yazar.
2. **Otomatik Dead-Flag Temizliği (GitHub Refactor PR):**
   Arka planda çalışan worker (`CleanupWorker`), `%100` rollout oranında kalmış ve yapılandırılabilir süre boyunca (varsayılan **14 gün**) değişmeyen bayrakları tespit eder. GitHub REST API üzerinden temizlik dalı açar, parantez-derinliği (brace-depth) tabanlı dönüştürücüyle ölü `if (isFeatureEnabled(...)) { ... } else { ... }` bloklarını temizler ve otomatik **Pull Request** oluşturur.
3. **GitOps & Config-as-Code:**
   Bayrak tanımları ve hedefleme kuralları [`flags.yaml`](flags.yaml) dosyasında bildirimsel olarak yönetilir ve [`.github/workflows/flagcraft-sync.yml`](.github/workflows/flagcraft-sync.yml) üzerinden kontrol düzlemine otomatik senkronize edilir.

---

## Sistem Mimarisi

```mermaid
flowchart LR
    subgraph Clients["Uygulamalar ve SDK'lar"]
        TS["TypeScript SDK (@flagcraft/sdk)\nLokal Cache + Murmur3 + SSE"]
        REST["REST / GitOps İstemcileri"]
    end

    subgraph ControlPlane["FlagCraft Kontrol Düzlemi (Go)"]
        SEC["Güvenlik Middleware\nAPI Key, Rate Limit, CORS, Body Limit"]
        API["HTTP & SSE Router\n(/api/v1/stream, /flags, /evaluate)"]
        EVAL["MurmurHash3 Motoru\n(Zero-Alloc, ~199 ns/op)"]
        SVC["FlagService & Audit Kayıtları"]
        HOOK["Anomaly Webhook Dinleyicisi\n(Sentry / Prometheus / Custom + HMAC)"]
        WORKER["Dead-Flag Cleanup Worker\n(14+ Gün %100 Tarayıcı)"]
    end

    subgraph Infra["Altyapı ve Harici Servisler"]
        REDIS[("Redis 7\nCache-Aside + Pub/Sub")]
        PG[("PostgreSQL 16\nMulti-Tenant Şema + Audit Logs")]
        GH["GitHub REST API\n(Branch + Refactor + PR)"]
    end

    TS -- "SSE /api/v1/stream" --> SEC
    REST -- "HTTPS REST API" --> SEC
    SEC --> API
    API --> SVC
    SVC --> EVAL
    SVC <-- "Hızlı Cache ve Olaylar" --> REDIS
    SVC <-- "Kalıcı Veri" --> PG
    REDIS -- "Canlı Yayın" --> API
    HOOK -- "Metrik Sıçraması -> %0 Rollback" --> SVC
    WORKER -- "Periyodik Tarama" --> PG
    WORKER -- "Otomatik Temizlik PR'ı" --> GH
```

---

## Proje Klasör Yapısı

```text
flagcraft/
├── cmd/server/                    # Ana giriş noktası (HTTP/SSE sunucusu, -healthcheck, arka plan worker)
├── internal/
│   ├── config/                    # Ortam değişkeni tabanlı konfigürasyon
│   ├── domain/                    # Multi-tenant varlıklar (Tenant, Environment, Flag, Rule, AuditLog, Events)
│   ├── evaluator/                 # Saf Go 32-bit MurmurHash3 ve deterministik kural değerlendirme motoru
│   ├── repository/                # PostgreSQL, Redis (Cache + Pub/Sub) ve In-Memory fallback katmanı
│   ├── service/                   # FlagService, Dead-Flag CleanupWorker, kod dönüştürücü, GitHub REST istemcisi
│   ├── transport/
│   │   ├── http/                  # REST handler'ları, güvenlik middleware'leri ve throughput benchmark'ları
│   │   └── sse/                   # Tenant/Environment izoleli SSE Hub ve periyodik kalp atışı
│   └── webhook/                   # Sentry, Prometheus Alertmanager ve Custom anomali dinleyicisi
├── sdk/typescript/                # Sıfır runtime bağımlılıklı, offline-first TypeScript SDK (@flagcraft/sdk)
├── migrations/                    # PostgreSQL multi-tenant şema ve başlangıç seed kayıtları
├── deployments/                   # 0-CVE scratch Dockerfile ve Docker Compose yığını
├── benchmarks/                    # k6 yük testi senaryosu
├── docs/                          # OpenAPI 3.0.3 spesifikasyonu (openapi.yaml) ve SaaS yol haritası
├── flags.yaml                     # Örnek GitOps konfigürasyonu
└── .github/workflows/             # GitHub Actions GitOps senkronizasyon akışı
```

---

## Hızlı Başlangıç

### Seçenek 1: Docker Compose (Önerilen — PostgreSQL 16 + Redis 7 + API)

```bash
docker compose -f deployments/docker-compose.yml up --build
```

Sağlık kontrolü:

```bash
curl http://localhost:8080/health
```

### Seçenek 2: Yerel Geliştirme (Kurulumsuz In-Memory Modu)

Yerel makinede PostgreSQL veya Redis çalışmıyorsa FlagCraft otomatik olarak thread-safe bellek içi depolama ve Pub/Sub moduna geçer:

```bash
# Go sunucusunu başlat
go run -mod=vendor ./cmd/server

# Tüm Go birim, entegrasyon ve güvenlik testlerini çalıştır
go test -v -count=1 -mod=vendor ./...

# TypeScript SDK derleme ve testleri
cd sdk/typescript
npm install
npm test
```

---

## TypeScript SDK Kullanımı (`@flagcraft/sdk`)

SDK **offline-first** mimariyle çalışır: Go tarafındaki `Murmur3_32` algoritmasının bit düzeyinde aynı TypeScript uyarlaması ile bayrakları ağ isteği atmadan mikro saniyeler içinde değerlendirir, `/api/v1/stream` SSE bağlantısını exponential backoff ile canlı tutar ve sunucu erişilemez olduğunda bootstrap/varsayılan değerlerle kesintisiz çalışır.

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

// Ağ gecikmesi olmadan bellek içi değerlendirme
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

## API & Yönetişim Örnekleri

Tam OpenAPI 3.0.3 dokümanı [`docs/openapi.yaml`](docs/openapi.yaml) dosyasındadır.

### Hedefli Bayrak Oluşturma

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

### Otonom Auto-Rollback Tetikleme (Webhook)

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

Kalıcı denetim kaydını (Audit Log) sorgulama:

```bash
curl "http://localhost:8080/api/v1/flags/new-checkout-v2/audit?tenant_id=default-tenant"
```

---

## Güvenlik ve Sertleştirme

FlagCraft üretim ortamı için katmanlı güvenlik önlemleriyle gelir:

* **Timing-Attack Korumalı API Key Doğrulaması:** `X-API-Key` / `Authorization: Bearer` başlıkları `crypto/subtle.ConstantTimeCompare` ile doğrulanır (`API_KEYS`).
* **Fail-Closed Webhook Koruması:** HMAC-SHA256 imza doğrulaması (`WEBHOOK_SECRET`, üretimde varsayılan `REQUIRE_WEBHOOK_SECRET=true`).
* **DoS & Slowloris Koruması:** IP bazlı Token Bucket rate limiting (`RATE_LIMIT_RPS`, `RATE_LIMIT_BURST`), `MAX_SSE_CONNECTIONS` limiti, `1 MB` istek gövdesi sınırı (`http.MaxBytesReader`) ve `ReadHeaderTimeout: 5s`.
* **Sıkı CORS & Güvenlik Başlıkları:** Yapılandırılabilir `CORS_ALLOWED_ORIGINS` beyaz listesi, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` ve maskelenmiş `500` hata yanıtları.
* **Path Traversal Koruması:** GitHub temizlik istemcisinde `..` segmentleri engellenir ve yol bileşenleri güvenli kaçış (escape) işleminden geçer.
* **Sertleştirilmiş Konteyner İmajı:** `cgr.dev/chainguard/go:latest` ile derlenen ve **0 işletim sistemi paketi** içeren non-root (`UID 65532`) `FROM scratch` çalışma imajı.

---

## Performans & Benchmark Metrikleri

Ölçüm ortamı: `AMD Ryzen 7 6800H (16 logical cores)`, Go 1.26 (`-mod=vendor`):

| Benchmark / Test | Hız / Gecikme | Bellek Tahsisi |
| :--- | :--- | :--- |
| `BenchmarkMurmur3_32-16` | **13.76 ns/op** | `0 B/op`, `0 allocs/op` |
| `BenchmarkEvaluator-16` | **198.9 ns/op** (`0.0002 ms`) | `120 B/op`, `5 allocs/op` |
| `BenchmarkHTTPEvaluateHandler-16` | **4,587 ns/op** (`4.59 µs`) | `8,152 B/op`, `42 allocs/op` |
| `TestHTTPThroughputAndLatencyReport` (16 goroutine, 24 bin istek) | **237,873 req/s** | **p95:** `534.2 µs` · **p99:** `1.056 ms` |

Canlı Docker sunucusuna **k6** ile yük testi çalıştırmak için:

```bash
k6 run benchmarks/k6-load-test.js
```

---

## Ortam Değişkenleri Referansı

| Değişken | Varsayılan | Açıklama |
| :--- | :--- | :--- |
| `PORT` | `8080` | HTTP/SSE dinleme portu |
| `ENV` | `development` | Çalışma ortamı (`development` / `production`) |
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME` | `localhost`, `5432`, `postgres`, ... | PostgreSQL bağlantı ayarları |
| `REDIS_ADDR`, `REDIS_PASSWORD` | `localhost:6379`, `""` | Redis önbellek ve Pub/Sub sunucusu |
| `API_KEYS` | `""` | `/api/v1/*` rotalarını koruyan virgülle ayrılmış API anahtarları |
| `CORS_ALLOWED_ORIGINS` | `""` | İzin verilen CORS origin listesi |
| `RATE_LIMIT_RPS` / `RATE_LIMIT_BURST` | `100` / `200` | IP bazlı token-bucket hız sınırı |
| `MAX_SSE_CONNECTIONS` | `1000` | Maksimum eşzamanlı SSE bağlantısı |
| `WEBHOOK_SECRET` / `REQUIRE_WEBHOOK_SECRET` | `""` / prod'da `true` | Anomali webhook'ları için HMAC-SHA256 anahtarı ve zorunluluk bayrağı |
| `DEAD_FLAG_STALE_DAYS` / `DEAD_FLAG_CHECK_INTERVAL_MINUTES` | `14` / `60` | Ölü bayrak tespit eşiği (gün) ve tarama aralığı (dk) |
| `GITHUB_TOKEN`, `GITHUB_OWNER`, `GITHUB_REPO`, `GITHUB_BASE_BRANCH` | `""`, `main` | Otomatik temizlik PR'ı için GitHub REST API bilgileri |

---

## Yol Haritası

Tam SaaS dönüşüm planı (Admin Dashboard, Multi-Tenant RBAC, Metering & Billing, OpenTelemetry/Prometheus metrikleri ve Go/Python SDK'ları) için [`docs/SAAS_ROADMAP.md`](docs/SAAS_ROADMAP.md) dosyasına bakabilirsiniz.

## Lisans

MIT
