package github

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// triageStub is issue 5 of acme/ci, whose labels and assignees change as GitHub's endpoints change them.
type triageStub struct {
	*stubGitHub
	labels    []string
	assignees []string
	updated   string
}

func newTriageStub(t *testing.T) *triageStub {
	ts := &triageStub{stubGitHub: newStub(t), labels: []string{"bug"}, assignees: []string{"ada"}, updated: "2026-12-01T10:00:00Z"}
	issueJSON := func() map[string]any {
		var labels, assignees []any
		for _, l := range ts.labels {
			labels = append(labels, map[string]any{"name": l})
		}
		for _, a := range ts.assignees {
			assignees = append(assignees, map[string]any{"login": a})
		}
		return map[string]any{"number": 5, "title": "Orders late", "state": "open", "labels": labels, "assignees": assignees,
			"user": map[string]any{"login": "grace"}, "updated_at": ts.updated}
	}
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	labelList := func() []any {
		var out []any
		for _, l := range ts.labels {
			out = append(out, map[string]any{"name": l})
		}
		return out
	}
	ts.handle("GET /repos/acme/ci/issues/5", func(w http.ResponseWriter, _ *http.Request) { write(w, issueJSON()) })
	ts.json("GET /repos/acme/ci/labels/Needs%20Triage", 200, map[string]any{"name": "needs triage"})
	ts.handle("POST /repos/acme/ci/issues/5/labels", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Labels []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		ts.labels = append(ts.labels, body.Labels...)
		write(w, labelList())
	})
	ts.handle("DELETE /repos/acme/ci/issues/5/labels/needs%20triage", func(w http.ResponseWriter, _ *http.Request) {
		ts.labels = slices.DeleteFunc(ts.labels, func(l string) bool { return l == "needs triage" })
		write(w, labelList())
	})
	ts.json("GET /repos/acme/ci/assignees/grace", 204, nil)
	ts.handle("POST /repos/acme/ci/issues/5/assignees", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Assignees []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		ts.assignees = append(ts.assignees, body.Assignees...)
		write(w, issueJSON())
	})
	ts.handle("DELETE /repos/acme/ci/issues/5/assignees", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Assignees []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		ts.assignees = slices.DeleteFunc(ts.assignees, func(a string) bool { return slices.Contains(body.Assignees, a) })
		write(w, issueJSON())
	})
	return ts
}

var allowRepo = map[string]any{"repos": []string{"ci"}}

func TestAddLabelAndUndo(t *testing.T) {
	ts := newTriageStub(t)
	e := ts.engine(t, allowRepo)
	plan, result := stubPlanAndExecute(t, ts.stubGitHub, e, request(toolAddLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "Needs Triage"}))
	assert.Equal(t, labelsDigest([]string{"bug"})+"@2026-12-01T10:00:00Z", plan.Precondition)
	assert.JSONEq(t, `{"labels":["bug","needs triage"]}`, string(plan.After))
	assert.Equal(t, []string{"bug", "needs triage"}, ts.labels, "the label's own spelling is used")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolRemoveLabel, result.Undo.Tool)
	require.NoError(t, pluginsdk.ValidateParams(specNamed(t, toolRemoveLabel), result.Undo.Params))

	_, err := e.Plan(context.Background(), request(toolAddLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "NEEDS TRIAGE"}))
	require.ErrorContains(t, err, "already has the label")

	_, undone := stubPlanAndExecute(t, ts.stubGitHub, e, stamped(result.Undo))
	assert.Equal(t, []string{"bug"}, ts.labels)
	assert.Equal(t, toolAddLabel, undone.Undo.Tool)
}

func TestLabelToolsRefuse(t *testing.T) {
	ts := newTriageStub(t)
	_, err := ts.engine(t, nil).Plan(context.Background(), request(toolAddLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "x"}))
	require.ErrorIs(t, err, ErrOutOfScope)
	e := ts.engine(t, allowRepo)
	_, err = e.Plan(context.Background(), request(toolAddLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "invented"}))
	require.ErrorContains(t, err, "tools never create one")
	_, err = e.Plan(context.Background(), request(toolRemoveLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "invented"}))
	require.ErrorContains(t, err, "has no label")

	plan, err := e.Plan(context.Background(), request(toolRemoveLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "BUG"}))
	require.NoError(t, err)
	ts.updated = "2026-12-01T11:00:00Z"
	req := request(toolRemoveLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "BUG"})
	req.Precondition = plan.Precondition
	_, err = e.Execute(context.Background(), req)
	require.ErrorIs(t, err, ErrStale)
	assert.Zero(t, ts.writes())
}

func TestAssignAndUnassign(t *testing.T) {
	ts := newTriageStub(t)
	e := ts.engine(t, allowRepo)
	plan, result := stubPlanAndExecute(t, ts.stubGitHub, e, request(toolAssignIssue, map[string]any{"repo": "ci", "number": int64(5), "assignee": "grace"}))
	assert.Equal(t, "ada@2026-12-01T10:00:00Z", plan.Precondition)
	assert.NotEmpty(t, plan.Warnings)
	assert.Equal(t, []string{"ada", "grace"}, ts.assignees)
	require.Equal(t, toolUnassignIssue, result.Undo.Tool)

	_, undone := stubPlanAndExecute(t, ts.stubGitHub, e, stamped(result.Undo))
	assert.Equal(t, []string{"ada"}, ts.assignees, "only the one assignee goes")
	assert.Equal(t, toolAssignIssue, undone.Undo.Tool)

	_, err := e.Plan(context.Background(), request(toolAssignIssue, map[string]any{"repo": "ci", "number": int64(5), "assignee": "mallory"}))
	require.ErrorContains(t, err, "cannot be assigned")
	_, err = e.Plan(context.Background(), request(toolAssignIssue, map[string]any{"repo": "ci", "number": int64(5), "assignee": "ADA"}))
	require.ErrorContains(t, err, "already assigned")
	_, err = e.Plan(context.Background(), request(toolUnassignIssue, map[string]any{"repo": "ci", "number": int64(5), "assignee": "grace"}))
	require.ErrorContains(t, err, "is not assigned")
}
