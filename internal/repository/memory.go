package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"flagcraft/internal/domain"
)

var (
	ErrFlagNotFound = errors.New("flag not found")
	ErrFlagExists   = errors.New("flag already exists")
)

// MemoryFlagRepo is a thread-safe in-memory flag repository
type MemoryFlagRepo struct {
	mu    sync.RWMutex
	flags map[string]*domain.Flag // key: tenantID:envID:key
}

func NewMemoryFlagRepo() *MemoryFlagRepo {
	return &MemoryFlagRepo{
		flags: make(map[string]*domain.Flag),
	}
}

func makeKey(tenantID, envID, key string) string {
	return fmt.Sprintf("%s:%s:%s", tenantID, envID, key)
}

func (r *MemoryFlagRepo) GetByKey(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	flag, exists := r.flags[makeKey(tenantID, envID, key)]
	if !exists {
		return nil, ErrFlagNotFound
	}
	// Return a deep copy
	copied := *flag
	return &copied, nil
}

func (r *MemoryFlagRepo) List(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	prefix := fmt.Sprintf("%s:%s:", tenantID, envID)
	var list []*domain.Flag
	for k, v := range r.flags {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			copied := *v
			list = append(list, &copied)
		}
	}
	return list, nil
}

func (r *MemoryFlagRepo) ListAll(ctx context.Context) ([]*domain.Flag, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	list := make([]*domain.Flag, 0, len(r.flags))
	for _, v := range r.flags {
		copied := *v
		list = append(list, &copied)
	}
	return list, nil
}

func (r *MemoryFlagRepo) Create(ctx context.Context, flag *domain.Flag) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	k := makeKey(flag.TenantID, flag.EnvironmentID, flag.Key)
	if _, exists := r.flags[k]; exists {
		return ErrFlagExists
	}
	copied := *flag
	now := time.Now()
	if copied.CreatedAt.IsZero() {
		copied.CreatedAt = now
	}
	if copied.UpdatedAt.IsZero() {
		copied.UpdatedAt = now
	}
	r.flags[k] = &copied
	return nil
}

func (r *MemoryFlagRepo) Update(ctx context.Context, flag *domain.Flag) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	k := makeKey(flag.TenantID, flag.EnvironmentID, flag.Key)
	if _, exists := r.flags[k]; !exists {
		return ErrFlagNotFound
	}
	copied := *flag
	copied.UpdatedAt = time.Now()
	r.flags[k] = &copied
	return nil
}

func (r *MemoryFlagRepo) Delete(ctx context.Context, tenantID, envID, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	k := makeKey(tenantID, envID, key)
	if _, exists := r.flags[k]; !exists {
		return ErrFlagNotFound
	}
	delete(r.flags, k)
	return nil
}

// MemoryAuditRepo is a thread-safe in-memory audit log repository
type MemoryAuditRepo struct {
	mu   sync.RWMutex
	logs []*domain.AuditLog
}

func NewMemoryAuditRepo() *MemoryAuditRepo {
	return &MemoryAuditRepo{
		logs: make([]*domain.AuditLog, 0),
	}
}

func (r *MemoryAuditRepo) Create(ctx context.Context, log *domain.AuditLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	copied := *log
	if copied.CreatedAt.IsZero() {
		copied.CreatedAt = time.Now()
	}
	r.logs = append(r.logs, &copied)
	return nil
}

func (r *MemoryAuditRepo) ListByFlag(ctx context.Context, tenantID, flagKey string, limit int) ([]*domain.AuditLog, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var result []*domain.AuditLog
	for i := len(r.logs) - 1; i >= 0; i-- {
		l := r.logs[i]
		if l.TenantID == tenantID && l.FlagKey == flagKey {
			result = append(result, l)
			if limit > 0 && len(result) >= limit {
				break
			}
		}
	}
	return result, nil
}

// MemoryCachePubSub implements both CacheStore and PubSubBroker in-memory
type MemoryCachePubSub struct {
	cacheMu     sync.RWMutex
	flags       map[string]*domain.Flag
	flagLists   map[string][]*domain.Flag
	subMu       sync.RWMutex
	subscribers map[string][]chan []byte
}

func NewMemoryCachePubSub() *MemoryCachePubSub {
	return &MemoryCachePubSub{
		flags:       make(map[string]*domain.Flag),
		flagLists:   make(map[string][]*domain.Flag),
		subscribers: make(map[string][]chan []byte),
	}
}

func (m *MemoryCachePubSub) GetFlag(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error) {
	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()

	k := makeKey(tenantID, envID, key)
	flag, exists := m.flags[k]
	if !exists {
		return nil, ErrFlagNotFound
	}
	copied := *flag
	return &copied, nil
}

func (m *MemoryCachePubSub) SetFlag(ctx context.Context, tenantID, envID string, flag *domain.Flag, ttl time.Duration) error {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	k := makeKey(tenantID, envID, flag.Key)
	copied := *flag
	m.flags[k] = &copied
	// Invalidate list cache for this tenant/env
	listKey := fmt.Sprintf("%s:%s", tenantID, envID)
	delete(m.flagLists, listKey)
	return nil
}

func (m *MemoryCachePubSub) DeleteFlag(ctx context.Context, tenantID, envID, key string) error {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	k := makeKey(tenantID, envID, key)
	delete(m.flags, k)
	listKey := fmt.Sprintf("%s:%s", tenantID, envID)
	delete(m.flagLists, listKey)
	return nil
}

func (m *MemoryCachePubSub) GetAllFlags(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error) {
	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()

	listKey := fmt.Sprintf("%s:%s", tenantID, envID)
	list, exists := m.flagLists[listKey]
	if !exists {
		return nil, ErrFlagNotFound
	}
	return list, nil
}

func (m *MemoryCachePubSub) SetAllFlags(ctx context.Context, tenantID, envID string, flags []*domain.Flag, ttl time.Duration) error {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	listKey := fmt.Sprintf("%s:%s", tenantID, envID)
	m.flagLists[listKey] = flags
	for _, f := range flags {
		k := makeKey(tenantID, envID, f.Key)
		copied := *f
		m.flags[k] = &copied
	}
	return nil
}

func (m *MemoryCachePubSub) Invalidate(ctx context.Context, tenantID, envID string) error {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	prefix := fmt.Sprintf("%s:%s:", tenantID, envID)
	for k := range m.flags {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(m.flags, k)
		}
	}
	delete(m.flagLists, fmt.Sprintf("%s:%s", tenantID, envID))
	return nil
}

func (m *MemoryCachePubSub) Publish(ctx context.Context, channel string, message any) error {
	var payload []byte
	switch v := message.(type) {
	case []byte:
		payload = v
	case string:
		payload = []byte(v)
	default:
		data, err := json.Marshal(message)
		if err != nil {
			return err
		}
		payload = data
	}

	m.subMu.RLock()
	defer m.subMu.RUnlock()

	// Direct channel match or wildcard match
	for chName, chList := range m.subscribers {
		if chName == channel || chName == "*" {
			for _, ch := range chList {
				select {
				case ch <- payload:
				default:
					// Drop if channel buffer is full to prevent deadlocking publisher
				}
			}
		}
	}
	return nil
}

func (m *MemoryCachePubSub) Subscribe(ctx context.Context, channels ...string) (<-chan []byte, func(), error) {
	out := make(chan []byte, 100)

	m.subMu.Lock()
	for _, ch := range channels {
		m.subscribers[ch] = append(m.subscribers[ch], out)
	}
	m.subMu.Unlock()

	cleanup := func() {
		m.subMu.Lock()
		defer m.subMu.Unlock()
		for _, ch := range channels {
			list := m.subscribers[ch]
			var updated []chan []byte
			for _, item := range list {
				if item != out {
					updated = append(updated, item)
				}
			}
			m.subscribers[ch] = updated
		}
		close(out)
	}

	return out, cleanup, nil
}

