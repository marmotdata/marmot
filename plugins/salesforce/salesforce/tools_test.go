package salesforce

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const caseSOQL = "SELECT Id, CaseNumber, Status, OwnerId, IsClosed, SystemModstamp FROM Case WHERE CaseNumber = '00001026' LIMIT 1"

func toolConfig(f *fakeOrg) pluginsdk.RawConfig {
	return f.config(pluginsdk.RawConfig{"tools": map[string]any{
		"count_objects": []any{"Case"},
		"reports":       []any{idReportInv},
		"case_queues":   []any{idQueue[:15]},
	}})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ops@example.com", Origin: testOrigin}
}

func (f *fakeOrg) caseRow(owner, status, stamp string) {
	f.query(caseSOQL, map[string]any{"attributes": map[string]any{"type": "Case"}, "Id": idCase, "CaseNumber": "00001026", "Status": status, "OwnerId": owner, "IsClosed": false, "SystemModstamp": stamp})
}

func codeOf_(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestSetCaseStatusPlanExecuteUndo(t *testing.T) {
	f := newFake(t)
	f.caseRow(idQueue, "New", "2026-12-20T10:00:00.250+0000")
	f.on(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase, "", 204, nil)
	s, cfg := f.source(), toolConfig(f)

	req := request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "working"})
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Equal(t, "modstamp:2026-12-20T10:00:00.250+0000", plan.Precondition)
	assert.JSONEq(t, `{"status":"New"}`, string(plan.Before))
	assert.JSONEq(t, `{"status":"Working"}`, string(plan.After), "the picklist's own spelling is used")
	assert.Empty(t, f.calls(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase), "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	patches := f.calls(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase)
	require.Len(t, patches, 1)
	assert.JSONEq(t, `{"Status":"Working"}`, patches[0].Body)
	assert.Equal(t, "Sun, 20 Dec 2026 10:00:01 GMT", patches[0].Header.Get("If-Unmodified-Since"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolSetCaseStatus, res.Undo.Tool)
	assert.Equal(t, map[string]any{"case_number": "00001026", "status": "New"}, res.Undo.Params)

	// The Case changed after the plan: refused before any write.
	f.caseRow(idQueue, "New", "2026-12-20T10:05:00.000+0000")
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf_(err))
	assert.Len(t, f.calls(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase), 1)

	// Salesforce's own check refuses a change that slipped in between the read and the write.
	f.caseRow(idQueue, "New", "2026-12-20T10:00:00.250+0000")
	f.on(http.MethodPatch, apiPrefix+"/sobjects/Case/"+idCase, "", 412, []any{map[string]any{"message": "modified", "errorCode": "PRECONDITION_FAILED"}})
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf_(err))
}

func TestSetCaseStatusRefusals(t *testing.T) {
	f := newFake(t)
	s, cfg := f.source(), toolConfig(f)

	f.caseRow(idOtherQ, "New", "2026-12-20T10:00:00.000+0000")
	_, err := s.PlanTool(context.Background(), cfg, request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "Working"}))
	assert.Equal(t, codes.PermissionDenied, codeOf_(err), "a Case another queue owns")

	f.caseRow(idQueue, "New", "2026-12-20T10:00:00.000+0000")
	_, err = s.PlanTool(context.Background(), cfg, request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "Deleted"}))
	assert.Equal(t, codes.InvalidArgument, codeOf_(err), "a status outside the picklist")
	_, err = s.PlanTool(context.Background(), cfg, request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "New"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf_(err), "the status it already has")

	f.query(caseSOQL)
	_, err = s.PlanTool(context.Background(), cfg, request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "Working"}))
	assert.Equal(t, codes.NotFound, codeOf_(err))

	// No queues allowed: no writes at all.
	f.caseRow(idQueue, "New", "2026-12-20T10:00:00.000+0000")
	_, err = s.PlanTool(context.Background(), f.config(nil), request(toolSetCaseStatus, map[string]any{"case_number": "00001026", "status": "Working"}))
	assert.Equal(t, codes.PermissionDenied, codeOf_(err))
}

func TestAddCaseComment(t *testing.T) {
	f := newFake(t)
	f.caseRow(idQueue, "Working", "2026-12-20T10:00:00.000+0000")
	f.on(http.MethodPost, apiPrefix+"/sobjects/CaseComment/", "", 201, map[string]any{"id": "00a000000000001AAA", "success": true, "errors": []any{}})
	s, cfg := f.source(), toolConfig(f)

	req := request(toolAddCaseComment, map[string]any{"case_number": "00001026", "comment": "Orders table is late.\nSee the run."})
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	posts := f.calls(http.MethodPost, apiPrefix+"/sobjects/CaseComment/")
	require.Len(t, posts, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(posts[0].Body), &body))
	assert.Equal(t, idCase, body["ParentId"])
	assert.Equal(t, false, body["IsPublished"], "comments are private")
	assert.Equal(t, "Orders table is late.\nSee the run.\n\n[Posted by Marmot, task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10]", body["CommentBody"])
}

func TestCountRecords(t *testing.T) {
	f := newFake(t)
	s, cfg := f.source(), toolConfig(f)
	f.on(http.MethodGet, apiPrefix+"/query/", "SELECT COUNT() FROM Case WHERE Priority = 'High'", 200, map[string]any{"totalSize": 7, "done": true, "records": []any{}})
	res, err := s.ExecuteTool(context.Background(), cfg, request(toolCountRecords, map[string]any{"object": "case", "field": "priority", "operator": "=", "value": "High"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"object":"Case","field":"Priority","operator":"=","value":"High","count":7}`, string(res.Output))
	assert.False(t, res.Untrusted)

	f.on(http.MethodGet, apiPrefix+"/query/", "SELECT COUNT() FROM Case WHERE IsEscalated = true", 200, map[string]any{"totalSize": 2, "done": true, "records": []any{}})
	_, err = s.ExecuteTool(context.Background(), cfg, request(toolCountRecords, map[string]any{"object": "Case", "field": "IsEscalated", "operator": "=", "value": "true"}))
	require.NoError(t, err)
	f.on(http.MethodGet, apiPrefix+"/query/", "SELECT COUNT() FROM Case WHERE CreatedDate >= 2026-12-01T00:00:00Z", 200, map[string]any{"totalSize": 3, "done": true, "records": []any{}})
	_, err = s.ExecuteTool(context.Background(), cfg, request(toolCountRecords, map[string]any{"object": "Case", "field": "CreatedDate", "operator": ">=", "value": "2026-12-01T00:00:00Z"}))
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		params map[string]any
		code   codes.Code
	}{
		"object not allowed":     {map[string]any{"object": "Account", "field": "Name", "operator": "=", "value": "x"}, codes.PermissionDenied},
		"unknown field":          {map[string]any{"object": "Case", "field": "Nope", "operator": "=", "value": "x"}, codes.NotFound},
		"not filterable":         {map[string]any{"object": "Case", "field": "Description", "operator": "=", "value": "x"}, codes.InvalidArgument},
		"boolean takes booleans": {map[string]any{"object": "Case", "field": "IsEscalated", "operator": "=", "value": "true OR Id != null"}, codes.InvalidArgument},
		"date shape":             {map[string]any{"object": "Case", "field": "CreatedDate", "operator": ">", "value": "TODAY OR Id != null"}, codes.InvalidArgument},
		"null with less than":    {map[string]any{"object": "Case", "field": "Priority", "operator": "<", "value": ""}, codes.InvalidArgument},
		"like on a checkbox":     {map[string]any{"object": "Case", "field": "IsEscalated", "operator": "LIKE", "value": "t%"}, codes.InvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.ExecuteTool(context.Background(), cfg, request(toolCountRecords, tc.params))
			assert.Equal(t, tc.code, codeOf_(err))
		})
	}

	// A text value is one literal however it is written.
	f.on(http.MethodGet, apiPrefix+"/query/", `SELECT COUNT() FROM Case WHERE Priority = 'x\' OR Id != null'`, 200, map[string]any{"totalSize": 0, "done": true, "records": []any{}})
	_, err = s.ExecuteTool(context.Background(), cfg, request(toolCountRecords, map[string]any{"object": "Case", "field": "Priority", "operator": "=", "value": "x' OR Id != null"}))
	require.NoError(t, err)
}

func TestReportResults(t *testing.T) {
	f := newFake(t)
	s, cfg := f.source(), toolConfig(f)
	rows := []any{}
	for i := 0; i < 60; i++ {
		rows = append(rows, map[string]any{"dataCells": []any{map[string]any{"label": "INV-1", "value": "a01"}, map[string]any{"label": "USD 10.00", "value": map[string]any{"amount": 10}}}})
	}
	f.on(http.MethodGet, apiPrefix+"/analytics/reports/"+idReportInv, "", 200, map[string]any{
		"attributes":             map[string]any{"reportName": "Open invoices", "reportId": idReportInv},
		"allData":                true,
		"reportMetadata":         map[string]any{"detailColumns": []any{"Invoice__c.Name", "Invoice__c.Total__c"}, "aggregates": []any{"RowCount"}},
		"reportExtendedMetadata": map[string]any{"detailColumnInfo": map[string]any{"Invoice__c.Name": map[string]any{"label": "Invoice Name"}, "Invoice__c.Total__c": map[string]any{"label": "Total"}}, "aggregateColumnInfo": map[string]any{"RowCount": map[string]any{"label": "Record Count"}}},
		"factMap":                map[string]any{"T!T": map[string]any{"rows": rows, "aggregates": []any{map[string]any{"label": "60", "value": 60}}}},
	})
	res, err := s.ExecuteTool(context.Background(), cfg, request(toolReportResults, map[string]any{"report_id": idReportInv}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Name      string            `json:"name"`
		Columns   []string          `json:"columns"`
		Totals    map[string]string `json:"totals"`
		Rows      [][]string        `json:"rows"`
		Truncated bool              `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Open invoices", out.Name)
	assert.Equal(t, []string{"Invoice Name", "Total"}, out.Columns)
	assert.Equal(t, map[string]string{"Record Count": "60"}, out.Totals)
	assert.Len(t, out.Rows, maxReportRows)
	assert.True(t, out.Truncated)
	assert.Equal(t, "true", f.calls(http.MethodGet, apiPrefix+"/analytics/reports/"+idReportInv)[0].Query.Get("includeDetails"))

	_, err = s.ExecuteTool(context.Background(), cfg, request(toolReportResults, map[string]any{"report_id": idReportAcc}))
	assert.Equal(t, codes.PermissionDenied, codeOf_(err))
}
