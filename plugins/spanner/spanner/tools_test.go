package spanner

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func toolConfig() pluginsdk.RawConfig {
	raw := baseConfig()
	raw["tools"] = map[string]any{"backup_databases": []any{"orders/shop"}}
	return raw
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "ada@example.com", Origin: "task_run:1", Precondition: precondition}
}

var shopParams = map[string]any{"instance": "orders", "database": "shop"}

func TestCreateBackupPlansAndRuns(t *testing.T) {
	f := newFake()
	s := f.source()
	plan, err := s.PlanTool(context.Background(), toolConfig(), req(toolCreateBackup, map[string]any{"instance": "orders", "database": "shop", "expire_days": int64(3)}, ""))
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/database/spanner/acme.orders.shop", plan.Target)
	assert.Equal(t, targetDatabase, plan.TargetKind)
	assert.JSONEq(t, `{"backup":"CREATING","expire_days":3}`, string(plan.After))
	assert.Empty(t, f.created, "planning changes nothing")

	_, err = s.ExecuteTool(context.Background(), toolConfig(), req(toolCreateBackup, map[string]any{"instance": "orders", "database": "shop", "expire_days": int64(3)}, "v1:stale"))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.created)

	res, err := s.ExecuteTool(context.Background(), toolConfig(), req(toolCreateBackup, map[string]any{"instance": "orders", "database": "shop", "expire_days": int64(3)}, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, []string{"orders/shop/marmot-20261201-093000@2026-12-04T09:30:00Z"}, f.created)
	assert.JSONEq(t, `{"backup":"marmot-20261201-093000","operation":"op1","expire_time":"2026-12-04T09:30:00Z"}`, string(res.Output))
}

func TestCreateBackupRefusals(t *testing.T) {
	f := newFake()
	s := f.source()

	// Not allow-listed: refused before Spanner is asked anything.
	_, err := s.PlanTool(context.Background(), baseConfig(), req(toolCreateBackup, shopParams, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = s.ExecuteTool(context.Background(), baseConfig(), req(toolCreateBackup, shopParams, "v1:x"))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// One backup at a time.
	f.dbs["orders"]["shop"].backups = []backupInfo{{ID: "nightly", State: "CREATING"}}
	_, err = s.PlanTool(context.Background(), toolConfig(), req(toolCreateBackup, shopParams, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// A database that is not ready.
	f.dbs["orders"]["shop"].backups = nil
	f.dbs["orders"]["shop"].info.State = "READY_OPTIMIZING"
	_, err = s.PlanTool(context.Background(), toolConfig(), req(toolCreateBackup, shopParams, ""))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// A database that does not exist.
	raw := toolConfig()
	raw["tools"] = map[string]any{"backup_databases": []any{"orders/gone"}}
	_, err = s.PlanTool(context.Background(), raw, req(toolCreateBackup, map[string]any{"instance": "orders", "database": "gone"}, ""))
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Empty(t, f.created)
}

func TestReadTools(t *testing.T) {
	f := newFake()
	s := f.source()
	db := f.dbs["orders"]["shop"]
	t0 := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	db.ops = []operationInfo{
		{ID: "old", Type: "UpdateDatabaseDdlMetadata", Done: true, StartTime: t0, EndTime: t0.Add(time.Minute), Statements: []string{"CREATE INDEX x ON t(a)"}},
		{ID: "new", Type: "CreateBackupMetadata", Done: false, StartTime: t0.Add(time.Hour), Progress: 40, Backup: "b1"},
	}
	db.backups = []backupInfo{
		{ID: "b0", State: "READY", CreateTime: t0, ExpireTime: t0.Add(72 * time.Hour), SizeBytes: 10},
		{ID: "b1", State: "CREATING", CreateTime: t0.Add(time.Hour)},
	}

	ddl, err := s.ExecuteTool(context.Background(), baseConfig(), req(toolDatabaseDDL, shopParams, ""))
	require.NoError(t, err)
	assert.True(t, ddl.Untrusted)
	assert.JSONEq(t, `{"database":"shop","statements":["CREATE TABLE Customers (CustomerId INT64 NOT NULL) PRIMARY KEY (CustomerId)"]}`, string(ddl.Output))

	ops, err := s.ExecuteTool(context.Background(), baseConfig(), req(toolListOperations, map[string]any{"instance": "orders", "database": "shop", "limit": int64(1)}, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"database":"shop","operations":[{"operation":"new","type":"CreateBackupMetadata","done":false,"start_time":"2026-11-30T09:00:00Z","progress_percent":40,"backup":"b1"}]}`, string(ops.Output))

	backups, err := s.ExecuteTool(context.Background(), baseConfig(), req(toolListBackups, shopParams, ""))
	require.NoError(t, err)
	var out struct {
		Backups []map[string]any `json:"backups"`
	}
	require.NoError(t, json.Unmarshal(backups.Output, &out))
	require.Len(t, out.Backups, 2)
	assert.Equal(t, "b1", out.Backups[0]["backup"])

	// Reads stay inside the databases the pipeline catalogs.
	scoped := baseConfig()
	scoped["databases"] = []any{"ledger"}
	_, err = s.ExecuteTool(context.Background(), scoped, req(toolDatabaseDDL, shopParams, ""))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}
