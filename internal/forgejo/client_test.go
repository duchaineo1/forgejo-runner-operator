package forgejo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL+"/", "secret-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestScopePath(t *testing.T) {
	cases := []struct {
		scope   Scope
		want    string
		wantErr bool
	}{
		{Scope{Kind: ScopeInstance}, "/admin/actions/runners", false},
		{Scope{Kind: ScopeUser}, "/user/actions/runners", false},
		{Scope{Kind: ScopeOrganization, Owner: "infra"}, "/orgs/infra/actions/runners", false},
		{Scope{Kind: ScopeRepository, Owner: "infra", Repository: "k8s configs"}, "/repos/infra/k8s%20configs/actions/runners", false},
		{Scope{Kind: ScopeOrganization}, "", true},
		{Scope{Kind: ScopeRepository, Owner: "infra"}, "", true},
		{Scope{Kind: "Galaxy"}, "", true},
	}
	for _, tc := range cases {
		got, err := tc.scope.path()
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%+v: got %q, %v; want %q, err=%v", tc.scope, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestListJobs(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/orgs/infra/actions/runners/jobs" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("labels"); got != "docker,ubuntu-latest" {
			t.Errorf("labels = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "token secret-token" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = fmt.Fprint(w, `[{"id":982,"attempt":1,"handle":"33ba7d51","repo_id":1,"owner_id":1,`+
			`"name":"build","needs":null,"runs_on":["docker"],"task_id":0,"status":"waiting"}]`)
	})
	jobs, err := c.ListJobs(context.Background(), Scope{Kind: ScopeOrganization, Owner: "infra"},
		[]string{"docker", "ubuntu-latest"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Handle != "33ba7d51" || jobs[0].Status != JobStatusWaiting || jobs[0].RunsOn[0] != "docker" {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestRegisterRunner(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/actions/runners" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["name"] != "linux-abc12" || body["ephemeral"] != true {
			t.Errorf("body = %v", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":5,"uuid":"d4637a60","token":"e1f3"}`)
	})
	reg, err := c.RegisterRunner(context.Background(), Scope{Kind: ScopeInstance}, "linux-abc12", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if reg.ID != 5 || reg.UUID != "d4637a60" || reg.Token != "e1f3" {
		t.Fatalf("reg = %+v", reg)
	}
}

func TestListRunnersPaginates(t *testing.T) {
	const total = 73
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("visible") != "false" {
			t.Errorf("visible = %q", q.Get("visible"))
		}
		page, _ := strconv.Atoi(q.Get("page"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		var out []Runner
		for i := (page - 1) * limit; i < min(page*limit, total); i++ {
			out = append(out, Runner{ID: int64(i)})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	runners, err := c.ListRunners(context.Background(), Scope{Kind: ScopeUser})
	if err != nil {
		t.Fatal(err)
	}
	if len(runners) != total {
		t.Fatalf("got %d runners, want %d", len(runners), total)
	}
}

func TestDeleteRunnerIgnoresNotFound(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/repos/a/b/actions/runners/7" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		http.NotFound(w, r)
	})
	if err := c.DeleteRunner(context.Background(), Scope{Kind: ScopeRepository, Owner: "a", Repository: "b"}, 7); err != nil {
		t.Fatal(err)
	}
}

func TestAPIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"token does not have required scope"}`, http.StatusForbidden)
	})
	_, err := c.GetRunner(context.Background(), Scope{Kind: ScopeInstance}, 1)
	if err == nil || IsNotFound(err) {
		t.Fatalf("err = %v", err)
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("err = %#v", err)
	}
}

func TestNewClientRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "git.example.com", "ftp://git.example.com", "https://"} {
		if _, err := NewClient(u, "t", nil); err == nil {
			t.Errorf("NewClient(%q) succeeded", u)
		}
	}
}

func TestObserver(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	type call struct {
		op   string
		code int
	}
	var calls []call
	c.SetObserver(func(op string, code int, _ time.Duration) {
		calls = append(calls, call{op, code})
	})
	_, _ = c.GetRunner(context.Background(), Scope{Kind: ScopeInstance}, 1)
	_ = c.DeleteRunner(context.Background(), Scope{Kind: ScopeInstance}, 1)

	// An unreachable server is reported with code 0.
	down, err := NewClient("http://127.0.0.1:1", "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	down.SetObserver(func(op string, code int, _ time.Duration) {
		calls = append(calls, call{op, code})
	})
	_, _ = down.ListJobs(context.Background(), Scope{Kind: ScopeInstance}, nil)

	want := []call{{"get_runner", 404}, {"delete_runner", 404}, {"list_jobs", 0}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}
