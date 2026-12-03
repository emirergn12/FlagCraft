package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"flagcraft/internal/domain"
	"flagcraft/internal/repository"
)

// mockGitHubClient simulates GitHub repository operations in-memory
type mockGitHubClient struct {
	branches    map[string]string
	files       map[string]string
	updatedPath string
	updatedBody string
	createdPR   *PullRequest
}

func newMockGitHubClient() *mockGitHubClient {
	return &mockGitHubClient{
		branches: map[string]string{"main": "abc123base"},
		files:    make(map[string]string),
	}
}

func (m *mockGitHubClient) GetBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	return m.branches[branch], nil
}

func (m *mockGitHubClient) CreateBranch(ctx context.Context, owner, repo, newBranch, baseSHA string) error {
	m.branches[newBranch] = baseSHA
	return nil
}

func (m *mockGitHubClient) SearchCode(ctx context.Context, owner, repo, flagKey string) ([]CodeSearchItem, error) {
	var items []CodeSearchItem
	for path, content := range m.files {
		if strings.Contains(content, flagKey) {
			items = append(items, CodeSearchItem{Name: path, Path: path, SHA: "sha-" + path})
		}
	}
	return items, nil
}

func (m *mockGitHubClient) GetFileContent(ctx context.Context, owner, repo, path, ref string) (string, string, error) {
	return m.files[path], "sha-" + path, nil
}

func (m *mockGitHubClient) UpdateFile(ctx context.Context, owner, repo, branch, path, sha, message, updatedContent string) error {
	m.updatedPath = path
	m.updatedBody = updatedContent
	m.files[path] = updatedContent
	return nil
}

func (m *mockGitHubClient) CreatePullRequest(ctx context.Context, owner, repo, title, body, head, base string) (*PullRequest, error) {
	m.createdPR = &PullRequest{
		Number:  42,
		HTMLURL: "https://github.com/" + owner + "/" + repo + "/pull/42",
		Title:   title,
		State:   "open",
	}
	return m.createdPR, nil
}

func TestRefactorDeadFlagCode(t *testing.T) {
	tsSource := `export function renderCheckout(user: User) {
  const cart = loadCart(user);
  if (client.isFeatureEnabled("new-checkout-ui", user)) {
    renderV2Layout(cart);
    trackEvent("v2_shown");
  } else {
    renderLegacyLayout(cart);
  }
  return true;
}`

	refactored, count := RefactorDeadFlagCode(tsSource, "new-checkout-ui")
	if count != 1 {
		t.Fatalf("expected 1 block refactored, got %d", count)
	}
	if strings.Contains(refactored, "new-checkout-ui") || strings.Contains(refactored, "renderLegacyLayout") {
		t.Fatalf("dead flag check or else branch still present:\n%s", refactored)
	}
	if !strings.Contains(refactored, "renderV2Layout(cart);") || !strings.Contains(refactored, `trackEvent("v2_shown");`) {
		t.Fatalf("enabled branch body missing after refactor:\n%s", refactored)
	}

	// Verify nested braces inside the `if` body are preserved accurately
	nestedSource := `function processOrder(order: Order) {
  if (isFeatureEnabled('fast-shipping', order)) {
    if (order.total > 100) {
      applyFreeShipping(order);
    }
  }
}`
	refactoredNested, nestedCount := RefactorDeadFlagCode(nestedSource, "fast-shipping")
	if nestedCount != 1 {
		t.Fatalf("expected 1 nested block refactored, got %d", nestedCount)
	}
	if strings.Contains(refactoredNested, "isFeatureEnabled") || !strings.Contains(refactoredNested, "applyFreeShipping(order);") {
		t.Fatalf("nested refactor failed:\n%s", refactoredNested)
	}
}

func TestCleanupWorkerDetectsDeadFlagsAndOpensPR(t *testing.T) {
	flagRepo := repository.NewMemoryFlagRepo()
	auditRepo := repository.NewMemoryAuditRepo()
	cachePubSub := repository.NewMemoryCachePubSub()
	gh := newMockGitHubClient()
	gh.files["src/checkout.ts"] = `export function checkout(ctx: any) {
  if (flagcraft.isFeatureEnabled("legacy-banner", ctx)) {
    showNewBanner();
  } else {
    showOldBanner();
  }
}`

	fixedNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	// 1. Dead candidate: Enabled=true, Rollout=100%, untouched for 20 days
	_ = flagRepo.Create(ctx, &domain.Flag{
		TenantID:          "t1",
		EnvironmentID:     "prod",
		Key:               "legacy-banner",
		Name:              "Legacy Banner",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 100,
		Status:            domain.FlagStatusActive,
		UpdatedAt:         fixedNow.Add(-20 * 24 * time.Hour),
	})

	// 2. Not dead: 100% rollout but updated only 3 days ago
	_ = flagRepo.Create(ctx, &domain.Flag{
		TenantID:          "t1",
		EnvironmentID:     "prod",
		Key:               "recent-rollout",
		Name:              "Recent Rollout",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 100,
		Status:            domain.FlagStatusActive,
		UpdatedAt:         fixedNow.Add(-3 * 24 * time.Hour),
	})

	// 3. Not dead: untouched for 30 days, but only at 50% rollout
	_ = flagRepo.Create(ctx, &domain.Flag{
		TenantID:          "t1",
		EnvironmentID:     "prod",
		Key:               "partial-ab-test",
		Name:              "Partial AB Test",
		Type:              domain.FlagTypeBoolean,
		Enabled:           true,
		RolloutPercentage: 50,
		Status:            domain.FlagStatusActive,
		UpdatedAt:         fixedNow.Add(-30 * 24 * time.Hour),
	})

	worker := NewCleanupWorker(flagRepo, auditRepo, cachePubSub, cachePubSub, gh, CleanupConfig{
		StaleThreshold: 14 * 24 * time.Hour,
		CheckInterval:  1 * time.Hour,
		GitHubOwner:    "acme",
		GitHubRepo:     "web-app",
		BaseBranch:     "main",
	}, 5*time.Minute)
	worker.nowFunc = func() time.Time { return fixedNow }

	res, err := worker.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}

	if res.ScannedFlags != 3 {
		t.Fatalf("expected 3 scanned flags, got %d", res.ScannedFlags)
	}
	if len(res.DeadCandidates) != 1 || res.DeadCandidates[0] != "legacy-banner" {
		t.Fatalf("expected only legacy-banner as dead candidate, got %+v", res.DeadCandidates)
	}
	if len(res.CreatedPRs) != 1 || res.CreatedPRs[0] != "https://github.com/acme/web-app/pull/42" {
		t.Fatalf("expected PR #42 created, got %+v", res.CreatedPRs)
	}
	if gh.updatedPath != "src/checkout.ts" || strings.Contains(gh.updatedBody, "showOldBanner") {
		t.Fatalf("expected src/checkout.ts refactored cleanly, got path=%s body=%s", gh.updatedPath, gh.updatedBody)
	}

	// Flag status must now be DEAD
	updatedFlag, _ := flagRepo.GetByKey(ctx, "t1", "prod", "legacy-banner")
	if updatedFlag.Status != domain.FlagStatusDead {
		t.Fatalf("expected flag status DEAD, got %s", updatedFlag.Status)
	}

	// Audit log must record DEAD_FLAG_PR_CREATED
	logs, _ := auditRepo.ListByFlag(ctx, "t1", "legacy-banner", 5)
	if len(logs) == 0 || logs[0].Action != domain.EventDeadFlagPR {
		t.Fatalf("expected audit log %s, got %+v", domain.EventDeadFlagPR, logs)
	}

	// Second scan must not re-open a duplicate PR for the already-DEAD flag
	res2, err := worker.RunOnce(ctx)
	if err != nil {
		t.Fatalf("second RunOnce failed: %v", err)
	}
	if len(res2.DeadCandidates) != 0 || len(res2.CreatedPRs) != 0 {
		t.Fatalf("expected 0 candidates on second scan, got %+v", res2)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestRESTGitHubClientRequests(t *testing.T) {
	client := NewRESTGitHubClient("https://api.github.test", "test-token")
	client.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Fatalf("missing bearer token header")
			}

			var respBody any
			status := http.StatusOK
			switch {
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/ref/heads/main"):
				respBody = map[string]any{"object": map[string]string{"sha": "sha-main-001"}}
			case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/git/refs"):
				status = http.StatusCreated
				respBody = map[string]string{"ref": "refs/heads/cleanup"}
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/search/code"):
				respBody = map[string]any{"items": []CodeSearchItem{{Name: "app.ts", Path: "src/app.ts", SHA: "file-sha"}}}
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/src/app.ts"):
				encoded := base64.StdEncoding.EncodeToString([]byte("console.log('ok')"))
				respBody = map[string]any{"content": encoded, "encoding": "base64", "sha": "file-sha"}
			case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/src/app.ts"):
				respBody = map[string]any{"commit": map[string]string{"sha": "commit-1"}}
			case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/pulls"):
				status = http.StatusCreated
				respBody = PullRequest{Number: 99, HTMLURL: "https://github.com/org/repo/pull/99", State: "open"}
			default:
				status = http.StatusNotFound
				respBody = map[string]string{"message": "not found"}
			}

			raw, _ := json.Marshal(respBody)
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(bytes.NewReader(raw)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	ctx := context.Background()
	sha, err := client.GetBranchSHA(ctx, "org", "repo", "main")
	if err != nil || sha != "sha-main-001" {
		t.Fatalf("GetBranchSHA failed: sha=%s err=%v", sha, err)
	}
	if err := client.CreateBranch(ctx, "org", "repo", "flagcraft/cleanup-x", sha); err != nil {
		t.Fatalf("CreateBranch failed: %v", err)
	}
	items, err := client.SearchCode(ctx, "org", "repo", "flag-x")
	if err != nil || len(items) != 1 {
		t.Fatalf("SearchCode failed: items=%+v err=%v", items, err)
	}
	content, fsha, err := client.GetFileContent(ctx, "org", "repo", "src/app.ts", "flagcraft/cleanup-x")
	if err != nil || content != "console.log('ok')" || fsha != "file-sha" {
		t.Fatalf("GetFileContent failed: content=%q sha=%q err=%v", content, fsha, err)
	}
	if err := client.UpdateFile(ctx, "org", "repo", "flagcraft/cleanup-x", "src/app.ts", fsha, "chore: cleanup", "console.log('clean')"); err != nil {
		t.Fatalf("UpdateFile failed: %v", err)
	}
	pr, err := client.CreatePullRequest(ctx, "org", "repo", "Cleanup", "Body", "flagcraft/cleanup-x", "main")
	if err != nil || pr.Number != 99 {
		t.Fatalf("CreatePullRequest failed: pr=%+v err=%v", pr, err)
	}

	// Verify path traversal protection in GetFileContent & UpdateFile
	if _, _, err := client.GetFileContent(ctx, "org", "repo", "../../etc/passwd", "main"); err == nil {
		t.Fatalf("expected path traversal rejection in GetFileContent")
	}
	if err := client.UpdateFile(ctx, "org", "repo", "main", "../secret.txt", "sha", "msg", "data"); err == nil {
		t.Fatalf("expected path traversal rejection in UpdateFile")
	}
}
