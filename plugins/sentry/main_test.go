package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "sentry", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 10)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "sntrys_abc", "url": "https://de.sentry.io"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "sntrys_abc", "url": "http://sentry.example.com"})
	assert.Error(t, err)
}

// TestToolsOverTheWire plans and executes a write and runs a read through the built binary against a small TLS fake, so the SDK's request checks and parameter handling sit between the caller and the plugin as they do in Marmot.
func TestToolsOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	var mu sync.Mutex
	issue := map[string]any{"id": "42", "shortId": "CHECKOUT-42", "title": "ZeroDivisionError", "status": "unresolved", "substatus": "ongoing", "level": "error", "count": "3",
		"statusDetails": map[string]any{}, "assignedTo": nil, "project": map[string]any{"id": "101", "slug": "checkout"}}
	var writes []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sntrys_wire" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/0/organizations/acme/issues/42/":
		case "PUT /api/0/organizations/acme/issues/42/":
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			issue["status"] = body["status"]
			writes = append(writes, r.URL.Path)
		case "GET /api/0/organizations/acme/issues/42/events/latest/":
			w.WriteHeader(http.StatusNotFound)
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(issue)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	t.Setenv("SSL_CERT_FILE", ca)

	ctx := context.Background()
	bin := plugintest.Build(t, ".")
	cfg := pluginsdk.RawConfig{"url": srv.URL, "token": "sntrys_wire", "tools": map[string]any{"projects": []any{"acme/checkout"}}}
	req := pluginsdk.ToolRequest{Tool: "resolve_issue", Params: map[string]any{"organization": "acme", "issue_id": "42"}, Identity: "user:ops@example.com", Origin: "task_run:wire-1"}

	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.Equal(t, "unresolved/ongoing/none/", plan.Precondition)
	req.Precondition = plan.Precondition
	result, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, "unresolve_issue", result.Undo.Tool)
	assert.Equal(t, []string{"/api/0/organizations/acme/issues/42/"}, writes)

	read, err := bin.ExecuteTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "get_issue", Params: map[string]any{"organization": "acme", "issue_id": "42"}, Identity: "user:ops@example.com", Origin: "task_run:wire-1"})
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"status":"resolved"`)

	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "resolve_issue", Params: map[string]any{"organization": "acme", "issue_id": "42; DROP"}, Identity: "user:ops@example.com", Origin: "task_run:wire-1"})
	assert.Error(t, err, "the SDK refuses a parameter outside its pattern before the plugin sees it")
}
