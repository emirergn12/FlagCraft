package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/evaluator"
	"flagcraft/internal/repository"
)

// FlagService coordinates database, caching, Pub/Sub, auditing, and rule evaluation
type FlagService struct {
	flagRepo  repository.FlagRepository
	auditRepo repository.AuditRepository
	cache     repository.CacheStore
	pubsub    repository.PubSubBroker
	evaluator *evaluator.Evaluator
	cacheTTL  time.Duration
}

// NewFlagService creates an initialized FlagService
func NewFlagService(
	flagRepo repository.FlagRepository,
	auditRepo repository.AuditRepository,
	cache repository.CacheStore,
	pubsub repository.PubSubBroker,
	cacheTTL time.Duration,
) *FlagService {
	if cacheTTL <= 0 {
		cacheTTL = 5 * time.Minute
	}
	return &FlagService{
		flagRepo:  flagRepo,
		auditRepo: auditRepo,
		cache:     cache,
		pubsub:    pubsub,
		evaluator: evaluator.NewEvaluator(),
		cacheTTL:  cacheTTL,
	}
}

// ChannelName formats the Pub/Sub topic channel for a given tenant and environment
func ChannelName(tenantID, envID string) string {
	return fmt.Sprintf("flagcraft:events:%s:%s", tenantID, envID)
}

// GetFlag retrieves a flag with fast-path cache read
func (s *FlagService) GetFlag(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error) {
	// 1. Try cache read
	if s.cache != nil {
		flag, err := s.cache.GetFlag(ctx, tenantID, envID, key)
		if err == nil && flag != nil {
			return flag, nil
		}
	}

	// 2. Cache miss -> query DB/repo
	flag, err := s.flagRepo.GetByKey(ctx, tenantID, envID, key)
	if err != nil {
		return nil, err
	}

	// 3. Populate cache
	if s.cache != nil {
		_ = s.cache.SetFlag(ctx, tenantID, envID, flag, s.cacheTTL)
	}

	return flag, nil
}

// ListFlags retrieves all flags for an environment, utilizing cached lists
func (s *FlagService) ListFlags(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error) {
	if s.cache != nil {
		flags, err := s.cache.GetAllFlags(ctx, tenantID, envID)
		if err == nil && len(flags) > 0 {
			return flags, nil
		}
	}

	flags, err := s.flagRepo.List(ctx, tenantID, envID)
	if err != nil {
		return nil, err
	}

	if s.cache != nil && len(flags) > 0 {
		_ = s.cache.SetAllFlags(ctx, tenantID, envID, flags, s.cacheTTL)
	}

	return flags, nil
}

// CreateFlag stores a new flag, updates cache, writes audit log, and publishes to Pub/Sub
func (s *FlagService) CreateFlag(ctx context.Context, flag *domain.Flag, actor, reason string) error {
	if flag.Status == "" {
		flag.Status = domain.FlagStatusActive
	}
	if flag.RolloutAttribute == "" {
		flag.RolloutAttribute = "userId"
	}

	if err := s.flagRepo.Create(ctx, flag); err != nil {
		return err
	}

	if s.cache != nil {
		_ = s.cache.SetFlag(ctx, flag.TenantID, flag.EnvironmentID, flag, s.cacheTTL)
	}

	if s.auditRepo != nil {
		_ = s.auditRepo.Create(ctx, &domain.AuditLog{
			TenantID: flag.TenantID,
			FlagKey:  flag.Key,
			Action:   domain.EventFlagCreated,
			Actor:    actor,
			NewState: flag,
			Reason:   reason,
		})
	}

	if s.pubsub != nil {
		event := domain.FlagEvent{
			Type:          domain.EventFlagCreated,
			TenantID:      flag.TenantID,
			EnvironmentID: flag.EnvironmentID,
			FlagKey:       flag.Key,
			Flag:          flag,
			Actor:         actor,
			Reason:        reason,
			Timestamp:     time.Now(),
		}
		_ = s.pubsub.Publish(ctx, ChannelName(flag.TenantID, flag.EnvironmentID), event)
	}

	return nil
}

// UpdateFlag updates a flag, updates cache, writes audit log, and publishes to Pub/Sub
func (s *FlagService) UpdateFlag(ctx context.Context, flag *domain.Flag, actor, reason string) error {
	oldFlag, _ := s.flagRepo.GetByKey(ctx, flag.TenantID, flag.EnvironmentID, flag.Key)

	if err := s.flagRepo.Update(ctx, flag); err != nil {
		return err
	}

	if s.cache != nil {
		_ = s.cache.SetFlag(ctx, flag.TenantID, flag.EnvironmentID, flag, s.cacheTTL)
	}

	if s.auditRepo != nil {
		_ = s.auditRepo.Create(ctx, &domain.AuditLog{
			TenantID: flag.TenantID,
			FlagKey:  flag.Key,
			Action:   domain.EventFlagUpdated,
			Actor:    actor,
			OldState: oldFlag,
			NewState: flag,
			Reason:   reason,
		})
	}

	if s.pubsub != nil {
		event := domain.FlagEvent{
			Type:          domain.EventFlagUpdated,
			TenantID:      flag.TenantID,
			EnvironmentID: flag.EnvironmentID,
			FlagKey:       flag.Key,
			Flag:          flag,
			Actor:         actor,
			Reason:        reason,
			Timestamp:     time.Now(),
		}
		_ = s.pubsub.Publish(ctx, ChannelName(flag.TenantID, flag.EnvironmentID), event)
	}

	return nil
}

// ToggleFlag toggles the enabled state of a flag
func (s *FlagService) ToggleFlag(ctx context.Context, tenantID, envID, key string, enabled bool, actor, reason string) (*domain.Flag, error) {
	flag, err := s.GetFlag(ctx, tenantID, envID, key)
	if err != nil {
		return nil, err
	}

	oldFlag := *flag
	flag.Enabled = enabled
	flag.UpdatedAt = time.Now()

	if err := s.flagRepo.Update(ctx, flag); err != nil {
		return nil, err
	}

	s.recordAndPublish(ctx, domain.EventFlagToggled, flag, &oldFlag, actor, reason)
	return flag, nil
}

// AutoRollback immediately disables a flag and sets rollout percentage to 0% without human intervention.
// It updates the cache, records an audit log containing "Auto-rolled back due to metric spike",
// and broadcasts the change over Pub/Sub for instant SSE client synchronization.
func (s *FlagService) AutoRollback(ctx context.Context, tenantID, envID, key, source, details string) (*domain.Flag, error) {
	flag, err := s.GetFlag(ctx, tenantID, envID, key)
	if err != nil {
		return nil, err
	}

	oldFlag := *flag
	flag.Enabled = false
	flag.RolloutPercentage = 0
	flag.UpdatedAt = time.Now()
	flag.Metadata = mergeMetadata(flag.Metadata, map[string]any{
		"last_auto_rollback": map[string]any{
			"source":    source,
			"details":   details,
			"timestamp": flag.UpdatedAt.UTC().Format(time.RFC3339),
		},
	})

	if err := s.flagRepo.Update(ctx, flag); err != nil {
		return nil, err
	}

	actor := "system:auto-rollback"
	if source != "" {
		actor = fmt.Sprintf("system:auto-rollback:%s", strings.ToLower(source))
	}

	reason := "Auto-rolled back due to metric spike"
	if details != "" {
		reason = fmt.Sprintf("Auto-rolled back due to metric spike (%s)", details)
	}

	s.recordAndPublish(ctx, domain.EventAutoRollback, flag, &oldFlag, actor, reason)
	return flag, nil
}

// ListAuditLogs returns audit log history for a flag
func (s *FlagService) ListAuditLogs(ctx context.Context, tenantID, flagKey string, limit int) ([]*domain.AuditLog, error) {
	if s.auditRepo == nil {
		return []*domain.AuditLog{}, nil
	}
	return s.auditRepo.ListByFlag(ctx, tenantID, flagKey, limit)
}

func (s *FlagService) recordAndPublish(ctx context.Context, action string, flag, oldFlag *domain.Flag, actor, reason string) {
	if s.cache != nil {
		_ = s.cache.SetFlag(ctx, flag.TenantID, flag.EnvironmentID, flag, s.cacheTTL)
	}

	if s.auditRepo != nil {
		_ = s.auditRepo.Create(ctx, &domain.AuditLog{
			TenantID: flag.TenantID,
			FlagKey:  flag.Key,
			Action:   action,
			Actor:    actor,
			OldState: oldFlag,
			NewState: flag,
			Reason:   reason,
		})
	}

	if s.pubsub != nil {
		event := domain.FlagEvent{
			Type:          action,
			TenantID:      flag.TenantID,
			EnvironmentID: flag.EnvironmentID,
			FlagKey:       flag.Key,
			Flag:          flag,
			Actor:         actor,
			Reason:        reason,
			Timestamp:     time.Now(),
		}
		_ = s.pubsub.Publish(ctx, ChannelName(flag.TenantID, flag.EnvironmentID), event)
	}
}

func mergeMetadata(existing json.RawMessage, patch map[string]any) json.RawMessage {
	meta := make(map[string]any)
	if len(existing) > 0 {
		_ = json.Unmarshal(existing, &meta)
	}
	for k, v := range patch {
		meta[k] = v
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return existing
	}
	return encoded
}

// Evaluate evaluates a flag against a context
func (s *FlagService) Evaluate(ctx context.Context, tenantID, envID, key string, evalCtx *domain.EvaluationContext) (*domain.EvaluationResult, error) {
	flag, err := s.GetFlag(ctx, tenantID, envID, key)
	if err != nil {
		return nil, err
	}
	return s.evaluator.Evaluate(flag, evalCtx), nil
}

// EvaluateAll evaluates all flags for an environment against a context
func (s *FlagService) EvaluateAll(ctx context.Context, tenantID, envID string, evalCtx *domain.EvaluationContext) (map[string]*domain.EvaluationResult, error) {
	flags, err := s.ListFlags(ctx, tenantID, envID)
	if err != nil {
		return nil, err
	}
	return s.evaluator.EvaluateAll(flags, evalCtx), nil
}

