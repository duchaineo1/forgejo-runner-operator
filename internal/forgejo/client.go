// Package forgejo is a small client for the Forgejo Actions runner API
// (Forgejo >= 15): listing waiting jobs, and registering, listing and
// deleting runners at one scope.
package forgejo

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
)

// ScopeKind mirrors the API's four runner scopes.
type ScopeKind string

// Runner scopes.
const (
	ScopeInstance     ScopeKind = "Instance"
	ScopeOrganization ScopeKind = "Organization"
	ScopeUser         ScopeKind = "User"
	ScopeRepository   ScopeKind = "Repository"
)

// Scope picks the API path prefix runners are managed under.
type Scope struct {
	Kind       ScopeKind
	Owner      string
	Repository string
}

// path returns the scope's "…/actions/runners" path, relative to /api/v1.
func (s Scope) path() (string, error) {
	switch s.Kind {
	case ScopeInstance:
		return "/admin/actions/runners", nil
	case ScopeUser:
		return "/user/actions/runners", nil
	case ScopeOrganization:
		if s.Owner == "" {
			return "", errors.New("organization scope needs an owner")
		}
		return "/orgs/" + url.PathEscape(s.Owner) + "/actions/runners", nil
	case ScopeRepository:
		if s.Owner == "" || s.Repository == "" {
			return "", errors.New("repository scope needs an owner and a repository")
		}
		return "/repos/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repository) + "/actions/runners", nil
	}
	return "", fmt.Errorf("unknown scope kind %q", s.Kind)
}

// Job is an active (waiting or running) job, as /actions/runners/jobs returns it.
type Job struct {
	ID      int64    `json:"id"`
	Attempt int64    `json:"attempt"`
	Handle  string   `json:"handle"`
	RepoID  int64    `json:"repo_id"`
	OwnerID int64    `json:"owner_id"`
	Name    string   `json:"name"`
	Needs   []string `json:"needs"`
	RunsOn  []string `json:"runs_on"`
	TaskID  int64    `json:"task_id"`
	Status  string   `json:"status"`
}

// JobStatusWaiting is the status of a job no runner has taken yet.
const JobStatusWaiting = "waiting"

// Runner is a registered runner.
type Runner struct {
	ID          int64    `json:"id"`
	UUID        string   `json:"uuid"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Ephemeral   bool     `json:"ephemeral"`
	Labels      []string `json:"labels"`
	OwnerID     int64    `json:"owner_id"`
	RepoID      int64    `json:"repo_id"`
	Status      string   `json:"status"` // offline, idle or active
	Version     string   `json:"version"`
}

// Registration is what registering a runner returns. Token is a secret.
type Registration struct {
	ID    int64  `json:"id"`
	UUID  string `json:"uuid"`
	Token string `json:"token"`
}

// APIError is a non-2xx answer from Forgejo.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("forgejo: %s %s: %d %s", e.Method, e.Path, e.StatusCode, e.Body)
}

// IsNotFound reports whether err is a 404 from Forgejo.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// Observer is told about every API call: its operation (list_jobs,
// register_runner, …), the HTTP status code (0 when no answer came), and how
// long it took.
type Observer func(operation string, code int, d time.Duration)

// Client talks to one Forgejo instance with one token.
type Client struct {
	baseURL  string // instance URL + /api/v1, no trailing slash
	token    string
	http     *http.Client
	observer Observer
}

// SetObserver makes the client report every API call to o.
func (c *Client) SetObserver(o Observer) {
	c.observer = o
}

// NewClient returns a client for the instance at instanceURL. httpClient may
// be nil; pass one to set a custom CA bundle or transport.
func NewClient(instanceURL, token string, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(instanceURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("forgejo: invalid instance URL %q", instanceURL)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(u.String(), "/") + "/api/v1",
		token:   token,
		http:    httpClient,
	}, nil
}

// ListJobs returns the scope's active jobs. With labels set, Forgejo only
// returns jobs whose every runs-on label is in labels.
func (c *Client) ListJobs(ctx context.Context, scope Scope, labels []string) ([]Job, error) {
	p, err := scope.path()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if len(labels) > 0 {
		q.Set("labels", strings.Join(labels, ","))
	}
	var jobs []Job
	err = c.do(ctx, "list_jobs", http.MethodGet, p+"/jobs", q, nil, &jobs)
	return jobs, err
}

// RegisterRunner registers a runner. Ephemeral runners are deleted by
// Forgejo once they finish a job.
func (c *Client) RegisterRunner(
	ctx context.Context, scope Scope, name, description string, ephemeral bool,
) (*Registration, error) {
	p, err := scope.path()
	if err != nil {
		return nil, err
	}
	body := map[string]any{"name": name, "description": description, "ephemeral": ephemeral}
	var reg Registration
	if err := c.do(ctx, "register_runner", http.MethodPost, p, nil, body, &reg); err != nil {
		return nil, err
	}
	return &reg, nil
}

// ListRunners returns the runners registered at exactly this scope (not
// the ones inherited from parent scopes), following pagination.
func (c *Client) ListRunners(ctx context.Context, scope Scope) ([]Runner, error) {
	p, err := scope.path()
	if err != nil {
		return nil, err
	}
	const limit = 50
	var all []Runner
	for page := 1; ; page++ {
		q := url.Values{
			"visible": {"false"},
			"page":    {strconv.Itoa(page)},
			"limit":   {strconv.Itoa(limit)},
		}
		var batch []Runner
		if err := c.do(ctx, "list_runners", http.MethodGet, p, q, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < limit {
			return all, nil
		}
	}
}

// GetRunner returns one runner. A deleted runner is a NotFound error.
func (c *Client) GetRunner(ctx context.Context, scope Scope, id int64) (*Runner, error) {
	p, err := scope.path()
	if err != nil {
		return nil, err
	}
	var r Runner
	if err := c.do(ctx, "get_runner", http.MethodGet, p+"/"+strconv.FormatInt(id, 10), nil, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// DeleteRunner deletes a runner. Deleting one that is already gone is not
// an error.
func (c *Client) DeleteRunner(ctx context.Context, scope Scope, id int64) error {
	p, err := scope.path()
	if err != nil {
		return err
	}
	err = c.do(ctx, "delete_runner", http.MethodDelete, p+"/"+strconv.FormatInt(id, 10), nil, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) do(ctx context.Context, op, method, path string, query url.Values, in, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	if c.observer != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		c.observer(op, code, time.Since(start))
	}
	if err != nil {
		return fmt.Errorf("forgejo: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &APIError{Method: method, Path: path, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("forgejo: %s %s: decoding response: %w", method, path, err)
	}
	return nil
}
