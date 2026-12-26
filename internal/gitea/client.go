// Package gitea contains the Gitea webhook normalizer, signature verifier and
// a small REST v1 client used by workers.
package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

// HTTPError describes a non-2xx Gitea API response.
type HTTPError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("gitea %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// IsNotFound reports whether err is a Gitea 404 response.
func IsNotFound(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusNotFound
}

// User is the subset of a Gitea user needed by the worker.
type User struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// Account is the authenticated Gitea user returned by /api/v1/user. It is used
// by the control plane to verify a project's bot account without exposing its
// token.
type Account struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	Username string `json:"username"`
	FullName string `json:"full_name"`
}

// EffectiveLogin returns the account login, falling back to the username field
// used by older Gitea versions.
func (a Account) EffectiveLogin() string {
	if strings.TrimSpace(a.Login) != "" {
		return strings.TrimSpace(a.Login)
	}
	return strings.TrimSpace(a.Username)
}

// Label is a Gitea label.
type Label struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Issue is the subset of a Gitea issue (PRs are also issues in Gitea).
type Issue struct {
	ID          int64          `json:"id"`
	Number      int            `json:"number"`
	Title       string         `json:"title"`
	Body        string         `json:"body"`
	State       string         `json:"state"`
	User        User           `json:"user"`
	Labels      []Label        `json:"labels"`
	Assignees   []User         `json:"assignees"`
	HTMLURL     string         `json:"html_url"`
	PullRequest map[string]any `json:"pull_request,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// PullRequest holds the PR-specific fields fetched from the pulls endpoint.
type PullRequest struct {
	ID                 int64   `json:"id"`
	Number             int     `json:"number"`
	Title              string  `json:"title"`
	Body               string  `json:"body"`
	State              string  `json:"state"`
	User               User    `json:"user"`
	Labels             []Label `json:"labels"`
	Assignees          []User  `json:"assignees"`
	RequestedReviewers []User  `json:"requested_reviewers"`
	HTMLURL            string  `json:"html_url"`
	Head               struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RepositoryPermissions is the authenticated token's effective permission on
// the repository as reported by Gitea.
type RepositoryPermissions struct {
	Admin bool `json:"admin"`
	Push  bool `json:"push"`
	Pull  bool `json:"pull"`
}

// Repository is the subset of a Gitea repository needed by the worker.
type Repository struct {
	ID            int64                 `json:"id"`
	FullName      string                `json:"full_name"`
	DefaultBranch string                `json:"default_branch"`
	HTMLURL       string                `json:"html_url"`
	Private       bool                  `json:"private"`
	Permissions   RepositoryPermissions `json:"permissions"`
}

// Comment is a Gitea issue/PR conversation comment.
type Comment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      User      `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	HTMLURL   string    `json:"html_url"`
}

// Client is a minimal Gitea REST v1 client scoped to one repository.
type Client struct {
	baseURL string
	token   string
	owner   string
	repo    string
	http    *http.Client
}

// NewClient creates a repository-scoped client. baseURL is e.g.
// https://git.hgci.io (with or without /api/v1).
func NewClient(baseURL, token, repoFullName string) (*Client, error) {
	owner, repo, err := event.OwnerRepo(repoFullName)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/api/v1")
	if base == "" {
		return nil, errors.New("gitea base url is required")
	}
	if _, err := url.ParseRequestURI(base); err != nil {
		return nil, fmt.Errorf("invalid gitea base url: %w", err)
	}
	return &Client{
		baseURL: base,
		token:   token,
		owner:   owner,
		repo:    repo,
		http: &http.Client{
			Timeout: 30 * time.Second,
		},
	}, nil
}

// Repo returns "owner/repo".
func (c *Client) Repo() string { return c.owner + "/" + c.repo }

// CurrentUser returns the Gitea account that owns the client token. It calls
// GET /api/v1/user, which is not scoped to the configured repository.
func (c *Client) CurrentUser(ctx context.Context) (Account, error) {
	var out Account
	fullURL := strings.TrimRight(c.baseURL, "/") + "/api/v1/user"
	if err := c.do(ctx, http.MethodGet, fullURL, nil, &out); err != nil {
		return Account{}, err
	}
	return out, nil
}

func (c *Client) apiURL(path string, query url.Values) string {
	u := fmt.Sprintf("%s/api/v1/repos/%s/%s%s", c.baseURL, url.PathEscape(c.owner), url.PathEscape(c.repo), path)
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

func (c *Client) do(ctx context.Context, method, fullURL string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &HTTPError{Method: method, Path: req.URL.Path, Status: resp.StatusCode, Body: truncate(strings.TrimSpace(string(data)), 300)}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode gitea %s %s: %w", method, req.URL.Path, err)
		}
	}
	return nil
}

// GetRepository fetches repository metadata (default branch etc.).
func (c *Client) GetRepository(ctx context.Context) (*Repository, error) {
	var repo Repository
	if err := c.do(ctx, http.MethodGet, c.apiURL("", nil), nil, &repo); err != nil {
		return nil, err
	}
	return &repo, nil
}

// GetIssue fetches an issue (works for PR numbers too).
func (c *Client) GetIssue(ctx context.Context, number int) (*Issue, error) {
	var issue Issue
	path := "/issues/" + strconv.Itoa(number)
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// GetPullRequest fetches PR-specific fields (requested reviewers, branches).
func (c *Client) GetPullRequest(ctx context.Context, number int) (*PullRequest, error) {
	var pr PullRequest
	path := "/pulls/" + strconv.Itoa(number)
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// ListIssues returns open issues sorted by most recent update. Pull requests
// are excluded via type=issues.
func (c *Client) ListIssues(ctx context.Context, page, limit int) ([]Issue, error) {
	if page < 1 {
		page = 1
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	q := url.Values{}
	q.Set("state", "open")
	q.Set("type", "issues")
	q.Set("sort", "recentupdate")
	q.Set("order", "desc")
	q.Set("page", strconv.Itoa(page))
	q.Set("limit", strconv.Itoa(limit))
	var issues []Issue
	if err := c.do(ctx, http.MethodGet, c.apiURL("/issues", q), nil, &issues); err != nil {
		return nil, err
	}
	return issues, nil
}

// ListPulls returns open pull requests sorted by most recent update.
func (c *Client) ListPulls(ctx context.Context, page, limit int) ([]PullRequest, error) {
	if page < 1 {
		page = 1
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	q := url.Values{}
	q.Set("state", "open")
	q.Set("sort", "recentupdate")
	q.Set("order", "desc")
	q.Set("page", strconv.Itoa(page))
	q.Set("limit", strconv.Itoa(limit))
	var pulls []PullRequest
	if err := c.do(ctx, http.MethodGet, c.apiURL("/pulls", q), nil, &pulls); err != nil {
		return nil, err
	}
	return pulls, nil
}

// ListComments returns conversation comments in ascending ID order.
func (c *Client) ListComments(ctx context.Context, number int) ([]Comment, error) {
	const pageSize = 50
	const maxPages = 10
	var all []Comment
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("page", strconv.Itoa(page))
		var batch []Comment
		path := "/issues/" + strconv.Itoa(number) + "/comments"
		if err := c.do(ctx, http.MethodGet, c.apiURL(path, q), nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < pageSize {
			break
		}
	}
	sortCommentsByID(all)
	return all, nil
}

// CreateComment posts a conversation comment and returns the created object.
func (c *Client) CreateComment(ctx context.Context, number int, body string) (*Comment, error) {
	var created Comment
	path := "/issues/" + strconv.Itoa(number) + "/comments"
	if err := c.do(ctx, http.MethodPost, c.apiURL(path, nil), map[string]string{"body": body}, &created); err != nil {
		return nil, err
	}
	return &created, nil
}

// FindOpenPullRequest finds an open pull request whose head and base branch
// match. An empty base matches any base. It returns (nil, nil) when none match.
func (c *Client) FindOpenPullRequest(ctx context.Context, head, base string) (*PullRequest, error) {
	const pageSize = 50
	const maxPages = 10
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		q.Set("state", "open")
		q.Set("sort", "recentupdate")
		q.Set("order", "desc")
		q.Set("page", strconv.Itoa(page))
		q.Set("limit", strconv.Itoa(pageSize))
		var batch []PullRequest
		if err := c.do(ctx, http.MethodGet, c.apiURL("/pulls", q), nil, &batch); err != nil {
			return nil, err
		}
		for i := range batch {
			pr := &batch[i]
			if pr.Head.Ref != head {
				continue
			}
			if base != "" && pr.Base.Ref != base {
				continue
			}
			return pr, nil
		}
		if len(batch) < pageSize {
			break
		}
	}
	return nil, nil
}

// CreatePullRequest opens a pull request from head to base.
func (c *Client) CreatePullRequest(ctx context.Context, title, body, head, base string) (*PullRequest, error) {
	in := map[string]string{"title": title, "body": body, "head": head, "base": base}
	var out PullRequest
	if err := c.do(ctx, http.MethodPost, c.apiURL("/pulls", nil), in, &out); err != nil {
		return nil, err
	}
	if out.Number == 0 {
		return nil, errors.New("create pull request: response has no number")
	}
	if out.HTMLURL == "" {
		out.HTMLURL = fmt.Sprintf("%s/%s/%s/pulls/%d", c.baseURL, c.owner, c.repo, out.Number)
	}
	return &out, nil
}

// GetPullDiff returns the unified diff of a pull request (may be empty).
func (c *Client) GetPullDiff(ctx context.Context, number int) (string, error) {
	fullURL := c.apiURL("/pulls/"+strconv.Itoa(number)+".diff", nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return "", err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &HTTPError{Method: http.MethodGet, Path: req.URL.Path + ".diff", Status: resp.StatusCode, Body: truncate(strings.TrimSpace(string(data)), 300)}
	}
	return string(data), nil
}

func sortCommentsByID(comments []Comment) {
	for i := 1; i < len(comments); i++ {
		for j := i; j > 0 && comments[j-1].ID > comments[j].ID; j-- {
			comments[j-1], comments[j] = comments[j], comments[j-1]
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
