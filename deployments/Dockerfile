# Stage 1: Build static Go binary using Chainguard's zero-CVE Go image
FROM cgr.dev/chainguard/go:latest AS builder

WORKDIR /src

COPY --chown=nonroot:nonroot go.mod go.sum ./
COPY --chown=nonroot:nonroot vendor ./vendor
COPY --chown=nonroot:nonroot cmd ./cmd
COPY --chown=nonroot:nonroot internal ./internal

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOCACHE=/tmp/.gocache \
    go build -mod=vendor -ldflags="-s -w" -o /tmp/flagcraft-server ./cmd/server

# Stage 2: Empty scratch runtime image (0 OS packages, 0 CVEs)
FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /tmp/flagcraft-server /app/flagcraft-server
COPY migrations /app/migrations

WORKDIR /app
USER 65532:65532

EXPOSE 8080

HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
  CMD ["/app/flagcraft-server", "-healthcheck"]

ENTRYPOINT ["/app/flagcraft-server"]
