package main_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const connID = "44444444-4444-4444-8444-444444444444"

// TestToolsOverTheWire runs a read tool and a write tool through the built binary, over the protocol Marmot uses, against a minimal fake of the Airbyte API.
func TestToolsOverTheWire(t *testing.T) {
	var mu sync.Mutex
	status := "active"
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer static" {
			http.Error(w, "unauthorised", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobId": 7, "status": "failed", "jobType": "sync", "startTime": "2026-12-01T00:00:00Z", "connectionId": connID})
		case r.URL.Path == "/connections/"+connID:
			if r.Method == http.MethodPatch {
				writes = append(writes, r.Method+" "+r.URL.Path)
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				status = body["status"]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"connectionId": connID, "name": "c", "workspaceId": "11111111-1111-4111-8111-111111111111", "status": status})
		default:
			http.Error(w, "not served", 599)
		}
	}))
	defer srv.Close()

	bin := plugintest.Build(t, ".")
	config := pluginsdk.RawConfig{"api_url": srv.URL, "api_token": "static", "tools": map[string]any{"connections": []any{connID}}}
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	read, err := bin.ExecuteTool(ctx, config, pluginsdk.ToolRequest{Tool: "get_job", Params: map[string]any{"job_id": 7}, Identity: "user:alice", Origin: "task_run:1"})
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(read.Output), `"status":"failed"`), string(read.Output))

	r := pluginsdk.ToolRequest{Tool: "disable_connection", Params: map[string]any{"connection_id": connID}, Identity: "user:alice", Origin: "task_run:1"}
	plan, err := bin.PlanTool(ctx, config, r)
	require.NoError(t, err)
	assert.Empty(t, writes, "planning writes nothing")
	r.Precondition = plan.Precondition
	result, err := bin.ExecuteTool(ctx, config, r)
	require.NoError(t, err)
	assert.Equal(t, []string{"PATCH /connections/" + connID}, writes)
	assert.Equal(t, "inactive", status)
	require.NotNil(t, result.Undo)
	assert.Equal(t, "enable_connection", result.Undo.Tool)
}
