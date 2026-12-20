package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// stubGitHub answers fixed routes, keyed "METHOD /path", with the shapes of GitHub's REST API (github/rest-api-description, API version 2022-11-28), for the Actions, triage and trigger tests. Anything unrouted is a 404, as GitHub answers.
type stubGitHub struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	calls  []string
	bodies map[string]string
	query  map[string]string
}

func newStub(t *testing.T) *stubGitHub {
	t.Helper()
	s := &stubGitHub{t: t, routes: map[string]http.HandlerFunc{}, bodies: map[string]string{}, query: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	s.json("GET /repos/acme/ci", 200, map[string]any{
		"name": "ci", "full_name": "acme/ci", "owner": map[string]any{"login": "acme"}, "default_branch": "main", "visibility": "public",
	})
	return s
}

func (s *stubGitHub) serve(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.EscapedPath()
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mu.Lock()
	s.calls = append(s.calls, key)
	s.bodies[key] = string(body)
	s.query[key] = r.URL.RawQuery
	h := s.routes[key]
	s.mu.Unlock()
	if h == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}
	h(w, r)
}

func (s *stubGitHub) handle(key string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[key] = h
}

func (s *stubGitHub) json(key string, status int, body any) {
	s.handle(key, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	})
}

func (s *stubGitHub) called(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == key {
			return true
		}
	}
	return false
}

// writes counts the calls that are not reads.
func (s *stubGitHub) writes() int {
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

func (s *stubGitHub) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"owner": "acme", "base_url": s.srv.URL, "token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (s *stubGitHub) engine(t *testing.T, tools map[string]any) *engine {
	t.Helper()
	extra := map[string]any{}
	if tools != nil {
		extra["tools"] = tools
	}
	e, err := newEngine(s.config(extra), "task_run:42")
	require.NoError(t, err)
	return e
}

// stubPlanAndExecute plans, checks the plan wrote nothing, then executes with the plan's precondition.
func stubPlanAndExecute(t *testing.T, s *stubGitHub, e *engine, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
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
