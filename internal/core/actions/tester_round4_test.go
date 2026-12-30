package actions

import (
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fourth round, by the same person who did not build this: whether a value that is free can be left out of the sentence.

// openTo is open for a tool that needs just the params in needs.
func (h *harness) openTo(target string, kind pluginsdk.TargetKind, params map[string]any, needs ...pluginsdk.ToolParam) string {
	h.t.Helper()
	h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Params = needs })
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target, p.TargetKind = target, kind }
	req := h.request("bob", "scale")
	req.Params = params
	p := h.propose(req)
	can, err := h.Can(h.t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(h.t, err)
	require.True(h.t, can[p.ID].DontAskAgain.Allowed, can[p.ID].DontAskAgain.Reason)
	_, free, _ := strings.Cut(can[p.ID].Says, " without asking, with ")
	return free
}

func textParam(name string, enum ...string) pluginsdk.ToolParam {
	p := pluginsdk.ToolParam{Name: name, Description: name, Type: pluginsdk.ParamString, Required: true, MaxLength: 255}
	if len(enum) > 0 {
		p.Type, p.Enum, p.MaxLength = pluginsdk.ParamEnum, enum, 0
	}
	return p
}

func TestTesterAFreeValueIsNamedHoweverItIsWritten(t *testing.T) {
	ns, name, label := textParam("namespace"), textParam("name"), textParam("label")
	for _, value := range []string{"payments api", "api payments", "payments.api", "api/", "/api", "api!", " api", "#payments", "deployment", "Deployment", "deployment/payments/api", "payments/api/x", ".", "api api", "API", "x"} {
		t.Run(value, func(t *testing.T) {
			h := newStanding(t)
			assert.Contains(t, h.openTo("deployment/payments/api", "kubernetes/deployment", map[string]any{"namespace": "payments", "name": "api", "label": value}, ns, name, label), "label")
		})
	}
}

// Each part of a target's name can say one thing, and so can its kind.
func TestTesterTwoChoicesThatEqualTheKindAreNotBothTheKind(t *testing.T) {
	h := newStanding(t)
	free := h.openTo("deployment/payments/api", "kubernetes/deployment", map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "scope": "deployment"},
		textParam("kind", "deployment", "statefulset"), textParam("namespace"), textParam("name"), textParam("scope", "deployment", "pod"))
	assert.Contains(t, free, "scope")
}

// The Snowflake plugin's grant_select: an MRN is in small letters, the names it is made of are as Snowflake stores them.
func TestTesterARoleThatIsWrittenLikeTheDatabaseIsNamed(t *testing.T) {
	for _, role := range []string{"analytics", "ANALYTICS", "reader"} {
		t.Run(role, func(t *testing.T) {
			h := newStanding(t)
			free := h.openTo("mrn://asset/table/snowflake/analytics.raw.orders", "snowflake/table", map[string]any{"database": "ANALYTICS", "schema": "RAW", "table": "ORDERS", "role": role},
				textParam("database"), textParam("schema"), textParam("table"), textParam("role"))
			assert.Contains(t, free, "role", "the next grant may be to any role")
			t.Log(free)
		})
	}
}

func TestTesterNamesThatHoldTheMarksBetweenNames(t *testing.T) {
	h := newStanding(t)
	assert.Equal(t, "any replicas except 0.", h.openTo("statefulset/pay.ments/web.api", "kubernetes/statefulset", map[string]any{"kind": "statefulset", "namespace": "pay.ments", "name": "web.api", "replicas": float64(3)},
		textParam("kind", "deployment", "statefulset"), textParam("namespace"), textParam("name"), pluginsdk.ToolParam{Name: "replicas", Description: "Replicas", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 20}))
}
