package pipelinetools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
)

type idleRunner struct{ Runner }

func (idleRunner) State() localrunner.State { return localrunner.State{} }

// The edit form tells from these beforehand whether saving takes the pipeline's secret again.
func TestTheListsThatMayChangeBesideAKeptSecret(t *testing.T) {
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "zendesk", Tools: []pluginsdk.ToolSpec{{Name: "get_ticket", Risk: pluginsdk.RiskRead, Reversibility: pluginsdk.ReversibilityReadOnly}, {Name: "reply", Risk: pluginsdk.RiskBounded}}}, nil))
	t.Cleanup(func() { registry.RemoveCore("zendesk") })
	lists := []string{"tools.groups", "tools.brands"}
	for name, tc := range map[string]struct {
		perms, on     []string
		free, secrets []string
	}{
		"a tool manager while only reads are on": {[]string{"tool:manage"}, []string{"get_ticket"}, lists, nil},
		"a tool manager with a change on":        {[]string{"tool:manage"}, []string{"get_ticket", "reply"}, nil, lists},
		"someone who may not manage tools":       {nil, []string{"get_ticket"}, nil, nil},
	} {
		r := httptest.NewRequestWithContext(context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("1", "x", nil, tc.perms)), http.MethodGet, "/", nil)
		out := (&Handler{runner: idleRunner{}}).describe(r, &runs.Schedule{ID: "7", Name: "desk", PluginID: "zendesk"}, &core.Settings{Tools: tc.on}, map[string]string{})
		assert.ElementsMatch(t, tc.free, out.FreeLists, name)
		assert.ElementsMatch(t, tc.secrets, out.SecretLists, name)
	}
}

func TestWithoutPaths(t *testing.T) {
	for in, want := range map[string]string{
		"reading /var/lib/marmot/local-runner/policy.yaml: permission denied": "reading policy.yaml: permission denied",
		`the file "/var/lib/marmot/audit.jsonl" is gone`:                      `the file "audit.jsonl" is gone`,
		"open (/a/b/c.jsonl), then /d/e.jsonl":                                "open (c.jsonl), then e.jsonl",
		`reading C:\ProgramData\marmot\policy.yaml failed`:                    `reading policy.yaml failed`,
		"see https://marmotdata.io/docs/runner for more":                      "see https://marmotdata.io/docs/runner for more",
		"orders/put_count is not served":                                      "orders/put_count is not served",
		"":                                                                    "",
	} {
		assert.Equal(t, want, withoutPaths(in))
	}
}
