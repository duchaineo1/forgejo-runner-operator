package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"

	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

// fakeForgejo is an in-memory Forgejo runner API for one instance-scope token.
type fakeForgejo struct {
	*httptest.Server

	mu      sync.Mutex
	nextID  int64
	runners map[int64]*forgejo.Runner
	deleted []int64
	jobs    []forgejo.Job
	// failRegister makes registration answer 500.
	failRegister bool
	// forbid makes every request answer 403, like a token that doesn't own the scope.
	forbid bool
}

func newFakeForgejo() *fakeForgejo {
	f := &fakeForgejo{runners: map[int64]*forgejo.Runner{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

const fakeRunnersPath = "/api/v1/admin/actions/runners"

func (f *fakeForgejo) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "token test-token" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if f.forbid {
		http.Error(w, `{"message":"user should be the owner of the repo"}`, http.StatusForbidden)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, fakeRunnersPath)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case rest == "/jobs" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, f.jobs)
	case rest == "" && r.Method == http.MethodPost:
		if f.failRegister {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var body struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Ephemeral   bool   `json:"ephemeral"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.nextID++
		id := f.nextID
		f.runners[id] = &forgejo.Runner{
			ID: id, UUID: fmt.Sprintf("uuid-%d", id), Name: body.Name,
			Description: body.Description, Ephemeral: body.Ephemeral, Status: "offline",
		}
		writeJSON(w, http.StatusCreated, forgejo.Registration{ID: id, UUID: fmt.Sprintf("uuid-%d", id), Token: fmt.Sprintf("token-%d", id)})
	case rest == "" && r.Method == http.MethodGet:
		out := []forgejo.Runner{}
		if r.URL.Query().Get("page") == "1" {
			for _, rn := range f.runners {
				out = append(out, *rn)
			}
		}
		writeJSON(w, http.StatusOK, out)
	default:
		id, err := strconv.ParseInt(strings.TrimPrefix(rest, "/"), 10, 64)
		rn, found := f.runners[id]
		if err != nil || !found {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, rn)
		case http.MethodDelete:
			delete(f.runners, id)
			f.deleted = append(f.deleted, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeForgejo) runner(id int64) (forgejo.Runner, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rn, ok := f.runners[id]
	if !ok {
		return forgejo.Runner{}, false
	}
	return *rn, true
}

func (f *fakeForgejo) setRunnerStatus(id int64, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rn, ok := f.runners[id]; ok {
		rn.Status = status
	}
}

func (f *fakeForgejo) wasDeleted(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deleted {
		if d == id {
			return true
		}
	}
	return false
}

func (f *fakeForgejo) registered() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return int(f.nextID)
}

func (f *fakeForgejo) setJobs(jobs ...forgejo.Job) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = jobs
}

func (f *fakeForgejo) setForbid(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forbid = v
}

// addRunner registers a runner directly, as if someone else (or a crashed
// operator) had.
func (f *fakeForgejo) addRunner(name, description string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.runners[f.nextID] = &forgejo.Runner{ID: f.nextID, Name: name, Description: description, Ephemeral: true, Status: "idle"}
	return f.nextID
}
