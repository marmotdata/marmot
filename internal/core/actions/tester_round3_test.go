package actions

import (
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The third round, by the same person who did not build this.

// open is what the sentence for a change of tool, planned as target, says a later one may differ in.
func (h *harness) open(tool, target string, kind pluginsdk.TargetKind, extra pluginsdk.ToolParam, params map[string]any) string {
	h.t.Helper()
	h.hub.respecify(tool, func(s *pluginsdk.ToolSpec) { s.Params = append([]pluginsdk.ToolParam{extra}, s.Params...) })
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target, p.TargetKind = target, kind }
	req := h.request("bob", tool)
	for k, v := range params {
		req.Params[k] = v
	}
	p := h.propose(req)
	can, err := h.Can(h.t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(h.t, err)
	require.True(h.t, can[p.ID].DontAskAgain.Allowed, can[p.ID].DontAskAgain.Reason)
	_, free, _ := strings.Cut(can[p.ID].Says, " without asking, with ")
	return free
}

// The Kubernetes plugin's scale and rollout_restart need a kind, which is the first part of the target's name.
func TestTesterTheSentenceDoesNotCallTheKindFree(t *testing.T) {
	h := newStanding(t)
	kind := pluginsdk.ToolParam{Name: "kind", Description: "Kind", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{"deployment", "statefulset"}}
	assert.Equal(t, "any replicas except 0.", h.open("scale", "deployment/payments/api", "kubernetes/deployment", kind, map[string]any{"kind": "deployment"}))
}

// Targets as plugins that exist write them. The rule holds for exactly this one.
func TestTesterTheSentenceKnowsTheTargetsOfThePlugins(t *testing.T) {
	id := func(name string) pluginsdk.ToolParam {
		return pluginsdk.ToolParam{Name: name, Description: "Which", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1 << 52}
	}
	for name, tc := range map[string]struct {
		target string
		param  string
		value  float64
	}{
		"github, an issue":           {"payments/api#12", "number", 12},
		"github, a long number":      {"payments/api#12345678", "number", 12345678},
		"databricks, a job":          {"payments/api/987654321", "job_id", 987654321},
		"github, a comment":          {"payments/api comment 12", "comment_id", 12},
		"gitlab, a merge request":    {"payments/api!12", "iid", 12},
		"snowflake, a table by name": {"mrn://asset/table/snowflake/payments.api.12", "part", 12},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			assert.Equal(t, "any replicas except 0.", h.open("scale", tc.target, "x/thing", id(tc.param), map[string]any{tc.param: tc.value}))
		})
	}
}

func TestTesterValuesThatAreFreeAreStillNamed(t *testing.T) {
	text := pluginsdk.ToolParam{Name: "label", Description: "Label", Type: pluginsdk.ParamString, Required: true, MaxLength: 200}
	for _, value := range []string{"deployment", "payments", "api", "pay", "payments/api", "/", "12", "3", ""} {
		t.Run(value, func(t *testing.T) {
			h := newStanding(t)
			assert.Contains(t, h.open("scale", "deployment/payments/api", "kubernetes/deployment", text, map[string]any{"label": value}), "label")
		})
	}
}
