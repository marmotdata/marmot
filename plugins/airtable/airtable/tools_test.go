package airtable

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:run-7"

func toolConfig(bases ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"bases": bases}}
}

func toolReq(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin, Precondition: precondition}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestToolsRefuseBasesOutsideTheAllowList(t *testing.T) {
	f := newFake(t)
	params := map[string]any{"base_id": baseOps, "table_id": tblProj, "description": "New"}
	for _, config := range []pluginsdk.RawConfig{toolConfig(), toolConfig(baseCRM)} {
		_, err := f.source().PlanTool(context.Background(), config, toolReq(toolSetTableDescription, params, ""))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	}
	assert.Empty(t, f.requests, "an out-of-scope base is refused before Airtable is asked")
}

func TestSetFieldDescriptionPlanExecuteUndo(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	config := toolConfig(baseOps)
	params := map[string]any{"base_id": baseOps, "table_id": tblProj, "field_id": fldProjName, "description": "The client-facing project name."}

	plan, err := f.source().PlanTool(ctx, config, toolReq(toolSetFieldDescription, params, ""))
	require.NoError(t, err)
	assert.Equal(t, kindField, plan.TargetKind)
	assert.Equal(t, "field/"+baseOps+"/"+tblProj+"/"+fldProjName, plan.Target)
	assert.JSONEq(t, `{"description":"Project name"}`, string(plan.Before))
	assert.JSONEq(t, `{"description":"The client-facing project name."}`, string(plan.After))
	assert.Zero(t, f.writes())

	// A stale precondition is refused without a write.
	_, err = f.source().ExecuteTool(ctx, config, toolReq(toolSetFieldDescription, params, "description:0000"))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Zero(t, f.writes())

	result, err := f.source().ExecuteTool(ctx, config, toolReq(toolSetFieldDescription, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, 1, f.writes())
	last := f.requests[len(f.requests)-1]
	assert.Equal(t, "PATCH", last.Method)
	assert.Equal(t, "/v0/meta/bases/"+baseOps+"/tables/"+tblProj+"/fields/"+fldProjName, last.Path)
	assert.Equal(t, map[string]any{"description": "The client-facing project name."}, last.Body)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolSetFieldDescription, result.Undo.Tool)
	assert.Equal(t, map[string]any{"base_id": baseOps, "table_id": tblProj, "field_id": fldProjName, "description": "Project name"}, result.Undo.Params)

	// The undo restores the previous text through the same tool.
	undo := *result.Undo
	undo.Identity, undo.Origin = "user:ada@example.com", origin
	uplan, err := f.source().PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = uplan.Precondition
	_, err = f.source().ExecuteTool(ctx, config, undo)
	require.NoError(t, err)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "bases": []any{baseOps}})
	cols := columnsOf(t, assetByMRN(t, r, "mrn://asset/table/airtable/"+lower(baseOps)+"."+lower(tblProj)))
	assert.Equal(t, "Project name", cols[0]["description"])
}

func TestSetTableDescription(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	config := toolConfig(baseOps)
	params := map[string]any{"base_id": baseOps, "table_id": tblTasks, "description": "Work items, one per task."}

	plan, err := f.source().PlanTool(ctx, config, toolReq(toolSetTableDescription, params, ""))
	require.NoError(t, err)
	assert.Equal(t, kindTable, plan.TargetKind)
	assert.NotEmpty(t, plan.Warnings, "a table without a description cannot get it back")
	result, err := f.source().ExecuteTool(ctx, config, toolReq(toolSetTableDescription, params, plan.Precondition))
	require.NoError(t, err)
	assert.Nil(t, result.Undo)
	var after descriptionState
	require.NoError(t, json.Unmarshal(result.After, &after))
	assert.Equal(t, "Work items, one per task.", after.Description)

	// Setting the same text again changes nothing and is refused.
	_, err = f.source().PlanTool(ctx, config, toolReq(toolSetTableDescription, params, ""))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestToolsRefuseBadTargets(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	config := toolConfig(baseOps)
	_, err := f.source().PlanTool(ctx, config, toolReq(toolSetFieldDescription, map[string]any{"base_id": baseOps, "table_id": tblProj, "field_id": id("fld", "Nope"), "description": "x"}, ""))
	assert.Equal(t, codes.NotFound, codeOf(err))
	_, err = f.source().PlanTool(ctx, config, toolReq(toolSetTableDescription, map[string]any{"base_id": baseOps, "table_id": id("tbl", "Nope"), "description": "x"}, ""))
	assert.Equal(t, codes.NotFound, codeOf(err))
	_, err = f.source().PlanTool(ctx, config, toolReq(toolSetTableDescription, map[string]any{"base_id": baseOps, "table_id": tblProj, "description": "   "}, ""))
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = f.source().PlanTool(ctx, config, toolReq(toolSetTableDescription, map[string]any{"base_id": "appx", "table_id": tblProj, "description": "x"}, ""))
	assert.Error(t, err)
	assert.Zero(t, f.writes())
}
