package snowflake_test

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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// These tests run the compiled plugin over the gRPC protocol Marmot uses, so the manifest checks Serve makes before a tool reaches the plugin, and the codes errors cross the wire with, are covered too.

func answer(w http.ResponseWriter, cols []string, rows ...[]string) {
	rowType := make([]map[string]any, len(cols))
	for i, c := range cols {
		rowType[i] = map[string]any{"name": c, "type": "text"}
	}
	if rows == nil {
		rows = [][]string{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"statementHandle":   "h",
		"resultSetMetaData": map[string]any{"rowType": rowType, "partitionInfo": []map[string]any{{"rowCount": len(rows)}}},
		"data":              rows,
	})
}

func TestBinaryToolRoundTrip(t *testing.T) {
	var mu sync.Mutex
	state := "STARTED"
	var statements []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Statement string `json:"statement"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		statements = append(statements, body.Statement)
		switch {
		case strings.Contains(body.Statement, "marmot:show_warehouse"):
			answer(w, []string{"name", "state", "size"}, []string{"ETL_WH", state, "X-Small"})
		case strings.Contains(body.Statement, "marmot:suspend_warehouse"):
			state = "SUSPENDED"
			answer(w, []string{"status"}, []string{"ok"})
		default:
			answer(w, []string{"name"})
		}
	}))
	defer srv.Close()

	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	cfg := pluginsdk.RawConfig{"account": "myorg-test", "token": "pat", "url": srv.URL}

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsTriggers)
	require.Len(t, meta.Triggers, 1)
	assert.Equal(t, "task_failed", meta.Triggers[0].Name)

	req := pluginsdk.ToolRequest{Tool: "suspend_warehouse", Params: map[string]any{"warehouse": "ETL_WH"}, Identity: "alice", Origin: "task_run:1"}
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)

	stale := req
	stale.Precondition = "sha256:other"
	_, err = bin.ExecuteTool(ctx, cfg, stale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	req.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, "resume_warehouse", res.Undo.Tool)

	// Serve refuses a parameter outside the manifest before the plugin sees it.
	bad := pluginsdk.ToolRequest{Tool: "suspend_warehouse", Params: map[string]any{"warehouse": `X"; DROP DATABASE D; --`}, Identity: "alice", Origin: "task_run:1"}
	_, err = bin.PlanTool(ctx, cfg, bad)
	assert.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	for _, s := range statements {
		assert.NotContains(t, s, "DROP")
	}
}
