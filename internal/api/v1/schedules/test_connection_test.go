package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// probeSource connects only when given the right password, the way a real source would refuse a wrong one.
type probeSource struct{}

func (probeSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	if c["host"] == nil || c["host"] == "" {
		return nil, pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "host", Message: "host is required"}}}
	}
	return c, nil
}

func (probeSource) Discover(_ context.Context, c plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	if c["host"] == "plain" && c["tls"] != false {
		return nil, errors.New("tls: first record does not look like a TLS handshake")
	}
	if c["password"] != "hunter2" {
		return nil, errors.New("password authentication failed")
	}
	name := "orders"
	return &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &name, Type: "Table"}}}, nil
}

func registerProbePlugin(t *testing.T) {
	t.Helper()
	if _, err := plugin.GetRegistry().Get("schedtest-probe"); err == nil {
		return
	}
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
		ID:         "schedtest-probe",
		ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}, {Name: "tls", Type: pluginsdk.FieldTypeBool, Default: "true"}},
	}, probeSource{}))
}

func doTestConnection(h *Handler, req TestConnectionRequest) (*httptest.ResponseRecorder, TestConnectionResponse) {
	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/test-connection", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	h.testConnection(rec, r)
	var resp TestConnectionResponse
	_ = json.NewDecoder(strings.NewReader(rec.Body.String())).Decode(&resp)
	return rec, resp
}

func TestTestConnection(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	registerProbePlugin(t)
	stored := storedSchedule("schedtest-probe")
	h, _, _ := newTestHandler(t, stored)

	t.Run("settings that fail validation never start the plugin", func(t *testing.T) {
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-probe", Config: map[string]interface{}{}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.False(t, resp.Valid)
		assert.Nil(t, resp.Result)
		require.Len(t, resp.Errors, 1)
		assert.Equal(t, "host", resp.Errors[0].Field)
	})

	t.Run("a server that speaks plain text names the setting, and TLS stays on", func(t *testing.T) {
		config := map[string]interface{}{"host": "plain", "password": "hunter2"}
		_, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-probe", Config: config})
		require.NotNil(t, resp.Result)
		assert.False(t, resp.Result.Succeeded)
		assert.Equal(t, &runs.LessSafeSetting{Reason: "plaintext", Setting: "tls", Value: false}, resp.Result.LessSafe)
		config["tls"] = false
		_, resp = doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-probe", Config: config})
		assert.True(t, resp.Result.Succeeded)
		assert.Nil(t, resp.Result.LessSafe)
	})

	t.Run("a pipeline that exists is not offered less in one press", func(t *testing.T) {
		_, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-probe", ScheduleID: stored.ID, Config: map[string]interface{}{"host": "plain", "password": "hunter2"}})
		require.NotNil(t, resp.Result)
		assert.False(t, resp.Result.Succeeded)
		assert.Nil(t, resp.Result.LessSafe)
	})

	t.Run("a refused connection reports the plugin's error", func(t *testing.T) {
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-probe", Config: map[string]interface{}{"host": "db", "password": "wrong"}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result)
		assert.False(t, resp.Result.Succeeded)
		assert.Equal(t, "password authentication failed", resp.Result.Error)
	})

	t.Run("an edited pipeline is tested with its stored secret", func(t *testing.T) {
		rec, resp := doTestConnection(h, TestConnectionRequest{
			PluginID:   "schedtest-probe",
			ScheduleID: stored.ID,
			Config:     map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask, "tags": []interface{}{"finance"}},
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result)
		assert.True(t, resp.Result.Succeeded)
		assert.Equal(t, 1, resp.Result.Tables)
		assert.NotContains(t, rec.Body.String(), "hunter2")
	})

	t.Run("an edited pipeline pointed somewhere else needs its secret typed again", func(t *testing.T) {
		rec, resp := doTestConnection(h, TestConnectionRequest{
			PluginID:   "schedtest-probe",
			ScheduleID: stored.ID,
			Config:     map[string]interface{}{"host": "db.example.com", "password": plugin.SensitiveMask},
		})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		assert.Nil(t, resp.Result, "the plugin never runs")
		assert.Contains(t, rec.Body.String(), "again")
		assert.NotContains(t, rec.Body.String(), "hunter2")
	})

	t.Run("an edited pipeline pointed somewhere else is tested with a secret typed again", func(t *testing.T) {
		rec, resp := doTestConnection(h, TestConnectionRequest{
			PluginID:   "schedtest-probe",
			ScheduleID: stored.ID,
			Config:     map[string]interface{}{"host": "db.example.com", "password": "hunter2"},
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result)
		assert.True(t, resp.Result.Succeeded)
	})

	t.Run("unknown plugin", func(t *testing.T) {
		rec, _ := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-nope"})
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

// twoDatabaseSource finds a table in each of two databases, as a PostgreSQL server with more than one application on it does.
type twoDatabaseSource struct{ probeSource }

func (twoDatabaseSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	orders, invoices := "orders", "invoices"
	return &plugin.DiscoveryResult{Assets: []asset.Asset{
		{Name: &orders, Type: "Table", Metadata: map[string]interface{}{"database": "shop"}},
		{Name: &invoices, Type: "Table", Metadata: map[string]interface{}{"database": "billing"}},
	}}, nil
}

// The test is where a person can still choose which database queries run in, before the first one fails.
func TestTestConnectionWarnsWhenQueriesHaveSeveralDatabases(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	for _, id := range []string{"postgresql", "risingwave"} {
		if _, err := plugin.GetRegistry().Get(id); err != nil {
			require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: id, SupportsQuery: true}, twoDatabaseSource{}))
		}
	}
	h, _, _ := newTestHandler(t, storedSchedule("risingwave"))

	rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "risingwave", Config: map[string]interface{}{"host": "db"}})
	require.NotNil(t, resp.Result, rec.Body.String())
	assert.True(t, resp.Result.Succeeded, "a warning does not fail the test")
	require.Len(t, resp.Result.Warnings, 1)
	assert.Contains(t, resp.Result.Warnings[0], "billing, shop")
	assert.Contains(t, resp.Result.Warnings[0], "Query Database")

	_, resp = doTestConnection(h, TestConnectionRequest{PluginID: "risingwave", Config: map[string]interface{}{"host": "db", "query_database": "shop"}})
	require.NotNil(t, resp.Result)
	assert.Empty(t, resp.Result.Warnings)

	_, resp = doTestConnection(h, TestConnectionRequest{PluginID: "postgresql", Config: map[string]interface{}{"host": "db"}})
	require.NotNil(t, resp.Result)
	assert.Empty(t, resp.Result.Warnings, "each query runs in the database its tables are in")
}

// quotingSource puts its whole config in every error, as some drivers do with a connection string.
type quotingSource struct{ probeSource }

func (quotingSource) Discover(_ context.Context, c plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return nil, fmt.Errorf("cannot connect with %v", c)
}

func TestTestConnectionNeverQuotesAStoredSecret(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	if _, err := plugin.GetRegistry().Get("schedtest-quoting"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
			ID:         "schedtest-quoting",
			ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}},
		}, quotingSource{}))
	}
	for _, key := range []string{"password", "Password"} {
		stored := storedSchedule("schedtest-quoting")
		delete(stored.Config, "password")
		stored.Config[key] = "hunter2"
		h, _, _ := newTestHandler(t, stored)
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-quoting", ScheduleID: stored.ID, Config: map[string]interface{}{"host": "db.internal", key: plugin.SensitiveMask}})
		require.NotNil(t, resp.Result, rec.Body.String())
		assert.Contains(t, resp.Result.Error, "db.internal")
		assert.NotContains(t, rec.Body.String(), "hunter2")
	}
}

// unansweringRunner fails every query with the config it was sent.
type unansweringRunner struct {
	dataquery.QueryRunner
	asked, stopped int
}

func (r *unansweringRunner) ExecuteQuery(_ context.Context, _ string, config map[string]any, _ pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	r.asked++
	return nil, fmt.Errorf("cannot open '%v' with %v", config["query_database"], config["password"])
}

func TestTestConnectionAsksASourceThatAnswersQueries(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	for id, source := range map[string]plugin.Source{"mysql": probeSource{}, "mariadb": quotingSource{}} {
		if _, err := plugin.GetRegistry().Get(id); err != nil {
			require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: id, SupportsQuery: true, ConfigSpec: []pluginsdk.ConfigField{
				{Name: "host"}, {Name: "query_database", Label: "Query Database"}, {Name: "password", Sensitive: true},
			}}, source))
		}
	}
	test := func(id string, queryable bool, scheduleID string) (*unansweringRunner, *runs.ConnectionTestResult, string) {
		stored := storedSchedule(id)
		stored.Queryable = queryable
		h, _, _ := newTestHandler(t, stored)
		runner := &unansweringRunner{}
		h.SetQueryRunner(func() (dataquery.QueryRunner, func()) { return runner, func() { runner.stopped++ } })
		if scheduleID != "" {
			scheduleID = stored.ID
		}
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: id, ScheduleID: scheduleID, Config: map[string]interface{}{"host": "db.internal", "query_database": "shoop", "password": "hunter2"}})
		require.NotNil(t, resp.Result, rec.Body.String())
		return runner, resp.Result, rec.Body.String()
	}

	runner, result, body := test("mysql", false, "")
	assert.Equal(t, 1, runner.stopped, "nothing stays connected to the source")
	assert.True(t, result.Succeeded, "it stops nobody from saving")
	require.Len(t, result.Warnings, 1)
	assert.Contains(t, result.Warnings[0], "check Query Database: cannot open 'shoop'")
	assert.NotContains(t, body, "hunter2")

	_, result, _ = test("mysql", true, "stored")
	assert.Len(t, result.Warnings, 1)
	runner, result, _ = test("mysql", false, "stored")
	assert.Empty(t, result.Warnings, "a pipeline that does not answer queries needs none to work")
	assert.Zero(t, runner.asked)
	runner, result, _ = test("mariadb", true, "")
	assert.False(t, result.Succeeded)
	assert.Zero(t, runner.asked, "what cannot be read is not asked")
}
