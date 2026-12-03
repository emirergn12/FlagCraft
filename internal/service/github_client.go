package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CodeSearchItem represents a repository file matched by GitHub Code Search
type CodeSearchItem struct {
	Name string `json:"name"`
	Path string `json:"path"`
	SHA  string `json:"sha"`
}

// PullRequest represents a created GitHub Pull Request
type PullRequest struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	Title   string `json:"title"`
	State   string `json:"state"`
}

// GitHubClient abstracts GitHub REST API operations for automated dead-flag cleanup PRs
type GitHubClient interface {
	GetBranchSHA(ctx context.Context, owner, repo, branch string) (string, error)
	CreateBranch(ctx context.Context, owner, repo, newBranch, baseSHA string) error
	SearchCode(ctx context.Context, owner, repo, flagKey string) ([]CodeSearchItem, error)
	GetFileContent(ctx context.Context, owner, repo, path, ref string) (content string, sha string, err error)
	UpdateFile(ctx context.Context, owner, repo, branch, path, sha, message, updatedContent string) error
	CreatePullRequest(ctx context.Context, owner, repo, title, body, head, base string) (*PullRequest, error)
}

// RESTGitHubClient implements GitHubClient over GitHub's REST v3 API
type RESTGitHubClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewRESTGitHubClient creates a production GitHub REST API client
func NewRESTGitHubClient(apiURL, token string) *RESTGitHubClient {
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	return &RESTGitHubClient{
		baseURL: strings.TrimRight(apiURL, "/"),
		token:   token,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (c *RESTGitHubClient) doRequest(ctx context.Context, method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github API %s %s failed (%d): %s", method, path, resp.StatusCode, string(respBytes))
	}

	if out != nil && len(respBytes) > 0 {
		return json.Unmarshal(respBytes, out)
	}
	return nil
}

func sanitizeRepoPath(p string) (string, error) {
	cleaned := strings.TrimLeft(strings.TrimSpace(p), "/")
	if cleaned == "" || strings.ContainsRune(cleaned, '\x00') || strings.Contains(cleaned, "\\") {
		return "", fmt.Errorf("invalid repository path: %q", p)
	}
	segments := strings.Split(cleaned, "/")
	escaped := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("path traversal segment not allowed in repository path: %q", p)
		}
		escaped = append(escaped, url.PathEscape(seg))
	}
	return strings.Join(escaped, "/"), nil
}

func (c *RESTGitHubClient) GetBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	safeBranch, err := sanitizeRepoPath(branch)
	if err != nil {
		return "", err
	}
	var res struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	path := fmt.Sprintf("/repos/%s/%s/git/ref/heads/%s", url.PathEscape(owner), url.PathEscape(repo), safeBranch)
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &res); err != nil {
		return "", err
	}
	return res.Object.SHA, nil
}

func (c *RESTGitHubClient) CreateBranch(ctx context.Context, owner, repo, newBranch, baseSHA string) error {
	payload := map[string]string{
		"ref": "refs/heads/" + newBranch,
		"sha": baseSHA,
	}
	path := fmt.Sprintf("/repos/%s/%s/git/refs", url.PathEscape(owner), url.PathEscape(repo))
	return c.doRequest(ctx, http.MethodPost, path, payload, nil)
}

func (c *RESTGitHubClient) SearchCode(ctx context.Context, owner, repo, flagKey string) ([]CodeSearchItem, error) {
	var res struct {
		Items []CodeSearchItem `json:"items"`
	}
	q := url.QueryEscape(fmt.Sprintf("%q repo:%s/%s", flagKey, owner, repo))
	path := fmt.Sprintf("/search/code?q=%s&per_page=20", q)
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (c *RESTGitHubClient) GetFileContent(ctx context.Context, owner, repo, path, ref string) (string, string, error) {
	safePath, err := sanitizeRepoPath(path)
	if err != nil {
		return "", "", err
	}
	var res struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		SHA      string `json:"sha"`
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s",
		url.PathEscape(owner), url.PathEscape(repo), safePath, url.QueryEscape(ref))
	if err := c.doRequest(ctx, http.MethodGet, endpoint, nil, &res); err != nil {
		return "", "", err
	}

	cleaned := strings.ReplaceAll(res.Content, "\n", "")
	decoded, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		return "", "", err
	}
	return string(decoded), res.SHA, nil
}

func (c *RESTGitHubClient) UpdateFile(ctx context.Context, owner, repo, branch, path, sha, message, updatedContent string) error {
	safePath, err := sanitizeRepoPath(path)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"message": message,
		"content": base64.StdEncoding.EncodeToString([]byte(updatedContent)),
		"branch":  branch,
	}
	if sha != "" {
		payload["sha"] = sha
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/contents/%s",
		url.PathEscape(owner), url.PathEscape(repo), safePath)
	return c.doRequest(ctx, http.MethodPut, endpoint, payload, nil)
}

func (c *RESTGitHubClient) CreatePullRequest(ctx context.Context, owner, repo, title, body, head, base string) (*PullRequest, error) {
	payload := map[string]string{
		"title": title,
		"body":  body,
		"head":  head,
		"base":  base,
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(repo))
	var pr PullRequest
	if err := c.doRequest(ctx, http.MethodPost, endpoint, payload, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}
