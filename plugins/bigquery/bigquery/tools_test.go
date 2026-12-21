package bigquery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToolAndTriggerManifestsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest((&Source{}).Tools()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func toolConfig(datasets ...string) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"project_id": "p", "use_default_credentials": true}
	if len(datasets) > 0 {
		list := make([]any, len(datasets))
		for i, d := range datasets {
			list[i] = d
		}
		c["tools"] = map[string]any{"datasets": list}
	}
	return c
}

func toolReq(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:1234", Precondition: precondition}
}

// Write tools change nothing without tools.datasets, or outside it, and read tools never read a system dataset; each refusal comes before any call to BigQuery, so the fake has no routes.
func TestToolsRefuseOutsideTheirScope(t *testing.T) {
	newFakeBigQuery(t)
	s := &Source{}
	params := map[string]any{"dataset": "sales", "table": "orders"}

	_, err := s.PlanTool(t.Context(), toolConfig(), toolReq(toolSetTableExpiration, params, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), err)
	_, err = s.PlanTool(t.Context(), toolConfig("staging"), toolReq(toolSetTableExpiration, params, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), err)
	_, err = s.ExecuteTool(t.Context(), toolConfig("staging"), toolReq(toolRefreshMaterializedView, map[string]any{"dataset": "sales", "view": "mv"}, "sha256:x"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), err)
	_, err = s.ExecuteTool(t.Context(), toolConfig(), toolReq(toolTableQueryHistory, map[string]any{"dataset": "_script_x", "table": "t"}, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), err)
}

// tableJSON is a tables.get answer for sales.orders with an ETag and, when set, an expiration.
func tableJSON(etag string, expiration time.Time) string {
	exp := ""
	if !expiration.IsZero() {
		exp = fmt.Sprintf(`,"expirationTime":"%d"`, expiration.UnixMilli())
	}
	return fmt.Sprintf(`{"tableReference":{"projectId":"p","datasetId":"sales","tableId":"orders"},"type":"TABLE","etag":%q%s}`, etag, exp)
}

// set_table_expiration plans from the table's expiration, patches it under the ETag it read, and returns an undo that puts the old value back.
func TestSetTableExpirationPlansExecutesAndUndoes(t *testing.T) {
	f := newFakeBigQuery(t)
	old := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	want := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("etag-1", old))
	f.handle(http.MethodPatch, "/projects/p/datasets/sales/tables/orders", func(w http.ResponseWriter, _ *http.Request, body []byte) {
		var patch struct {
			ExpirationTime string `json:"expirationTime"`
		}
		_ = json.Unmarshal(body, &patch)
		ms, _ := strconv.ParseInt(patch.ExpirationTime, 10, 64)
		_, _ = w.Write([]byte(tableJSON("etag-2", time.UnixMilli(ms))))
	})
	s := &Source{}
	config := toolConfig("sales")
	params := map[string]any{"dataset": "sales", "table": "orders", "expires_at": want.Format(time.RFC3339)}

	plan, err := s.PlanTool(t.Context(), config, toolReq(toolSetTableExpiration, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/table/bigquery/p.sales.orders", plan.Target)
	assert.JSONEq(t, `{"expiration_time":"2030-01-01T00:00:00Z"}`, string(plan.Before))
	assert.JSONEq(t, fmt.Sprintf(`{"expiration_time":%q}`, want.Format(time.RFC3339)), string(plan.After))
	assert.Empty(t, f.calls(http.MethodPatch, "/projects/p/datasets/sales/tables/orders"), "a plan changes nothing")

	_, err = s.ExecuteTool(t.Context(), config, toolReq(toolSetTableExpiration, params, "sha256:stale"))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)

	done, err := s.ExecuteTool(t.Context(), config, toolReq(toolSetTableExpiration, params, plan.Precondition))
	require.NoError(t, err)
	patches := f.calls(http.MethodPatch, "/projects/p/datasets/sales/tables/orders")
	require.Len(t, patches, 1)
	assert.Equal(t, "etag-1", patches[0].ifMatch)
	assert.Contains(t, string(patches[0].body), strconv.FormatInt(want.UnixMilli(), 10))
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolSetTableExpiration, done.Undo.Tool)
	assert.Equal(t, map[string]any{"dataset": "sales", "table": "orders", "expires_at": "2030-01-01T00:00:00Z"}, done.Undo.Params)
}

// Removing an expiration sends the never-expire value, and the undo of a table that had none removes it again by leaving expires_at out.
func TestSetTableExpirationRemovesAndItsUndoRemoves(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e", time.Time{}))
	s := &Source{}
	config := toolConfig("sales")

	_, err := s.PlanTool(t.Context(), config, toolReq(toolSetTableExpiration, map[string]any{"dataset": "sales", "table": "orders"}, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "removing an expiration the table lacks changes nothing: %v", err)

	at := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	f.on(http.MethodPatch, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e2", time.Now().Add(48*time.Hour)))
	params := map[string]any{"dataset": "sales", "table": "orders", "expires_at": at}
	plan, err := s.PlanTool(t.Context(), config, toolReq(toolSetTableExpiration, params, ""))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings, "an expiration within a week is warned about")
	done, err := s.ExecuteTool(t.Context(), config, toolReq(toolSetTableExpiration, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"dataset": "sales", "table": "orders"}, done.Undo.Params)
}

func TestSetTableExpirationRefusesAnExpirationTooSoon(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e", time.Time{}))
	at := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
	_, err := (&Source{}).PlanTool(t.Context(), toolConfig("sales"), toolReq(toolSetTableExpiration, map[string]any{"dataset": "sales", "table": "orders", "expires_at": at}, ""))
	require.ErrorContains(t, err, "less than an hour ahead")
}

// A table changed between the read and the patch fails the ETag check, and the tool says to plan again.
func TestSetTableExpirationTurnsAnETagMismatchIntoStale(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e", time.Time{}))
	f.on(http.MethodPatch, "/projects/p/datasets/sales/tables/orders", http.StatusPreconditionFailed, `{"error":{"code":412,"message":"Precondition check failed."}}`)
	s := &Source{}
	params := map[string]any{"dataset": "sales", "table": "orders", "expires_at": time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)}
	plan, err := s.PlanTool(t.Context(), toolConfig("sales"), toolReq(toolSetTableExpiration, params, ""))
	require.NoError(t, err)
	_, err = s.ExecuteTool(t.Context(), toolConfig("sales"), toolReq(toolSetTableExpiration, params, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)
}

func jobJSON(state, dataset string) string {
	return fmt.Sprintf(`{"jobReference":{"projectId":"p","jobId":"job_1","location":"US"},
 "configuration":{"query":{"query":"INSERT ...","destinationTable":{"projectId":"p","datasetId":%q,"tableId":"daily"}}},
 "status":{"state":%q},"statistics":{"creationTime":"1767225600000","query":{"statementType":"INSERT"}},"user_email":"ada@example.com"}`, dataset, state)
}

// cancel_job cancels a running job that writes a table in tools.datasets, refuses one that touches none, and has nothing to do for a finished one.
func TestCancelJob(t *testing.T) {
	f := newFakeBigQuery(t)
	s := &Source{}
	params := map[string]any{"job_id": "job_1", "location": "US"}

	f.on(http.MethodGet, "/projects/p/jobs/job_1", http.StatusOK, jobJSON("RUNNING", "other"))
	_, err := s.PlanTool(t.Context(), toolConfig("marts"), toolReq(toolCancelJob, params, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), err)

	f.on(http.MethodGet, "/projects/p/jobs/job_1", http.StatusOK, jobJSON("DONE", "marts"))
	_, err = s.PlanTool(t.Context(), toolConfig("marts"), toolReq(toolCancelJob, params, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)

	f.on(http.MethodGet, "/projects/p/jobs/job_1", http.StatusOK, jobJSON("PENDING", "marts"))
	plan, err := s.PlanTool(t.Context(), toolConfig("marts"), toolReq(toolCancelJob, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "p:US.job_1", plan.Target)
	assert.JSONEq(t, `{"state":"ACTIVE","job_type":"QUERY","user_email":"ada@example.com"}`, string(plan.Before))

	// It started running after the plan: still the same plan.
	f.on(http.MethodGet, "/projects/p/jobs/job_1", http.StatusOK, jobJSON("RUNNING", "marts"))
	f.on(http.MethodPost, "/projects/p/jobs/job_1/cancel", http.StatusOK, `{"job":`+jobJSON("DONE", "marts")+`}`)
	done, err := s.ExecuteTool(t.Context(), toolConfig("marts"), toolReq(toolCancelJob, params, plan.Precondition))
	require.NoError(t, err)
	assert.Nil(t, done.Undo)
	cancels := f.calls(http.MethodPost, "/projects/p/jobs/job_1/cancel")
	require.Len(t, cancels, 1)
	assert.Contains(t, cancels[0].query, "location=US")
}

// refresh_materialized_view refuses a plain table, and calls BQ.REFRESH_MATERIALIZED_VIEW with the view's name as a parameter, in the dataset's location and under max_bytes_billed.
func TestRefreshMaterializedView(t *testing.T) {
	f := newFakeBigQuery(t)
	s := &Source{}
	params := map[string]any{"dataset": "sales", "view": "mv"}

	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/mv", http.StatusOK, `{"tableReference":{"projectId":"p","datasetId":"sales","tableId":"mv"},"type":"TABLE"}`)
	_, err := s.PlanTool(t.Context(), toolConfig("sales"), toolReq(toolRefreshMaterializedView, params, ""))
	assert.Equal(t, codes.NotFound, status.Code(err), err)

	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/mv", http.StatusOK, `{"tableReference":{"projectId":"p","datasetId":"sales","tableId":"mv"},"type":"MATERIALIZED_VIEW",
 "materializedView":{"query":"SELECT 1","enableRefresh":true,"refreshIntervalMs":"1800000","lastRefreshTime":"1767225600000"}}`)
	f.on(http.MethodGet, "/projects/p/datasets/sales", http.StatusOK, `{"datasetReference":{"projectId":"p","datasetId":"sales"},"location":"EU"}`)
	done := `{"jobReference":{"projectId":"p","jobId":"refresh_1","location":"EU"},"configuration":{"query":{"query":"CALL"}},"status":{"state":"DONE"},"statistics":{"query":{"statementType":"SCRIPT"}}}`
	f.on(http.MethodPost, "/projects/p/jobs", http.StatusOK, done)
	f.on(http.MethodGet, "/projects/p/jobs/*", http.StatusOK, done)
	f.on(http.MethodGet, "/projects/p/queries/*", http.StatusOK, `{"jobReference":{"projectId":"p","jobId":"refresh_1","location":"EU"},"jobComplete":true,"totalRows":"0","schema":{"fields":[]}}`)

	plan, err := s.PlanTool(t.Context(), toolConfig("sales"), toolReq(toolRefreshMaterializedView, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/table/bigquery/p.sales.mv", plan.Target)
	assert.JSONEq(t, `{"enable_refresh":true,"refresh_interval":"30m0s","last_refresh_time":"2026-01-01T00:00:00Z"}`, string(plan.Before))

	result, err := s.ExecuteTool(t.Context(), toolConfig("sales"), toolReq(toolRefreshMaterializedView, params, plan.Precondition))
	require.NoError(t, err)
	assert.Nil(t, result.Undo)
	inserts := f.calls(http.MethodPost, "/projects/p/jobs")
	require.Len(t, inserts, 1)
	var job struct {
		JobReference  struct{ Location string } `json:"jobReference"`
		Configuration struct {
			Query struct {
				Query           string            `json:"query"`
				MaximumBytes    string            `json:"maximumBytesBilled"`
				QueryParameters []json.RawMessage `json:"queryParameters"`
			} `json:"query"`
			Labels map[string]string `json:"labels"`
		} `json:"configuration"`
	}
	require.NoError(t, json.Unmarshal(inserts[0].body, &job))
	assert.Equal(t, "CALL BQ.REFRESH_MATERIALIZED_VIEW(@view)", job.Configuration.Query.Query)
	assert.Equal(t, "EU", job.JobReference.Location)
	assert.Equal(t, "10737418240", job.Configuration.Query.MaximumBytes)
	require.Len(t, job.Configuration.Query.QueryParameters, 1)
	assert.Contains(t, string(job.Configuration.Query.QueryParameters[0]), `"p.sales.mv"`)
	assert.Equal(t, "task_run-1234", job.Configuration.Labels["marmot-origin"])
}

// table_query_history reads the regional JOBS view for the table with its names as parameters and leaves out query text.
func TestTableQueryHistory(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e", time.Time{}))
	f.on(http.MethodGet, "/projects/p/datasets/sales", http.StatusOK, `{"datasetReference":{"projectId":"p","datasetId":"sales"},"location":"US"}`)
	columns := []string{"job_id", "creation_time", "user_email", "statement_type", "state", "error_reason", "total_bytes_billed", "total_slot_ms", "wrote"}
	types := map[string]string{"creation_time": "TIMESTAMP", "total_bytes_billed": "INTEGER", "total_slot_ms": "INTEGER", "wrote": "BOOLEAN"}
	f.on(http.MethodPost, "/projects/p/queries", http.StatusOK, queryResponse("h1", columns, types, [][]any{
		{"job_b", "1767225600000000", "ada@example.com", "INSERT", "DONE", nil, "10485760", "1200", "true"},
		{"job_a", "1767225500000000", "grace@example.com", "SELECT", "DONE", "invalidQuery", nil, nil, "false"},
	}))

	result, err := (&Source{}).ExecuteTool(t.Context(), toolConfig(), toolReq(toolTableQueryHistory, map[string]any{"dataset": "sales", "table": "orders", "days": int64(3)}, ""))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/table/bigquery/p.sales.orders", result.Target)
	assert.False(t, result.Untrusted)
	assert.JSONEq(t, `{"jobs":[
	 {"job_id":"job_b","creation_time":"2026-01-01T00:00:00Z","user_email":"ada@example.com","statement_type":"INSERT","state":"DONE","wrote_table":true,"total_bytes_billed":10485760,"total_slot_ms":1200},
	 {"job_id":"job_a","creation_time":"2025-12-31T23:58:20Z","user_email":"grace@example.com","statement_type":"SELECT","state":"DONE","wrote_table":false,"error_reason":"invalidQuery"}
	]}`, string(result.Output))

	calls := f.calls(http.MethodPost, "/projects/p/queries")
	require.Len(t, calls, 1)
	body := string(calls[0].body)
	assert.Contains(t, body, "`p`.`region-us`.INFORMATION_SCHEMA.JOBS")
	for _, p := range []string{`"name":"dataset"`, `"name":"table"`, `"name":"days"`, `"name":"limit"`} {
		assert.True(t, strings.Contains(body, p), "parameter %s in %s", p, body)
	}
	assert.NotContains(t, body, "query AS", "query text is never selected")
}

func TestWireError(t *testing.T) {
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(fmt.Errorf("x: %w", ErrStale))))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(ErrNoChange)))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(ErrOutOfScope)))
	assert.Equal(t, codes.NotFound, status.Code(wireError(ErrNotFound)))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(&googleapi.Error{Code: http.StatusForbidden})))
	assert.Equal(t, codes.NotFound, status.Code(wireError(&googleapi.Error{Code: http.StatusNotFound})))
	assert.Equal(t, codes.Unknown, status.Code(wireError(errors.New("boom"))))
	assert.NoError(t, wireError(nil))
}

// Removing an expiration patches expirationTime to null, which BigQuery documents as removing it.
func TestSetTableExpirationRemovalPatchesNull(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e", time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)))
	f.on(http.MethodPatch, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e2", time.Time{}))
	s := &Source{}
	params := map[string]any{"dataset": "sales", "table": "orders"}
	plan, err := s.PlanTool(t.Context(), toolConfig("sales"), toolReq(toolSetTableExpiration, params, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"expiration_time":""}`, string(plan.After))
	done, err := s.ExecuteTool(t.Context(), toolConfig("sales"), toolReq(toolSetTableExpiration, params, plan.Precondition))
	require.NoError(t, err)
	patches := f.calls(http.MethodPatch, "/projects/p/datasets/sales/tables/orders")
	require.Len(t, patches, 1)
	assert.Contains(t, string(patches[0].body), `"expirationTime":null`)
	assert.Equal(t, map[string]any{"dataset": "sales", "table": "orders", "expires_at": "2031-01-01T00:00:00Z"}, done.Undo.Params)
}
