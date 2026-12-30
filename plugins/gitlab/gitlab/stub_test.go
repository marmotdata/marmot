package gitlab

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// stubGitLab answers fixed routes, keyed "METHOD /escaped/path" under
// /api/v4, with the shapes of GitLab's REST API v4 (docs.gitlab.com/api:
// projects, issues, notes, merge requests, pipelines, jobs, branches,
// tags, users), for the tool and trigger tests. Anything unrouted is a
// 404, as GitLab answers.
type stubGitLab struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	calls  []string
	bodies map[string]string
	query  map[string]string
}

const stubProject = `{"id": 7, "path_with_namespace": "acme/data/pipelines", "default_branch": "main", "archived": false, "visibility": "internal", "repository_access_level": "enabled", "merge_requests_access_level": "enabled", "issues_access_level": "enabled", "builds_access_level": "enabled", "web_url": "https://gitlab.example.com/acme/data/pipelines", "namespace": {"id": 2, "kind": "group", "full_path": "acme/data"}}`

func newStub(t *testing.T) *stubGitLab {
	t.Helper()
	s := &stubGitLab{t: t, routes: map[string]http.HandlerFunc{}, bodies: map[string]string{}, query: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	s.raw("GET /api/v4/projects/acme%2Fdata%2Fpipelines", 200, stubProject)
	return s
}

func (s *stubGitLab) serve(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.EscapedPath()
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mu.Lock()
	s.calls = append(s.calls, key)
	s.bodies[key] = string(body)
	s.query[key] = r.URL.RawQuery
	h := s.routes[key]
	s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if h == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"404 Not Found"}`))
		return
	}
	h(w, r)
}

func (s *stubGitLab) handle(key string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[key] = h
}

func (s *stubGitLab) raw(key string, status int, body string) {
	s.handle(key, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func (s *stubGitLab) called(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == key {
			return true
		}
	}
	return false
}

func (s *stubGitLab) body(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[key]
}

// writes counts the calls that are not reads.
func (s *stubGitLab) writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if !strings.HasPrefix(c, "GET ") {
			n++
		}
	}
	return n
}

func (s *stubGitLab) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"instance_url": s.srv.URL, "token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

var allowAll = map[string]any{"projects": []any{"acme/data/pipelines"}, "pipeline_refs": []any{"main"}, "pipeline_variables": []any{"DEPLOY_ENV"}}

func (s *stubGitLab) engine(t *testing.T, tools map[string]any) *engine {
	t.Helper()
	extra := map[string]any{"marmot_url": "https://marmot.example.com"}
	if tools != nil {
		extra["tools"] = tools
	}
	e, err := newEngine(s.config(extra), "task_run:0f8e2d7a-1b2c-4d5e-8f90-123456789abc")
	require.NoError(t, err)
	return e
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:0f8e2d7a-1b2c-4d5e-8f90-123456789abc"}
}

// planAndExecute plans, checks the plan wrote nothing, then executes with
// the plan's precondition.
func planAndExecute(t *testing.T, s *stubGitLab, e *engine, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	before := s.writes()
	plan, err := e.Plan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, before, s.writes(), "a plan must write nothing")
	require.NotEmpty(t, plan.Precondition)
	req.Precondition = plan.Precondition
	result, err := e.Execute(context.Background(), req)
	require.NoError(t, err)
	return plan, result
}
