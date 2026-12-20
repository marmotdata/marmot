package argo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	wfToken = "wf-token"
	cdToken = "cd-token"
)

// route is one answer of the fake: a method, a path and the query values it requires, and the body file in testdata or inline JSON.
type route struct {
	Method string
	Path   string
	Query  map[string]string
	File   string
	Body   string
	Status int
}

type call struct {
	Method string
	Path   string
	Query  map[string][]string
	Body   map[string]any
}

// fake serves the Argo Workflows and Argo CD APIs from testdata, checking the bearer token each server expects. Later routes win over earlier ones.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes []route
	log    []call
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t}
	f.routes = []route{
		{Method: http.MethodGet, Path: "/wf/api/v1/workflow-templates/data", File: "workflow-templates-data.json"},
		{Method: http.MethodGet, Path: "/wf/api/v1/cluster-workflow-templates", File: "cluster-workflow-templates.json"},
		{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/data", File: "cron-workflows-data.json"},
		{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelWorkflowTemplate}, File: "workflows-from-templates-data.json"},
		{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelClusterWorkflowTemplate}, File: "workflows-from-cluster-templates-data.json"},
		{Method: http.MethodGet, Path: "/cd/api/v1/applications", File: "applications.json"},
		{Method: http.MethodGet, Path: "/cd/api/v1/projects", File: "projects.json"},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) override(r route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, r)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	want := "Bearer " + wfToken
	if len(r.URL.Path) >= 3 && r.URL.Path[:3] == "/cd" {
		want = "Bearer " + cdToken
	}
	if r.Header.Get("Authorization") != want {
		http.Error(w, `{"code":16,"message":"token not valid"}`, http.StatusUnauthorized)
		return
	}
	c := call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query()}
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		_ = json.Unmarshal(data, &c.Body)
	}
	f.mu.Lock()
	f.log = append(f.log, c)
	routes := append([]route(nil), f.routes...)
	f.mu.Unlock()

	for i := len(routes) - 1; i >= 0; i-- {
		rt := routes[i]
		if rt.Method != r.Method || rt.Path != r.URL.Path {
			continue
		}
		ok := true
		for k, v := range rt.Query {
			if r.URL.Query().Get(k) != v {
				ok = false
			}
		}
		if !ok {
			continue
		}
		body := []byte(rt.Body)
		if rt.File != "" {
			var err error
			if body, err = os.ReadFile(filepath.Join("testdata", rt.File)); err != nil {
				f.t.Errorf("reading %s: %v", rt.File, err)
			}
		}
		status := rt.Status
		if status == 0 {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	f.t.Errorf("fake has no route for %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
	http.Error(w, `{"code":5,"message":"not found"}`, http.StatusNotFound)
}

func (f *fake) calls(method, path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.log {
		if c.Method == method && c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// config is a pipeline config reading both servers of the fake, with extra settings on top.
func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{
		"workflows_url":   f.srv.URL + "/wf",
		"workflows_token": wfToken,
		"argocd_url":      f.srv.URL + "/cd",
		"argocd_token":    cdToken,
		"namespaces":      []any{"data"},
		"zone":            "test",
		"cluster_zones":   map[string]any{"https://kubernetes.default.svc": "k8s", "in-cluster": "k8s"},
		"git_zones":       map[string]any{"github.com": "git", "gitlab.com": "git"},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func mustRead(file string) []byte {
	data, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		panic(err)
	}
	return data
}
