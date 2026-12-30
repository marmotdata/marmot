package pipelinetools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// binarySource is a plugin whose tools the local runner could run.
type binarySource struct{ plugin.Source }

func (binarySource) Binary() plugin.Binary { return plugin.Binary{Path: "/nowhere", SHA256: []byte{1}} }

type keyUsers struct {
	user.Service
	denied string
}

func (k *keyUsers) ValidateAPIKey(context.Context, string) (*user.User, error) {
	manages := user.Role{Name: "manages", Permissions: []user.Permission{{ResourceType: "ingestion", Action: "view"}, {ResourceType: "ingestion", Action: "manage"}, {ResourceType: "tool", Action: "manage"}}}
	return &user.User{ID: "3d5c1a52-0000-4000-8000-000000000001", Username: "ana", Active: true, Roles: []user.Role{manages}}, nil
}

func (k *keyUsers) Get(context.Context, string) (*user.User, error) {
	return &user.User{Username: "ana"}, nil
}

func (k *keyUsers) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	return resource+":"+action != k.denied, nil
}

type connectedRunner struct {
	idleRunner
	tools  *core.Store
	refuse error
	asked  map[string]any
	whys   []*core.Why
}

func (c *connectedRunner) ConnectionProblems(context.Context, *runs.Schedule, *core.Settings, []githubconnect.ToolRepository) []*core.Why {
	return c.whys
}

func (c *connectedRunner) Tools() *core.Store { return c.tools }

func (c *connectedRunner) Repositories(ctx context.Context, s *runs.Schedule) ([]githubconnect.ToolRepository, error) {
	if s.PluginID != "github" {
		return nil, githubconnect.ErrNotAvailable
	}
	return c.ConnectionRepositories(ctx, s.Config)
}

func (c *connectedRunner) ConnectionRepositories(_ context.Context, config map[string]any) ([]githubconnect.ToolRepository, error) {
	c.asked = config
	if c.refuse != nil {
		return nil, c.refuse
	}
	return []githubconnect.ToolRepository{{ID: 10, Name: "a", Private: true}, {ID: 11, Name: "b", Private: true}, {ID: 12, Name: "site"}}, nil
}

func TestPrivateRepositoriesAreChosenByName(t *testing.T) {
	db := pgtest.TempDB(t)
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "github", Name: "GitHub", SupportsTools: true, Tools: []pluginsdk.ToolSpec{
		{Name: "read_file", Risk: pluginsdk.RiskRead, Reversibility: pluginsdk.ReversibilityReadOnly}, {Name: "merge", Risk: pluginsdk.RiskCostly, Reversibility: pluginsdk.ReversibilityIrreversible},
	}}, binarySource{}))
	t.Cleanup(func() { registry.RemoveCore("github") })
	plugin.GetLoadState().MarkReady()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	s, err := schedules.CreateSchedule(t.Context(), "gh", "github", map[string]any{"owner": "acme", "connection": "grant"}, "", true, false, false, nil)
	require.NoError(t, err)
	other, err := schedules.CreateSchedule(t.Context(), "other", "elsewhere", nil, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ('3d5c1a52-0000-4000-8000-000000000001', 'ana', 'Ana')`)
	require.NoError(t, err)
	users, runner := &keyUsers{}, &connectedRunner{tools: core.NewStore(db, schedules)}
	h := NewHandler(runner, nil, schedules, users, nil, &config.Config{})
	ask := func(method, route, id, body string, out any) *httptest.ResponseRecorder {
		t.Helper()
		for _, rt := range h.Routes() {
			if rt.Method != method || rt.Path != route {
				continue
			}
			handler := rt.Handler
			for i := len(rt.Middleware) - 1; i >= 0; i-- {
				handler = rt.Middleware[i](handler)
			}
			req := httptest.NewRequestWithContext(t.Context(), method, "/", strings.NewReader(body))
			req.Header.Set("X-API-Key", "k")
			req.SetPathValue("pipeline", id)
			rec := httptest.NewRecorder()
			handler(rec, req)
			if out != nil && rec.Code == http.StatusOK {
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), out))
			}
			return rec
		}
		t.Fatalf("no route for %s %s", method, route)
		return nil
	}
	const one, listed, saved = "/api/v1/pipeline-tools/{pipeline}", "/api/v1/pipeline-tools/{pipeline}/repositories", "/api/v1/pipeline-tools/repositories"

	var tools PipelineTools
	rec := ask(http.MethodPut, one, s.ID, `{"tools":["read_file"],"triggers":{},"reads_only":true,"private_repositories":[11]}`, &tools)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body)
	assert.True(t, tools.Connection)
	for _, tool := range tools.Tools {
		assert.Equal(t, tool.Name == "merge", tool.Problem != "", "only a change has something in its way: %s", tool.Name)
	}
	var got Repositories
	require.Equal(t, http.StatusOK, ask(http.MethodGet, listed, s.ID, "", &got).Code)
	assert.True(t, got.CanRead.Allowed)
	assert.Equal(t, []Repository{{10, "a", true, false}, {11, "b", true, true}, {12, "site", false, false}}, got.Repositories)
	assert.Empty(t, got.Problems)
	runner.whys = []*core.Why{
		{Cause: core.CauseConnection, Pipeline: "gh", ID: s.ID, Connection: &githubconnect.Error{Reason: githubconnect.ReasonAppLacks, Missing: []string{"checks", "statuses"}}},
		{Cause: core.CauseConnection, Pipeline: "gh", ID: s.ID, Repo: "b", Connection: &githubconnect.Error{Reason: githubconnect.ReasonPersonLost, Person: "ana-gh"}},
	}
	require.Equal(t, http.StatusOK, ask(http.MethodGet, listed, s.ID, "", &got).Code)
	require.Len(t, got.Problems, 2)
	assert.Equal(t, "app_lacks", got.Problems[0].Code)
	assert.Equal(t, "/settings/integrations", got.Problems[0].Path)
	assert.Contains(t, got.Problems[0].Reason, "may not read checks and commit statuses")
	assert.Contains(t, got.Problems[1].Reason, "ana-gh")
	assert.Contains(t, got.Problems[1].Path, s.ID)
	runner.whys, got = nil, Repositories{}
	require.Equal(t, http.StatusOK, ask(http.MethodPut, one, s.ID, `{"tools":["read_file"],"triggers":{}}`, nil).Code)
	require.Equal(t, http.StatusOK, ask(http.MethodGet, listed, s.ID, "", &got).Code)
	assert.True(t, got.Repositories[1].Chosen, "a save that does not name them leaves them")

	var details []string
	rows, err := db.Query(t.Context(), `SELECT body::text FROM task_action_events ORDER BY 1`)
	require.NoError(t, err)
	for rows.Next() {
		var body string
		require.NoError(t, rows.Scan(&body))
		details = append(details, body)
	}
	require.NoError(t, rows.Err())
	require.Len(t, details, 2)
	assert.Equal(t, 1, strings.Count(strings.Join(details, ""), `private_repositories"`), "who chose which is in the action log, once")

	got = Repositories{}
	require.Equal(t, http.StatusOK, ask(http.MethodPost, saved, "", `{"connection":"a-new-grant"}`, &got).Code)
	assert.Equal(t, map[string]any{"connection": "a-new-grant"}, runner.asked)
	require.Len(t, got.Repositories, 3)
	for _, r := range got.Repositories {
		assert.False(t, r.Chosen)
	}
	runner.refuse = &githubconnect.Error{Reason: githubconnect.ReasonConnectAgain, Message: "connect to GitHub again"}
	got = Repositories{}
	require.Equal(t, http.StatusOK, ask(http.MethodGet, listed, s.ID, "", &got).Code)
	assert.Empty(t, got.Repositories)
	assert.Equal(t, "connect_again", got.CanRead.Code)
	assert.Equal(t, "Connect to GitHub again", got.CanRead.Reason)
	assert.Equal(t, http.StatusConflict, ask(http.MethodGet, listed, other.ID, "", nil).Code)

	for _, denied := range []string{"tool:manage", "ingestion:manage"} {
		users.denied = denied
		assert.Equal(t, http.StatusForbidden, ask(http.MethodGet, listed, s.ID, "", nil).Code, denied)
		assert.Equal(t, http.StatusForbidden, ask(http.MethodPost, saved, "", `{"connection":"a-new-grant"}`, nil).Code, denied)
	}
}
