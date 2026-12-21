package coda

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolConfig(docs ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"docs": docs}}
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "ada@example.com", Origin: "task_run:42", Precondition: precondition}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func countPolls(f *fake) int {
	n := 0
	for _, p := range f.paths() {
		if strings.HasPrefix(p, "GET /apis/v1/mutationStatus/") {
			n++
		}
	}
	return n
}

func TestAddAndDeleteRow(t *testing.T) {
	f := newFake(t)
	f.mutationPolls = 2
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "cells": "Name=Launch\nc-PStatus=Active\nBudget=10"}

	_, err := s.PlanTool(ctx, toolConfig(), req(toolAddRow, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "no docs allowed means no writes")

	plan, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolAddRow, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "table/docA1/grid-Projects", plan.Target)
	assert.JSONEq(t, `{"cells":{"Name":"Launch","Status":"Active","Budget":"10"}}`, string(plan.After))
	for _, p := range f.paths() {
		assert.True(t, strings.HasPrefix(p, "GET"), "planning only reads: %s", p)
	}

	res, err := s.ExecuteTool(ctx, toolConfig("docA1"), req(toolAddRow, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"rows": []any{map[string]any{"cells": []any{
		map[string]any{"column": "c-PName", "value": "Launch"},
		map[string]any{"column": "c-PStatus", "value": "Active"},
		map[string]any{"column": "c-PBudget", "value": "10"},
	}}}}, f.lastBody("POST", "/apis/v1/docs/docA1/tables/grid-Projects/rows"))
	assert.Equal(t, 3, countPolls(f), "the change is reported only after Coda says it is applied")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteRow, res.Undo.Tool)
	rowID := res.Undo.Params["row_id"].(string)

	forged := map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "row_id": "i-Row1", "receipt": res.Undo.Params["receipt"]}
	_, err = s.PlanTool(ctx, toolConfig("docA1"), req(toolDeleteRow, forged, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt for one row cannot delete another")
	_, err = s.PlanTool(ctx, pluginsdk.RawConfig{"token": "other", "tools": map[string]any{"docs": []string{"docA1"}}}, req(toolDeleteRow, res.Undo.Params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt is bound to the token")

	dplan, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolDeleteRow, res.Undo.Params, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"cells":{"Name":"Launch","Status":"Active","Budget":"10"}}`, string(dplan.Before))
	dres, err := s.ExecuteTool(ctx, toolConfig("docA1"), req(toolDeleteRow, res.Undo.Params, dplan.Precondition))
	require.NoError(t, err)
	for _, r := range f.rows["docA1/grid-Projects"] {
		assert.NotEqual(t, rowID, r["id"])
	}
	require.NotNil(t, dres.Undo)
	assert.Equal(t, toolAddRow, dres.Undo.Tool)
	assert.Equal(t, "c-PBudget=10\nc-PName=Launch\nc-PStatus=Active", dres.Undo.Params["cells"])
}

func TestAddRowRefusals(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	for name, cells := range map[string]string{
		"calculated": "Open tasks=4",
		"email":      "Contact=x@y.example",
		"unknown":    "Nope=1",
		"not a pair": "Name",
		"twice":      "Name=a\nc-PName=b",
	} {
		_, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolAddRow, map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "cells": cells}, ""))
		assert.Equal(t, "FailedPrecondition", codeOf(err), name)
	}
	_, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolAddRow, map[string]any{"doc_id": "docA1", "table_id": "table-Active", "cells": "Name=x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a view takes no rows")
	_, err = s.PlanTool(ctx, toolConfig("docA1"), req(toolAddRow, map[string]any{"doc_id": "docA1", "table_id": "grid-None", "cells": "Name=x"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
}

func TestUpdateRow(t *testing.T) {
	f := newFake(t)
	f.mutationPolls = 1
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "row_id": "i-Row1", "cells": "Status=Active\nBudget=99"}

	plan, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "row/docA1/grid-Projects/i-Row1", plan.Target)
	assert.JSONEq(t, `{"cells":{"Status":"Planned","Budget":"1200.5"}}`, string(plan.Before))
	assert.NotContains(t, string(plan.Before), "row-trap", "an email column is never read into a plan")

	_, err = s.ExecuteTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, "row:00000000000000000000000000000000"))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a stale plan is refused")

	res, err := s.ExecuteTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"row": map[string]any{"cells": []any{
		map[string]any{"column": "c-PStatus", "value": "Active"},
		map[string]any{"column": "c-PBudget", "value": "99"},
	}}}, f.lastBody("PUT", "/apis/v1/docs/docA1/tables/grid-Projects/rows/i-Row1"))
	assert.Equal(t, 2, countPolls(f))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUpdateRow, res.Undo.Tool)
	assert.Equal(t, "c-PStatus=Planned\nc-PBudget=1200.5", res.Undo.Params["cells"])

	_, err = s.PlanTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a change to the values already held is refused")

	undoPlan, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolUpdateRow, res.Undo.Params, ""))
	require.NoError(t, err)
	_, err = s.ExecuteTool(ctx, toolConfig("docA1"), req(toolUpdateRow, res.Undo.Params, undoPlan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, "Planned", f.rows["docA1/grid-Projects"][0]["values"].(map[string]any)["c-PStatus"])
}

func TestMutationNotApplied(t *testing.T) {
	f := newFake(t)
	f.mutationPolls = 1 << 30
	s := f.source()
	clock := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	s.sleep = func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil }
	ctx := context.Background()
	params := map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "row_id": "i-Row1", "cells": "Status=Active"}
	plan, err := s.PlanTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, ""))
	require.NoError(t, err)
	_, err = s.ExecuteTool(ctx, toolConfig("docA1"), req(toolUpdateRow, params, plan.Precondition))
	assert.Equal(t, "DeadlineExceeded", codeOf(err))
	assert.Contains(t, err.Error(), "not yet applied")
}
