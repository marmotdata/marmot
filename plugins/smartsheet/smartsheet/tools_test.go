package smartsheet

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolConfig(sheets ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"sheets": sheets}}
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "ada@example.com", Origin: "task_run:42", Precondition: precondition}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func noWrites(t *testing.T, f *fake) {
	t.Helper()
	for _, p := range f.requestPaths() {
		assert.True(t, strings.HasPrefix(p, "GET "), "planning only reads: %s", p)
	}
}

func TestAddAndDeleteRow(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"sheet_id": "3001", "cells": "6001=Write the runbook\n6002=Open\n6005=true"}

	_, err := s.PlanTool(ctx, toolConfig(), req(toolAddRow, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "no sheets allowed means no writes")

	plan, err := s.PlanTool(ctx, toolConfig("3001"), req(toolAddRow, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "sheet/3001", plan.Target)
	assert.Equal(t, "version:41", plan.Precondition)
	noWrites(t, f)

	_, err = s.ExecuteTool(ctx, toolConfig("3001"), req(toolAddRow, params, "version:40"))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a sheet changed since the plan is refused")

	res, err := s.ExecuteTool(ctx, toolConfig("3001"), req(toolAddRow, params, plan.Precondition))
	require.NoError(t, err)
	body, _ := json.Marshal(f.lastBody("POST", "/sheets/3001/rows"))
	assert.JSONEq(t, `[{"toBottom":true,"cells":[{"columnId":6001,"value":"Write the runbook","strict":false},{"columnId":6002,"value":"Open","strict":false},{"columnId":6005,"value":true,"strict":false}]}]`, string(body))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteRow, res.Undo.Tool)
	rowID := res.Undo.Params["row_id"].(string)
	assert.Equal(t, "7101", rowID)

	forged := map[string]any{"sheet_id": "3001", "row_id": "7001", "receipt": res.Undo.Params["receipt"]}
	_, err = s.PlanTool(ctx, toolConfig("3001"), req(toolDeleteRow, forged, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt for one row cannot delete another")
	_, err = s.PlanTool(ctx, pluginsdk.RawConfig{"token": "other", "tools": map[string]any{"sheets": []string{"3001"}}}, req(toolDeleteRow, res.Undo.Params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt is bound to the token")

	dplan, err := s.PlanTool(ctx, toolConfig("3001"), req(toolDeleteRow, res.Undo.Params, ""))
	require.NoError(t, err)
	dres, err := s.ExecuteTool(ctx, toolConfig("3001"), req(toolDeleteRow, res.Undo.Params, dplan.Precondition))
	require.NoError(t, err)
	assert.Nil(t, f.rowByID("3001", rowID))
	require.NotNil(t, dres.Undo)
	assert.Equal(t, toolAddRow, dres.Undo.Tool)
	assert.Equal(t, "6001=Write the runbook\n6002=Open\n6005=true", dres.Undo.Params["cells"])
	// The undo itself passes the manifest's checks.
	_, err = pluginsdk.CheckToolRequest(ToolSpecs(), req(dres.Undo.Tool, dres.Undo.Params, ""), false)
	assert.NoError(t, err)
}

func TestAddRowRefusesColumnsToolsNeverWrite(t *testing.T) {
	f := newFake(t)
	for _, cell := range []string{"6003=jane@example.com", "6006=x", "6007=x", "6008=x", "6002=Shipped", "6005=maybe"} {
		_, err := f.source().PlanTool(context.Background(), toolConfig("3001"), req(toolAddRow, map[string]any{"sheet_id": "3001", "cells": cell}, ""))
		assert.Equal(t, "FailedPrecondition", codeOf(err), cell)
	}
	_, err := f.source().PlanTool(context.Background(), toolConfig("3001"), req(toolAddRow, map[string]any{"sheet_id": "3001", "cells": "6999=x"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
}

func TestUpdateCell(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"sheet_id": "3001", "row_id": "7001", "column_id": "6002", "value": "Done"}

	_, err := s.PlanTool(ctx, toolConfig("3004"), req(toolUpdateCell, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))

	plan, err := s.PlanTool(ctx, toolConfig("3001"), req(toolUpdateCell, params, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"value":"Open"}`, string(plan.Before))
	assert.JSONEq(t, `{"value":"Done"}`, string(plan.After))
	noWrites(t, f)

	res, err := s.ExecuteTool(ctx, toolConfig("3001"), req(toolUpdateCell, params, plan.Precondition))
	require.NoError(t, err)
	body, _ := json.Marshal(f.lastBody("PUT", "/sheets/3001/rows"))
	assert.JSONEq(t, `[{"id":7001,"cells":[{"columnId":6002,"value":"Done","strict":false}]}]`, string(body))
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"sheet_id": "3001", "row_id": "7001", "column_id": "6002", "value": "Open"}, res.Undo.Params)

	// The undo plans against the new version and restores the old value.
	uplan, err := s.PlanTool(ctx, toolConfig("3001"), req(res.Undo.Tool, res.Undo.Params, ""))
	require.NoError(t, err)
	assert.Equal(t, "version:42", uplan.Precondition)
	_, err = s.ExecuteTool(ctx, toolConfig("3001"), req(res.Undo.Tool, res.Undo.Params, plan.Precondition))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "the first plan's version is stale")

	_, err = s.PlanTool(ctx, toolConfig("3001"), req(toolUpdateCell, map[string]any{"sheet_id": "3001", "row_id": "7001", "column_id": "6002", "value": "Done"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "the cell already holds the value")
}

func TestUpdateCellRefusesContactAndFormula(t *testing.T) {
	f := newFake(t)
	for _, col := range []string{"6003", "6006", "6007", "6008"} {
		_, err := f.source().PlanTool(context.Background(), toolConfig("3001"), req(toolUpdateCell, map[string]any{"sheet_id": "3001", "row_id": "7001", "column_id": col, "value": "x"}, ""))
		assert.Equal(t, "FailedPrecondition", codeOf(err), col)
	}
	// A cell holding a formula in an otherwise plain column is refused too.
	f.columns["3001"][5]["formula"] = ""
	_, err := f.source().PlanTool(context.Background(), toolConfig("3001"), req(toolUpdateCell, map[string]any{"sheet_id": "3001", "row_id": "7001", "column_id": "6006", "value": "x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.ErrorContains(t, err, "holds a formula")
	_, err = f.source().PlanTool(context.Background(), toolConfig("3001"), req(toolUpdateCell, map[string]any{"sheet_id": "3001", "row_id": "7999", "column_id": "6002", "value": "Done"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
}

func TestAddComment(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	for _, params := range []map[string]any{
		{"sheet_id": "3001", "row_id": "7001", "body": "Root cause found."},
		{"sheet_id": "3001", "body": "Weekly check done."},
	} {
		plan, err := s.PlanTool(ctx, toolConfig("3001"), req(toolAddComment, params, ""))
		require.NoError(t, err)
		res, err := s.ExecuteTool(ctx, toolConfig("3001"), req(toolAddComment, params, plan.Precondition))
		require.NoError(t, err)
		assert.Nil(t, res.Undo)
	}
	require.Len(t, f.discussion, 2)
	assert.Equal(t, "/sheets/3001/rows/7001/discussions", f.discussion[0].Path)
	assert.Equal(t, "/sheets/3001/discussions", f.discussion[1].Path)
	b, _ := json.Marshal(f.discussion[0].Body)
	assert.JSONEq(t, `{"comment":{"text":"Root cause found.\n\n[Posted by Marmot, task_run:42]"}}`, string(b))
}
