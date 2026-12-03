package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
)

// CleanupConfig controls the Dead-Flag Detector & Cleanup Worker
type CleanupConfig struct {
	StaleThreshold time.Duration
	CheckInterval  time.Duration
	GitHubOwner    string
	GitHubRepo     string
	BaseBranch     string
}

// CleanupResult summarizes the outcome of a single cleanup scan
type CleanupResult struct {
	ScannedFlags   int      `json:"scanned_flags"`
	DeadCandidates []string `json:"dead_candidates"`
	CreatedPRs     []string `json:"created_prs"`
	Errors         []string `json:"errors,omitempty"`
}

// CleanupWorker periodically scans for flags stuck at 100% rollout for >= StaleThreshold (default 14 days)
// and opens automated refactoring Pull Requests via GitHub API.
type CleanupWorker struct {
	flagRepo  repository.FlagRepository
	auditRepo repository.AuditRepository
	cache     repository.CacheStore
	pubsub    repository.PubSubBroker
	github    GitHubClient
	cfg       CleanupConfig
	cacheTTL  time.Duration
	nowFunc   func() time.Time // injectable for deterministic testing
}

// NewCleanupWorker initializes a new CleanupWorker
func NewCleanupWorker(
	flagRepo repository.FlagRepository,
	auditRepo repository.AuditRepository,
	cache repository.CacheStore,
	pubsub repository.PubSubBroker,
	github GitHubClient,
	cfg CleanupConfig,
	cacheTTL time.Duration,
) *CleanupWorker {
	if cfg.StaleThreshold <= 0 {
		cfg.StaleThreshold = 14 * 24 * time.Hour
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = 1 * time.Hour
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	if cacheTTL <= 0 {
		cacheTTL = 5 * time.Minute
	}
	return &CleanupWorker{
		flagRepo:  flagRepo,
		auditRepo: auditRepo,
		cache:     cache,
		pubsub:    pubsub,
		github:    github,
		cfg:       cfg,
		cacheTTL:  cacheTTL,
		nowFunc:   time.Now,
	}
}

// Start runs the periodic cleanup loop until ctx is cancelled
func (w *CleanupWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			res, err := w.RunOnce(ctx)
			if err != nil {
				log.Printf("[FlagCraft][DeadFlagWorker] Scan error: %v", err)
				continue
			}
			if len(res.DeadCandidates) > 0 {
				log.Printf("[FlagCraft][DeadFlagWorker] Detected %d dead flags, created %d PRs",
					len(res.DeadCandidates), len(res.CreatedPRs))
			}
		}
	}
}

// IsDeadCandidate determines whether a flag qualifies for automated cleanup
// Criteria: Enabled == true, RolloutPercentage == 100, Status == ACTIVE, untouched >= StaleThreshold
func (w *CleanupWorker) IsDeadCandidate(flag *domain.Flag) bool {
	if flag == nil {
		return false
	}
	if flag.Status != domain.FlagStatusActive {
		return false
	}
	if !flag.Enabled || flag.RolloutPercentage < 100 {
		return false
	}
	return w.nowFunc().Sub(flag.UpdatedAt) >= w.cfg.StaleThreshold
}

// RunOnce performs an immediate scan for dead flags and opens GitHub cleanup PRs
func (w *CleanupWorker) RunOnce(ctx context.Context) (*CleanupResult, error) {
	flags, err := w.flagRepo.ListAll(ctx)
	if err != nil {
		return nil, err
	}

	result := &CleanupResult{
		ScannedFlags:   len(flags),
		DeadCandidates: []string{},
		CreatedPRs:     []string{},
	}

	for _, flag := range flags {
		if !w.IsDeadCandidate(flag) {
			continue
		}

		result.DeadCandidates = append(result.DeadCandidates, flag.Key)

		prURL, err := w.processDeadFlag(ctx, flag)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", flag.Key, err))
			continue
		}
		if prURL != "" {
			result.CreatedPRs = append(result.CreatedPRs, prURL)
		}
	}

	return result, nil
}

func (w *CleanupWorker) processDeadFlag(ctx context.Context, flag *domain.Flag) (string, error) {
	// If GitHub integration is not configured, mark as DEAD and log detection only
	if w.github == nil || w.cfg.GitHubOwner == "" || w.cfg.GitHubRepo == "" {
		return w.markFlagDead(ctx, flag, "", 0, 0)
	}

	baseSHA, err := w.github.GetBranchSHA(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, w.cfg.BaseBranch)
	if err != nil {
		return "", fmt.Errorf("failed to get base branch SHA: %w", err)
	}

	branchName := fmt.Sprintf("flagcraft/cleanup-%s-%d", sanitizeBranchPart(flag.Key), w.nowFunc().Unix())
	if err := w.github.CreateBranch(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, branchName, baseSHA); err != nil {
		return "", fmt.Errorf("failed to create branch %s: %w", branchName, err)
	}

	// Search repository for files referencing the dead flag
	matches, err := w.github.SearchCode(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, flag.Key)
	if err != nil {
		return "", fmt.Errorf("failed to search code for %s: %w", flag.Key, err)
	}

	refactoredFiles := 0
	totalBlocksRemoved := 0
	var modifiedPaths []string

	for _, item := range matches {
		content, fileSHA, err := w.github.GetFileContent(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, item.Path, branchName)
		if err != nil {
			continue
		}

		updatedContent, removed := RefactorDeadFlagCode(content, flag.Key)
		if removed == 0 || updatedContent == content {
			continue
		}

		commitMsg := fmt.Sprintf("chore(flags): remove dead feature flag %q (%d blocks)", flag.Key, removed)
		if err := w.github.UpdateFile(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, branchName, item.Path, fileSHA, commitMsg, updatedContent); err != nil {
			continue
		}
		refactoredFiles++
		totalBlocksRemoved += removed
		modifiedPaths = append(modifiedPaths, item.Path)
	}

	// Ensure the branch has a commit even if code search matched no auto-refactorable `if` blocks
	if refactoredFiles == 0 {
		noticePath := fmt.Sprintf(".flagcraft/dead-flags/%s.md", sanitizeBranchPart(flag.Key))
		noticeContent := fmt.Sprintf(
			"# Dead Flag Cleanup Notice: `%s`\n\n"+
				"Flag `%s` (Tenant: `%s`, Environment: `%s`) has been at **100%% rollout** and unchanged since `%s`.\n\n"+
				"Please remove any remaining references in your codebase and archive this flag.\n",
			flag.Key, flag.Key, flag.TenantID, flag.EnvironmentID, flag.UpdatedAt.UTC().Format(time.RFC3339),
		)
		commitMsg := fmt.Sprintf("chore(flags): mark dead feature flag %q for removal", flag.Key)
		if err := w.github.UpdateFile(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, branchName, noticePath, "", commitMsg, noticeContent); err != nil {
			return "", fmt.Errorf("failed to commit cleanup notice: %w", err)
		}
		modifiedPaths = append(modifiedPaths, noticePath)
	}

	prTitle := fmt.Sprintf("chore(flagcraft): remove dead feature flag `%s`", flag.Key)
	prBody := fmt.Sprintf(
		"## Automated Dead-Flag Cleanup\n\n"+
			"- **Flag Key:** `%s`\n"+
			"- **Environment:** `%s`\n"+
			"- **Status:** 100%% Rollout & unchanged for >= %d days (since `%s`)\n"+
			"- **Refactored Files:** %d (%d conditional blocks removed)\n"+
			"- **Files Modified:** %s\n\n"+
			"_Generated autonomously by FlagCraft Governance Engine._",
		flag.Key,
		flag.EnvironmentID,
		int(w.cfg.StaleThreshold.Hours()/24),
		flag.UpdatedAt.UTC().Format(time.RFC3339),
		refactoredFiles,
		totalBlocksRemoved,
		strings.Join(modifiedPaths, ", "),
	)

	pr, err := w.github.CreatePullRequest(ctx, w.cfg.GitHubOwner, w.cfg.GitHubRepo, prTitle, prBody, branchName, w.cfg.BaseBranch)
	if err != nil {
		return "", fmt.Errorf("failed to create pull request: %w", err)
	}

	return w.markFlagDead(ctx, flag, pr.HTMLURL, pr.Number, totalBlocksRemoved)
}

func (w *CleanupWorker) markFlagDead(ctx context.Context, flag *domain.Flag, prURL string, prNumber, blocksRemoved int) (string, error) {
	oldFlag := *flag
	flag.Status = domain.FlagStatusDead
	flag.UpdatedAt = w.nowFunc()
	flag.Metadata = mergeMetadata(flag.Metadata, map[string]any{
		"dead_flag_cleanup": map[string]any{
			"detected_at":    flag.UpdatedAt.UTC().Format(time.RFC3339),
			"pr_url":         prURL,
			"pr_number":      prNumber,
			"blocks_removed": blocksRemoved,
		},
	})

	if err := w.flagRepo.Update(ctx, flag); err != nil {
		return prURL, err
	}

	if w.cache != nil {
		_ = w.cache.SetFlag(ctx, flag.TenantID, flag.EnvironmentID, flag, w.cacheTTL)
	}

	action := domain.EventDeadFlagDetected
	reason := "Flag stuck at 100% rollout beyond stale threshold"
	if prURL != "" {
		action = domain.EventDeadFlagPR
		reason = fmt.Sprintf("Automated cleanup PR opened: %s", prURL)
	}

	if w.auditRepo != nil {
		_ = w.auditRepo.Create(ctx, &domain.AuditLog{
			TenantID: flag.TenantID,
			FlagKey:  flag.Key,
			Action:   action,
			Actor:    "system:dead-flag-cleanup",
			OldState: &oldFlag,
			NewState: flag,
			Reason:   reason,
		})
	}

	if w.pubsub != nil {
		_ = w.pubsub.Publish(ctx, ChannelName(flag.TenantID, flag.EnvironmentID), domain.FlagEvent{
			Type:          action,
			TenantID:      flag.TenantID,
			EnvironmentID: flag.EnvironmentID,
			FlagKey:       flag.Key,
			Flag:          flag,
			Actor:         "system:dead-flag-cleanup",
			Reason:        reason,
			Timestamp:     w.nowFunc(),
		})
	}

	return prURL, nil
}

func sanitizeBranchPart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer(" ", "-", "/", "-", "_", "-", ":", "-")
	return replacer.Replace(s)
}
