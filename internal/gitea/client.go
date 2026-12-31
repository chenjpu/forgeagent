// Package gitea contains the Gitea webhook normalizer, signature verifier and
// a small REST v1 client used by workers.
package gitea

import (
	"bytes"
	"context"
	"encoding/base64"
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
	PinOrder    int64          `json:"pin_order"`
	IsLocked    bool           `json:"is_locked"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// PullRequest holds the PR-specific fields fetched from the pulls endpoint.
type PullRequest struct {
	ID                 int64      `json:"id"`
	Number             int        `json:"number"`
	Title              string     `json:"title"`
	Body               string     `json:"body"`
	State              string     `json:"state"`
	User               User       `json:"user"`
	Labels             []Label    `json:"labels"`
	Assignees          []User     `json:"assignees"`
	RequestedReviewers []User     `json:"requested_reviewers"`
	HTMLURL            string     `json:"html_url"`
	Merged             bool       `json:"merged"`
	MergedAt           *time.Time `json:"merged_at,omitempty"`
	Mergeable          bool       `json:"mergeable"`
	Draft              bool       `json:"draft"`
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

// Review is a Gitea pull request review (approval, request-changes or note).
type Review struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	Body        string    `json:"body"`
	User        User      `json:"user"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
	CreatedAt   time.Time `json:"created_at"`
	HTMLURL     string    `json:"html_url"`
}

// ReviewComment is one inline pull request review comment.
type ReviewComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      User      `json:"user"`
	CommitID  string    `json:"commit_id"`
	Path      string    `json:"path"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	HTMLURL   string    `json:"html_url"`
}

// PullRequestOptions carries the metadata applied when creating a pull request.
type PullRequestOptions struct {
	Title     string
	Body      string
	Head      string
	Base      string
	Assignees []string
	Reviewers []string
	Labels    []string
}

// MergePullRequestOptions controls a squash merge performed after the worker's
// deterministic guards have verified the current head SHA and confirmations.
type MergePullRequestOptions struct {
	Method       string
	Title        string
	Message      string
	HeadSHA      string
	DeleteBranch bool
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

// CreateIssue creates a repository issue and returns its metadata.
func (c *Client) CreateIssue(ctx context.Context, title, body string) (*Issue, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("create issue: title is required")
	}
	var out Issue
	payload := map[string]any{"title": title, "body": body}
	if err := c.do(ctx, http.MethodPost, c.apiURL("/issues", nil), payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetFileContent reads a text file from the repository at ref (default branch
// when empty). Returns found=false for missing files.
func (c *Client) GetFileContent(ctx context.Context, path, ref string) (string, bool, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	if path == "" {
		return "", false, errors.New("file path is required")
	}
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	q := url.Values{}
	if strings.TrimSpace(ref) != "" {
		q.Set("ref", strings.TrimSpace(ref))
	}
	var out struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Path     string `json:"path"`
	}
	if err := c.do(ctx, http.MethodGet, c.apiURL("/contents/"+strings.Join(segments, "/"), q), nil, &out); err != nil {
		if IsNotFound(err) {
			return "", false, nil
		}
		return "", false, err
	}
	content := out.Content
	if strings.EqualFold(out.Encoding, "base64") {
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content, "\n", ""))
		if err != nil {
			return "", false, err
		}
		content = string(decoded)
	}
	return content, true, nil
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

// EditComment updates an existing issue/PR conversation comment in place.
func (c *Client) EditComment(ctx context.Context, commentID int64, body string) (*Comment, error) {
	if commentID <= 0 {
		return nil, errors.New("edit comment: invalid comment id")
	}
	var updated Comment
	path := "/issues/comments/" + strconv.FormatInt(commentID, 10)
	if err := c.do(ctx, http.MethodPatch, c.apiURL(path, nil), map[string]string{"body": body}, &updated); err != nil {
		return nil, err
	}
	return &updated, nil
}

// DeleteComment removes an issue/PR conversation comment.
func (c *Client) DeleteComment(ctx context.Context, commentID int64) error {
	if commentID <= 0 {
		return errors.New("delete comment: invalid comment id")
	}
	path := "/issues/comments/" + strconv.FormatInt(commentID, 10)
	return c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil)
}

// ListRepoLabels returns all repository labels (for name -> id resolution).
func (c *Client) ListRepoLabels(ctx context.Context) ([]Label, error) {
	const pageSize = 50
	const maxPages = 10
	var all []Label
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("page", strconv.Itoa(page))
		var batch []Label
		if err := c.do(ctx, http.MethodGet, c.apiURL("/labels", q), nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < pageSize {
			break
		}
	}
	return all, nil
}

// CreateLabel creates one repository label.
func (c *Client) CreateLabel(ctx context.Context, name, color, description string) (*Label, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("create label: name is required")
	}
	color = strings.TrimPrefix(strings.TrimSpace(color), "#")
	if color == "" {
		color = "ededed"
	}
	body := map[string]string{"name": name, "color": color}
	if desc := strings.TrimSpace(description); desc != "" {
		body["description"] = desc
	}
	var out Label
	if err := c.do(ctx, http.MethodPost, c.apiURL("/labels", nil), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddLabel adds a label by name to an issue or pull request. It is idempotent
// when the resource already has the label.
func (c *Client) AddLabel(ctx context.Context, number int, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	issue, err := c.GetIssue(ctx, number)
	if err != nil {
		return err
	}
	for _, l := range issue.Labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), name) {
			return nil
		}
	}
	labels, err := c.ListRepoLabels(ctx)
	if err != nil {
		return err
	}
	var id int64
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), name) {
			id = l.ID
			break
		}
	}
	if id == 0 {
		return fmt.Errorf("label %q not found", name)
	}
	path := "/issues/" + strconv.Itoa(number) + "/labels"
	return c.do(ctx, http.MethodPost, c.apiURL(path, nil), map[string]any{"labels": []int64{id}}, nil)
}

// RemoveLabel removes a label by name from an issue or pull request. It is
// idempotent when the resource does not carry the label.
func (c *Client) RemoveLabel(ctx context.Context, number int, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	issue, err := c.GetIssue(ctx, number)
	if err != nil {
		return err
	}
	var id int64
	for _, l := range issue.Labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), name) {
			id = l.ID
			break
		}
	}
	if id == 0 {
		return nil
	}
	path := "/issues/" + strconv.Itoa(number) + "/labels/" + strconv.FormatInt(id, 10)
	return c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil)
}

// UpdateIssueAssignees replaces the assignees list on an issue or pull request.
func (c *Client) UpdateIssueAssignees(ctx context.Context, number int, assignees []string) error {
	if assignees == nil {
		assignees = []string{}
	}
	path := "/issues/" + strconv.Itoa(number)
	return c.do(ctx, http.MethodPatch, c.apiURL(path, nil), map[string]any{"assignees": assignees}, nil)
}

// SetIssueState updates an issue state ("open" or "closed").
func (c *Client) SetIssueState(ctx context.Context, number int, state string) error {
	path := "/issues/" + strconv.Itoa(number)
	return c.do(ctx, http.MethodPatch, c.apiURL(path, nil), map[string]string{"state": state}, nil)
}

// EditIssueBody replaces the body of an issue or pull request.
func (c *Client) EditIssueBody(ctx context.Context, number int, body string) error {
	if number <= 0 {
		return errors.New("edit issue body: invalid number")
	}
	path := "/issues/" + strconv.Itoa(number)
	return c.do(ctx, http.MethodPatch, c.apiURL(path, nil), map[string]string{"body": body}, nil)
}

// ListPinnedIssues returns the repository's pinned issues. Pull requests are
// excluded by the Gitea endpoint.
func (c *Client) ListPinnedIssues(ctx context.Context) ([]Issue, error) {
	var out []Issue
	if err := c.do(ctx, http.MethodGet, c.apiURL("/issues/pinned", nil), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// NewIssuePinsAllowed reports whether the repository still allows pinning new
// issues.
func (c *Client) NewIssuePinsAllowed(ctx context.Context) (bool, error) {
	var out struct {
		Issues       bool `json:"issues"`
		PullRequests bool `json:"pull_requests"`
	}
	if err := c.do(ctx, http.MethodGet, c.apiURL("/new_pin_allowed", nil), nil, &out); err != nil {
		return false, err
	}
	return out.Issues, nil
}

// PinIssue pins an issue in the repository.
func (c *Client) PinIssue(ctx context.Context, number int) error {
	if number <= 0 {
		return errors.New("pin issue: invalid number")
	}
	path := "/issues/" + strconv.Itoa(number) + "/pin"
	return c.do(ctx, http.MethodPost, c.apiURL(path, nil), nil, nil)
}

// UnpinIssue removes an issue's pin.
func (c *Client) UnpinIssue(ctx context.Context, number int) error {
	if number <= 0 {
		return errors.New("unpin issue: invalid number")
	}
	path := "/issues/" + strconv.Itoa(number) + "/pin"
	return c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil)
}

// MoveIssuePin moves a pinned issue to the given position.
func (c *Client) MoveIssuePin(ctx context.Context, number, position int) error {
	if number <= 0 || position < 0 {
		return errors.New("move issue pin: invalid number or position")
	}
	path := "/issues/" + strconv.Itoa(number) + "/pin/" + strconv.Itoa(position)
	return c.do(ctx, http.MethodPatch, c.apiURL(path, nil), nil, nil)
}

// LockIssue locks an issue conversation so users without repository write
// access cannot comment or reply. reason may be empty or a Gitea lock reason
// such as "resolved", "off-topic", "too heated" or "spam".
func (c *Client) LockIssue(ctx context.Context, number int, reason string) error {
	if number <= 0 {
		return errors.New("lock issue: invalid number")
	}
	body := map[string]string{}
	if r := strings.TrimSpace(reason); r != "" {
		body["lock_reason"] = r
	}
	path := "/issues/" + strconv.Itoa(number) + "/lock"
	return c.do(ctx, http.MethodPut, c.apiURL(path, nil), body, nil)
}

// UnlockIssue unlocks an issue conversation.
func (c *Client) UnlockIssue(ctx context.Context, number int) error {
	if number <= 0 {
		return errors.New("unlock issue: invalid number")
	}
	path := "/issues/" + strconv.Itoa(number) + "/lock"
	return c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil)
}

// CollaboratorPermission returns the effective repository permission for a
// user (owner/admin/write/read/none). A 404 means the user is not a
// collaborator and is returned as "none" without error.
func (c *Client) CollaboratorPermission(ctx context.Context, username string) (string, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return "none", nil
	}
	var out struct {
		Permission string `json:"permission"`
	}
	path := "/collaborators/" + url.PathEscape(username) + "/permission"
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &out); err != nil {
		if IsNotFound(err) {
			return "none", nil
		}
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(out.Permission)), nil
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

// FindOpenPullRequestBySHA finds an open pull request whose current head
// commit matches sha. It returns (nil, nil) when no open PR matches.
func (c *Client) FindOpenPullRequestBySHA(ctx context.Context, sha string) (*PullRequest, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return nil, errors.New("find pull request by sha: commit sha is empty")
	}
	const pageSize = 50
	const maxPages = 10
	for page := 1; page <= maxPages; page++ {
		batch, err := c.ListPulls(ctx, page, pageSize)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			if strings.EqualFold(strings.TrimSpace(batch[i].Head.SHA), sha) {
				return &batch[i], nil
			}
		}
		if len(batch) < pageSize {
			break
		}
	}
	return nil, nil
}

// CreatePullRequest opens a pull request from head to base.
func (c *Client) CreatePullRequest(ctx context.Context, title, body, head, base string) (*PullRequest, error) {
	return c.CreatePullRequestWithOptions(ctx, PullRequestOptions{Title: title, Body: body, Head: head, Base: base})
}

// CreatePullRequestWithOptions creates a pull request with optional assignees,
// labels and requested reviewers. Label names are resolved to repository IDs;
// requested reviewers are applied with the dedicated Gitea endpoint.
func (c *Client) CreatePullRequestWithOptions(ctx context.Context, opts PullRequestOptions) (*PullRequest, error) {
	in := map[string]any{"title": opts.Title, "body": opts.Body, "head": opts.Head, "base": opts.Base}
	if len(opts.Assignees) > 0 {
		in["assignees"] = opts.Assignees
	}
	if len(opts.Labels) > 0 {
		labels, err := c.ListRepoLabels(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(opts.Labels))
		for _, want := range opts.Labels {
			want = strings.TrimSpace(want)
			if want == "" {
				continue
			}
			for _, l := range labels {
				if strings.EqualFold(strings.TrimSpace(l.Name), want) {
					ids = append(ids, l.ID)
					break
				}
			}
		}
		if len(ids) > 0 {
			in["labels"] = ids
		}
	}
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
	if len(opts.Reviewers) > 0 {
		if err := c.RequestReviewers(ctx, out.Number, opts.Reviewers); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

// RequestReviewers asks one or more users to review a pull request.
func (c *Client) RequestReviewers(ctx context.Context, number int, reviewers []string) error {
	if len(reviewers) == 0 {
		return nil
	}
	path := "/pulls/" + strconv.Itoa(number) + "/requested_reviewers"
	return c.do(ctx, http.MethodPost, c.apiURL(path, nil), map[string]any{"reviewers": reviewers}, nil)
}

// ListPullReviews returns all reviews for a pull request in ascending ID order.
func (c *Client) ListPullReviews(ctx context.Context, number int) ([]Review, error) {
	const pageSize = 50
	const maxPages = 10
	var all []Review
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("page", strconv.Itoa(page))
		var batch []Review
		path := "/pulls/" + strconv.Itoa(number) + "/reviews"
		if err := c.do(ctx, http.MethodGet, c.apiURL(path, q), nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < pageSize {
			break
		}
	}
	return all, nil
}

// ListPullReviewComments returns inline comments for one pull request review.
func (c *Client) ListPullReviewComments(ctx context.Context, number int, reviewID int64) ([]ReviewComment, error) {
	const pageSize = 50
	const maxPages = 10
	var all []ReviewComment
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("page", strconv.Itoa(page))
		var batch []ReviewComment
		path := "/pulls/" + strconv.Itoa(number) + "/reviews/" + strconv.FormatInt(reviewID, 10) + "/comments"
		if err := c.do(ctx, http.MethodGet, c.apiURL(path, q), nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < pageSize {
			break
		}
	}
	return all, nil
}

// MergePullRequest executes a guarded merge. HeadSHA is sent as the Gitea
// head_commit_id so the server also rejects stale merges.
func (c *Client) MergePullRequest(ctx context.Context, number int, opts MergePullRequestOptions) error {
	method := strings.TrimSpace(opts.Method)
	if method == "" {
		method = "squash"
	}
	in := map[string]any{
		"Do":                        method,
		"delete_branch_after_merge": opts.DeleteBranch,
		"merge_when_checks_succeed": false,
	}
	if strings.TrimSpace(opts.Title) != "" {
		in["merge_title_field"] = strings.TrimSpace(opts.Title)
	}
	if strings.TrimSpace(opts.Message) != "" {
		in["merge_message_field"] = strings.TrimSpace(opts.Message)
	}
	if strings.TrimSpace(opts.HeadSHA) != "" {
		in["head_commit_id"] = strings.TrimSpace(opts.HeadSHA)
	}
	path := "/pulls/" + strconv.Itoa(number) + "/merge"
	return c.do(ctx, http.MethodPost, c.apiURL(path, nil), in, nil)
}

// DeleteBranch removes a branch from the repository. A missing branch is
// treated as already deleted when ignoreMissing is true.
func (c *Client) DeleteBranch(ctx context.Context, branch string, ignoreMissing bool) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil
	}
	segs := strings.Split(branch, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	path := "/branches/" + strings.Join(segs, "/")
	if err := c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil); err != nil {
		if ignoreMissing && IsNotFound(err) {
			return nil
		}
		return err
	}
	return nil
}

// CommitTime returns the committer/author timestamp of a commit when the Gitea
// API exposes it. Different Gitea versions wrap the identity fields
// differently, so the response is parsed defensively and an unknown shape
// returns a zero time with no error.
func (c *Client) CommitTime(ctx context.Context, sha string) (time.Time, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return time.Time{}, errors.New("commit time: commit sha is empty")
	}
	var raw map[string]any
	path := "/git/commits/" + url.PathEscape(sha)
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &raw); err != nil {
		return time.Time{}, err
	}
	candidates := []string{
		"committer.date", "committer.time", "author.date", "author.time",
		"commit.committer.date", "commit.committer.time", "commit.author.date", "commit.author.time",
		"created", "date",
	}
	for _, key := range candidates {
		if ts := lookupPathString(raw, key); ts != "" {
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05 -0700 MST"} {
				if t, err := time.Parse(layout, ts); err == nil {
					return t.UTC(), nil
				}
			}
		}
	}
	return time.Time{}, nil
}

func lookupPathString(m map[string]any, path string) string {
	parts := strings.Split(path, ".")
	var cur any = m
	for _, p := range parts {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur, ok = obj[p]
		if !ok {
			cur = obj[strings.ToUpper(p[:1])+p[1:]]
		}
	}
	s, _ := cur.(string)
	return strings.TrimSpace(s)
}

// CombinedStatus returns the combined commit status state for a commit SHA
// (for example "success", "pending", "failure", "error").
func (c *Client) CombinedStatus(ctx context.Context, sha string) (string, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return "", errors.New("combined status: commit sha is empty")
	}
	var out struct {
		State string `json:"state"`
	}
	path := "/commits/" + url.PathEscape(sha) + "/status"
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &out); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(out.State)), nil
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
