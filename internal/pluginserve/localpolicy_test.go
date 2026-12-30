package pluginserve

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

var localSpecs = []pluginsdk.ToolSpec{
	{Name: "status", Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead},
	{Name: "scale", Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Params: []pluginsdk.ToolParam{{Name: "replicas", Type: pluginsdk.ParamInt, Min: 0, Max: 50}}},
	{Name: "restart", Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded},
	{Name: "drain", Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly},
	{Name: "purge", Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly},
	{Name: "drop", Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskDestructive},
	{Name: "failover", Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskDestructive},
}

func effective(t *testing.T, tier3 int, file string) (*Policy, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	require.NoError(t, os.WriteFile(path, []byte(file), 0o600))
	lp, err := LoadLocalPolicy(path)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(localSpecs))
	for _, s := range localSpecs {
		names = append(names, s.Name)
	}
	return lp.Effective(tier3, []LocalPolicySource{{Name: "prod cluster", Tools: names, Specs: localSpecs, Triggers: map[string]TriggerPolicy{"unhealthy": {}}}})
}

func approvalsOf(t *testing.T, p *Policy) map[string]int {
	t.Helper()
	out := map[string]int{}
	for name, tp := range p.Sources["prod cluster"].Tools {
		if name == "status" {
			require.Nil(t, tp.Approvals, "a read takes no approval")
			continue
		}
		require.NotNil(t, tp.Approvals)
		out[name] = *tp.Approvals
	}
	return out
}

func TestTheDefaultLocalPolicyAsksForEveryChange(t *testing.T) {
	p, err := effective(t, 2, DefaultLocalPolicy)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"scale": 1, "restart": 1, "drain": 1, "purge": 1, "drop": 2, "failover": 2}, approvalsOf(t, p))
	assert.False(t, *p.Sources["prod cluster"].Query, "queries are never the local runner's")
	assert.Equal(t, 15*time.Minute, p.Approvals.MaxAge)
	assert.True(t, p.Approvals.SoleAdmin, "one admin is enough on an instance with nobody else, without lowering the two above")
	assert.Equal(t, defaultTriggerCooldown, p.Sources["prod cluster"].Triggers["unhealthy"].Cooldown)

	// An empty file means the same, and how many people the highest risk needs is the caller's.
	p, err = effective(t, 1, "")
	require.NoError(t, err)
	assert.Equal(t, 1, approvalsOf(t, p)["drop"])
	for _, n := range []int{0, 3} {
		_, err = effective(t, n, "")
		require.Error(t, err)
	}
}

func TestTheLocalPolicyFileCannotTakeApprovalAway(t *testing.T) {
	// The default of none reaches only what is both the lowest risk and undoable.
	p, err := effective(t, 2, "defaults: {approvals: 0}")
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"scale": 0, "restart": 1, "drain": 1, "purge": 1, "drop": 2, "failover": 2}, approvalsOf(t, p))

	for tool, approvals := range map[string]string{"restart": "0", "drain": "0", "purge": "0", "drop": "0", "failover": "1"} {
		_, err := effective(t, 2, "sources: {prod cluster: {tools: {"+tool+": {approvals: "+approvals+"}}}}")
		require.ErrorIs(t, err, ErrLocalPolicy, tool)
		assert.Contains(t, err.Error(), tool)
	}
	// A file that does not say a sole admin will do asks for two people.
	for _, file := range []string{"", "approvals: {trust: marmot}", "approvals: {trust: marmot, sole_admin: false}"} {
		p, err = effective(t, 2, file)
		require.NoError(t, err)
		assert.False(t, p.Approvals.SoleAdmin, file)
	}
	// Nor by removing the approvals section, or trusting something else.
	p, err = effective(t, 2, "deny: []")
	require.NoError(t, err)
	require.NotNil(t, p.Approvals)
	assert.Equal(t, ApprovalTrustMarmot, p.Approvals.Trust)
	_, err = effective(t, 2, "approvals: {trust: nobody}")
	require.ErrorIs(t, err, ErrLocalPolicy)
}

func TestTheLocalPolicyFileNarrows(t *testing.T) {
	p, err := effective(t, 2, `
deny: ["*/dr*", "prod cluster/unhealthy"]
sources:
  prod cluster:
    actors: ["user:*"]
    tools:
      scale: {approvals: 2, params: {replicas: {max: 5}}}
  another: {tools: {anything: {}}}
`)
	require.NoError(t, err)
	got := approvalsOf(t, p)
	assert.Equal(t, map[string]int{"scale": 2, "restart": 1, "purge": 1, "failover": 2}, got)
	assert.Empty(t, p.Sources["prod cluster"].Triggers)
	assert.EqualValues(t, 5, *p.Sources["prod cluster"].Tools["scale"].Params["replicas"].Max)
	assert.Equal(t, []string{"user:*"}, p.Sources["prod cluster"].Actors)
	assert.NotContains(t, p.Sources, "another")

	for name, bad := range map[string]string{
		"unknown key":          "denied: []",
		"deny without a slash": "deny: [scale]",
		"tool not there":       "sources: {prod cluster: {tools: {explode: {}}}}",
		"parameter not there":  "sources: {prod cluster: {tools: {scale: {params: {pods: {max: 1}}}}}}",
		"queries":              "sources: {prod cluster: {query: true}}",
		"too many":             "defaults: {approvals: 3}",
	} {
		_, err := effective(t, 2, bad)
		require.ErrorIs(t, err, ErrLocalPolicy, name)
	}

	// Naming a tool in the file does not switch it on.
	path := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, os.WriteFile(path, []byte("sources: {s: {tools: {scale: {}}}}"), 0o600))
	lp, err := LoadLocalPolicy(path)
	require.NoError(t, err)
	p, err = lp.Effective(2, []LocalPolicySource{{Name: "s", Tools: []string{"restart"}, Specs: localSpecs}})
	require.NoError(t, err)
	assert.Len(t, p.Sources["s"].Tools, 1)
}

func TestRulesForAnEarlierNameStillApply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
deny: ["old/restart", "new/drain", "middle/purge"]
sources:
  old:
    actors: ["user:*"]
    tools:
      scale: {approvals: 2, params: {replicas: {max: 5}}}
      gone_since: {approvals: 1}
      drop: {approvals: 1}
  middle:
    tools:
      scale: {approvals: 1, approvers: [ann], params: {replicas: {max: 3}}}
  new:
    origins: ["task_run:*"]
    tools:
      scale: {approvals: 1, params: {replicas: {min: 2}}}
`), 0o600))
	lp, err := LoadLocalPolicy(path)
	require.NoError(t, err)
	src := LocalPolicySource{Name: "new", FormerNames: []string{"old", "never named", "middle"}, Tools: []string{"scale", "restart", "drain", "purge", "drop"}, Specs: localSpecs, Triggers: map[string]TriggerPolicy{}}
	p, err := lp.Effective(2, []LocalPolicySource{src})
	require.NoError(t, err)
	sp := p.Sources["new"]
	assert.ElementsMatch(t, []string{"scale", "drop"}, slices.Collect(maps.Keys(sp.Tools)), "any name's deny counts")

	allowed := func(actor, origin string, replicas int) error {
		return sp.allowTool(sp.Tools["scale"], &pb.Query{Tool: "scale", Actor: actor, Origin: origin}, map[string]any{"replicas": replicas}, localSpecs, "")
	}
	require.NoError(t, allowed("user:a", "task_run:1", 3))
	require.Error(t, allowed("task:a", "task_run:1", 3), "the first name's actors")
	require.Error(t, allowed("user:a", "chat:1", 3), "the new name's origins")
	require.Error(t, allowed("user:a", "task_run:1", 4), "the middle name's limit")
	require.Error(t, allowed("user:a", "task_run:1", 1), "the new name's limit")
	require.Len(t, sp.Former, 2)
	assert.Equal(t, []approvalNeed{{required: 2}, {required: 1, approvers: []string{"ann"}}}, sp.formerNeeds("scale"))
	assert.Equal(t, 2, sp.formerNeeds("drop")[0].required, "what the tool calls for, where the old rules ask for less")
	summary := p.summarise("new", true, localSpecs).Tools
	i := slices.IndexFunc(summary, func(s ToolSummary) bool { return s.Name == "scale" })
	assert.Equal(t, 2, summary[i].Approvals)
	assert.Equal(t, []string{"ann"}, summary[i].Approvers)

	src.FormerNames = nil
	p, err = lp.Effective(2, []LocalPolicySource{src})
	require.NoError(t, err)
	assert.Empty(t, p.Sources["new"].Former)
	assert.Contains(t, p.Sources["new"].Tools, "restart")
}
