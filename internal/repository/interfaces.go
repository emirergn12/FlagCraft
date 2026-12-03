package repository

import (
	"context"
	"flagcraft/internal/domain"
	"time"
)

// FlagRepository handles persistence for feature flags and rules
type FlagRepository interface {
	GetByKey(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error)
	List(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error)
	ListAll(ctx context.Context) ([]*domain.Flag, error)
	Create(ctx context.Context, flag *domain.Flag) error
	Update(ctx context.Context, flag *domain.Flag) error
	Delete(ctx context.Context, tenantID, envID, key string) error
}

// AuditRepository handles audit log records
type AuditRepository interface {
	Create(ctx context.Context, log *domain.AuditLog) error
	ListByFlag(ctx context.Context, tenantID, flagKey string, limit int) ([]*domain.AuditLog, error)
}

// CacheStore defines the fast in-memory / Redis cache layer for sub-millisecond lookups
type CacheStore interface {
	GetFlag(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error)
	SetFlag(ctx context.Context, tenantID, envID string, flag *domain.Flag, ttl time.Duration) error
	DeleteFlag(ctx context.Context, tenantID, envID, key string) error
	GetAllFlags(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error)
	SetAllFlags(ctx context.Context, tenantID, envID string, flags []*domain.Flag, ttl time.Duration) error
	Invalidate(ctx context.Context, tenantID, envID string) error
}

// PubSubBroker defines the publish/subscribe messaging interface (Redis or in-memory)
type PubSubBroker interface {
	Publish(ctx context.Context, channel string, message any) error
	Subscribe(ctx context.Context, channels ...string) (<-chan []byte, func(), error)
}

