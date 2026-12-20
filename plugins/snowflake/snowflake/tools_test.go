package snowflake

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "alice@example.com", Origin: "task_run:42"}
}

// warehouseFake is a fake whose warehouse state the ALTER statements change.
func warehouseFake(t *testing.T, state string) (*fakeSnowflake, *[]string) {
	f := newFake(t)
	var mu sync.Mutex
	var changes []string
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		mu.Lock()
		defer mu.Unlock()
		switch req.Marker {
		case "show_warehouse":
			writeResult(w, http.StatusOK, tbl("name,state,type,size,running:fixed,queued:fixed,auto_suspend:fixed,auto_resume,scaling_policy",
				r("ETL_WH", state, "STANDARD", "X-Small", "1", "0", "60", "true", "STANDARD"),
				r("ETL1WH", "STARTED", "STANDARD", "Large", "0", "0", "60", "true", "STANDARD"),
			))
			return true
		case "suspend_warehouse":
			state = "SUSPENDED"
		case "resume_warehouse":
			state = "STARTED"
		default:
			return false
		}
		changes = append(changes, req.SQL+" | "+req.Body.Parameters["query_tag"])
		writeResult(w, http.StatusOK, tbl("status", r("Statement executed successfully.")))
		return true
	}
	return f, &changes
}

func TestSuspendWarehousePlanThenExecute(t *testing.T) {
	f, changes := warehouseFake(t, "STARTED")
	src := testSource()
	cfg := f.config(nil)
	req := toolReq(toolSuspendWarehouse, map[string]any{"warehouse": "ETL_WH"})
	_, err := pluginsdk.CheckToolRequest(src.Tools(), req, false)
	require.NoError(t, err)

	plan, err := src.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/warehouse/snowflake/etl_wh", plan.Target)
	assert.Equal(t, targetWarehouse, plan.TargetKind)
	assert.JSONEq(t, `{"state":"STARTED","size":"X-Small"}`, string(plan.Before))
	assert.JSONEq(t, `{"state":"SUSPENDED"}`, string(plan.After))
	assert.Empty(t, *changes, "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, []string{`/* marmot:suspend_warehouse */ ALTER WAREHOUSE "ETL_WH" SUSPEND | marmot task_run:42 alice@example.com`}, *changes)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolResumeWarehouse, res.Undo.Tool)
	assert.Equal(t, map[string]any{"warehouse": "ETL_WH"}, res.Undo.Params)

	// The undo is a resume, which plans against the new state and puts the warehouse back.
	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = src.PlanTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = src.ExecuteTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	assert.Len(t, *changes, 2)
	assert.Contains(t, (*changes)[1], `ALTER WAREHOUSE "ETL_WH" RESUME`)
}

func TestExecuteRefusesAStalePlan(t *testing.T) {
	f, changes := warehouseFake(t, "STARTED")
	src := testSource()
	req := toolReq(toolSuspendWarehouse, map[string]any{"warehouse": "ETL_WH"})
	req.Precondition = "sha256:planned-against-something-else"
	_, err := src.ExecuteTool(context.Background(), f.config(nil), req)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, *changes)
}

func TestPlanRefusesANoOp(t *testing.T) {
	f, _ := warehouseFake(t, "SUSPENDED")
	_, err := testSource().PlanTool(context.Background(), f.config(nil), toolReq(toolSuspendWarehouse, map[string]any{"warehouse": "ETL_WH"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestPlanReportsAMissingObject(t *testing.T) {
	f, _ := warehouseFake(t, "STARTED")
	_, err := testSource().PlanTool(context.Background(), f.config(nil), toolReq(toolSuspendWarehouse, map[string]any{"warehouse": "NOPE"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestToolsStayInsideTheCataloguedDatabases(t *testing.T) {
	f := newFake(t)
	_, err := testSource().PlanTool(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}), toolReq(toolSuspendTask, map[string]any{"database": "OTHER", "schema": "S", "task": "T"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = testSource().ExecuteTool(context.Background(), f.config(nil), toolReq(toolTaskRunHistory, map[string]any{"database": "SNOWFLAKE", "schema": "S", "task": "T"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.requests())
}

func TestParamsCannotCarrySQL(t *testing.T) {
	src := testSource()
	for _, v := range []string{`ETL_WH" SUSPEND; DROP DATABASE X; --`, "ETL WH", "1ETL", "x'y", strings.Repeat("A", 300)} {
		_, err := pluginsdk.CheckToolRequest(src.Tools(), toolReq(toolSuspendWarehouse, map[string]any{"warehouse": v}), false)
		assert.Error(t, err, v)
	}
}

func TestTaskTools(t *testing.T) {
	f := newFake(t)
	state := "started"
	var executed []string
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		switch req.Marker {
		case "show_task":
			assert.Contains(t, req.SQL, `SHOW TASKS LIKE 'ROLLUP' IN SCHEMA "SHOP"."SALES"`)
			writeResult(w, http.StatusOK, tbl("name,state,schedule,warehouse,definition", r("ROLLUP", state, "USING CRON 0 * * * * UTC", "ETL_WH", "insert into DAILY select 1")))
			return true
		case "suspend_task", "resume_task", "execute_task":
			executed = append(executed, req.SQL)
			if req.Marker == "suspend_task" {
				state = "suspended"
			}
			writeResult(w, http.StatusOK, tbl("status", r("ok")))
			return true
		}
		return false
	}
	src := testSource()
	cfg := f.config(nil)
	params := map[string]any{"database": "SHOP", "schema": "SALES", "task": "ROLLUP"}

	plan, err := src.PlanTool(context.Background(), cfg, toolReq(toolExecuteTask, params))
	require.NoError(t, err)
	assert.Contains(t, string(plan.Before), "insert into DAILY select 1", "the plan shows what the task will run")
	assert.NotEmpty(t, plan.Warnings)
	req := toolReq(toolExecuteTask, params)
	req.Precondition = plan.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)

	plan, err = src.PlanTool(context.Background(), cfg, toolReq(toolSuspendTask, params))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/task/snowflake/shop.sales.rollup", plan.Target)
	req = toolReq(toolSuspendTask, params)
	req.Precondition = plan.Precondition
	res, err = src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, toolResumeTask, res.Undo.Tool)
	assert.Equal(t, []string{`/* marmot:execute_task */ EXECUTE TASK "SHOP"."SALES"."ROLLUP"`, `/* marmot:suspend_task */ ALTER TASK "SHOP"."SALES"."ROLLUP" SUSPEND`}, executed)
}

func TestGrantAndRevokeSelect(t *testing.T) {
	f := newFake(t)
	roles := []string{"ANALYST"}
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		switch req.Marker {
		case "show_grants":
			var rows [][]*string
			rows = append(rows, r("OWNERSHIP", "ROLE", "SYSADMIN"))
			for _, role := range roles {
				rows = append(rows, r("SELECT", "ROLE", role))
			}
			rows = append(rows, r("SELECT", "SHARE", "PARTNER"))
			writeResult(w, http.StatusOK, tbl("privilege,granted_to,grantee_name", rows...))
			return true
		case "grant_select":
			assert.Equal(t, `/* marmot:grant_select */ GRANT SELECT ON TABLE "SHOP"."SALES"."ORDERS" TO ROLE "REPORTING"`, req.SQL)
			roles = append(roles, "REPORTING")
		case "revoke_select":
			assert.Equal(t, `/* marmot:revoke_select */ REVOKE SELECT ON TABLE "SHOP"."SALES"."ORDERS" FROM ROLE "REPORTING"`, req.SQL)
			roles = roles[:1]
		default:
			return false
		}
		writeResult(w, http.StatusOK, tbl("status", r("ok")))
		return true
	}
	src := testSource()
	cfg := f.config(nil)
	params := map[string]any{"database": "SHOP", "schema": "SALES", "table": "ORDERS", "role": "REPORTING"}

	plan, err := src.PlanTool(context.Background(), cfg, toolReq(toolGrantSelect, params))
	require.NoError(t, err)
	assert.JSONEq(t, `{"select_roles":["ANALYST"]}`, string(plan.Before))
	assert.JSONEq(t, `{"select_roles":["ANALYST","REPORTING"]}`, string(plan.After))
	req := toolReq(toolGrantSelect, params)
	req.Precondition = plan.Precondition
	res, err := src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	require.Equal(t, toolRevokeSelect, res.Undo.Tool)

	_, err = src.PlanTool(context.Background(), cfg, toolReq(toolGrantSelect, params))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "granting twice is a no-op")

	plan, err = src.PlanTool(context.Background(), cfg, toolReq(toolRevokeSelect, params))
	require.NoError(t, err)
	req = toolReq(toolRevokeSelect, params)
	req.Precondition = plan.Precondition
	_, err = src.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"ANALYST"}, roles)
}

func TestRefreshDynamicTable(t *testing.T) {
	f := newFake(t)
	var refreshed string
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		switch req.Marker {
		case "show_dynamic_table":
			writeResult(w, http.StatusOK, tbl("name,scheduling_state,target_lag,warehouse", r("DAILY", "RUNNING", "1 hour", "ETL_WH")))
			return true
		case "refresh_dynamic_table":
			refreshed = req.SQL
			writeResult(w, http.StatusOK, tbl("status", r("ok")))
			return true
		}
		return false
	}
	src := testSource()
	params := map[string]any{"database": "SHOP", "schema": "SALES", "table": "DAILY"}
	plan, err := src.PlanTool(context.Background(), f.config(nil), toolReq(toolRefreshDynamicTable, params))
	require.NoError(t, err)
	assert.Equal(t, targetDynamicTable, plan.TargetKind)
	req := toolReq(toolRefreshDynamicTable, params)
	req.Precondition = plan.Precondition
	_, err = src.ExecuteTool(context.Background(), f.config(nil), req)
	require.NoError(t, err)
	assert.Equal(t, `/* marmot:refresh_dynamic_table */ ALTER DYNAMIC TABLE "SHOP"."SALES"."DAILY" REFRESH`, refreshed)
}

func TestReadTools(t *testing.T) {
	f, _ := warehouseFake(t, "STARTED")
	f.results["task_history"] = tbl("NAME,STATE,SCHEDULED_TIME:timestamp_ltz,QUERY_START_TIME:timestamp_ltz,COMPLETED_TIME:timestamp_ltz,ERROR_CODE,ERROR_MESSAGE,QUERY_ID",
		r("ROLLUP", "FAILED", created, created, created, "100038", "Numeric value 'abc' is not recognized", "01q-1"),
		r("ROLLUPX", "SUCCEEDED", created, created, created, null, null, "01q-2"),
	)
	f.results["table_query_history"] = tbl("QUERY_ID,QUERY_START_TIME:timestamp_ltz,USER_NAME,QUERY_TYPE,WAREHOUSE_NAME,ROLE_NAME,EXECUTION_STATUS,TOTAL_ELAPSED_TIME:fixed",
		r("01q-3", created, "ALICE", "SELECT", "ETL_WH", "ANALYST", "SUCCESS", "120"),
	)
	src := testSource()
	cfg := f.config(nil)

	res, err := src.ExecuteTool(context.Background(), cfg, toolReq(toolWarehouseStatus, map[string]any{"warehouse": "ETL_WH"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"ETL_WH","state":"STARTED","type":"STANDARD","size":"X-Small","running":1,"queued":0,"auto_suspend":60,"auto_resume":true,"scaling_policy":"STANDARD"}`, string(res.Output))
	assert.False(t, res.Untrusted)

	res, err = src.ExecuteTool(context.Background(), cfg, toolReq(toolTaskRunHistory, map[string]any{"database": "SHOP", "schema": "SALES", "task": "ROLLUP", "limit": 5}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted, "error messages quote data")
	var runs struct{ Runs []map[string]any }
	require.NoError(t, json.Unmarshal(res.Output, &runs))
	require.Len(t, runs.Runs, 1, "only the named task's runs")
	assert.Equal(t, "FAILED", runs.Runs[0]["state"])
	assert.Equal(t, "2023-11-14T22:13:20Z", runs.Runs[0]["scheduled_time"])

	res, err = src.ExecuteTool(context.Background(), cfg, toolReq(toolTableQueryHistory, map[string]any{"database": "SHOP", "schema": "SALES", "table": "ORDERS", "days": 3, "limit": 10}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), `"user":"ALICE"`)
	assert.NotContains(t, string(res.Output), "QUERY_TEXT")

	for _, req := range f.requests() {
		switch req.Marker {
		case "task_history":
			assert.Contains(t, req.SQL, `TABLE("SHOP".INFORMATION_SCHEMA.TASK_HISTORY(TASK_NAME => 'ROLLUP', RESULT_LIMIT => 5))`)
			assert.Equal(t, "SALES", req.Body.Bindings["2"].Value)
		case "table_query_history":
			assert.Contains(t, req.SQL, "DATEADD(day, -3,")
			assert.Contains(t, req.SQL, "LIMIT 10")
			assert.Equal(t, "SHOP.SALES.ORDERS", req.Body.Bindings["1"].Value)
		}
	}
}
