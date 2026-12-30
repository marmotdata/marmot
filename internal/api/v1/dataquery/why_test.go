package dataquery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestTheQueryPageHearsWhyASourceAnswersNothing(t *testing.T) {
	db := pgtest.TempDB(t)
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "whyasks", Name: "Asks", SupportsQuery: true}, nil))
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "whynot", Name: "Asks not"}, nil))
	t.Cleanup(func() { registry.RemoveCore("whyasks"); registry.RemoveCore("whynot") })
	_, err := db.Exec(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, queryable, served_by_type, served_by_id) VALUES
		('off', 'whyasks', '', false, NULL, NULL), ('on', 'whyasks', '', true, NULL, NULL), ('cannot', 'whynot', '', true, NULL, NULL), ('away', 'whyasks', '', true, 'user', gen_random_uuid())`)
	require.NoError(t, err)
	p, ok := NewScheduleSourceProvider(runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))).(dataquery.Explainer)
	require.True(t, ok)
	person := auth.NewServiceAccountPrincipal("1", "person", nil, []string{"assets:query", "ingestion:view"})
	key := auth.NewServiceAccountPrincipal("2", "key", nil, []string{"assets:query"})
	nothing := func(name string) string {
		return `There is no pipeline "` + name + `" that you can use. Check its name, or ask an administrator.`
	}
	for name, tc := range map[string]struct {
		err         error
		status      int
		person, key string
	}{
		"gone":   {dataquery.ErrSourceNotFound, http.StatusNotFound, nothing("gone"), nothing("gone")},
		"off":    {dataquery.ErrSourceNotFound, http.StatusNotFound, `Queries are switched off for pipeline "off". An administrator can switch them on in its settings.`, nothing("off")},
		"cannot": {dataquery.ErrQueryUnsupported, http.StatusConflict, `The Asks not plugin of pipeline "cannot" does not answer queries. Look in the catalog for what is known of it.`, nothing("cannot")},
		"away":   {pluginserve.ErrNotConnected, http.StatusConflict, `The runner that serves pipeline "away" from outside Marmot is not connected. Whoever runs it can start it.`, nothing("away")},
	} {
		for _, asked := range []struct {
			who  auth.Principal
			want string
		}{{person, tc.person}, {key, tc.key}} {
			who, want := asked.who, asked.want
			why := p.WhyNoQueries(t.Context(), who, name, tc.err)
			require.EqualError(t, why, want, name)
			rec := httptest.NewRecorder()
			respondServiceError(rec, why)
			var body struct{ Error, Code string }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, want, body.Error, name)
			assert.Equal(t, "source_unavailable", body.Code, name)
			if want == tc.person {
				assert.Equal(t, tc.status, rec.Code, name)
			}
		}
	}
	refused := &dataquery.SignInError{Err: fmt.Errorf("%w: Invalid password", dataquery.ErrQueryFailed)}
	editor := auth.NewServiceAccountPrincipal("3", "editor", nil, []string{"assets:query", "ingestion:view", "ingestion:manage"})
	for _, asked := range []struct {
		who  auth.Principal
		want string
	}{{person, "An administrator can check the sign-in in the pipeline's settings."}, {key, "An administrator can check the sign-in."}, {editor, "You can check the sign-in in the pipeline's settings."}} {
		rec := httptest.NewRecorder()
		respondServiceError(rec, p.WhyNoQueries(t.Context(), asked.who, "on", refused))
		var body SourceUnavailableResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "query failed: Invalid password. "+asked.want, body.Error)
		assert.Equal(t, strings.HasPrefix(asked.want, "You can"), body.PipelineID != "", "only who may change them is led to the settings")
	}
	require.EqualError(t, p.WhyNoQueries(t.Context(), key, "on", dataquery.ErrSourceNotFound), nothing("on"), "it is there and has nothing for them, which they are not told")
	assert.NoError(t, p.WhyNoQueries(t.Context(), person, "on", dataquery.ErrQueryFailed), "nothing here stands in its way, so the first error stands")
	assert.NoError(t, p.WhyNoQueries(context.Background(), person, "off", dataquery.ErrPluginsLoading), "which goes away by itself")
}

// hasNothing lets everyone query and shows them no table of any source.
type hasNothing struct{}

func (hasNothing) Admits(context.Context, auth.Principal) bool { return true }

func (hasNothing) Authorize(context.Context, auth.Principal, *dataquery.Source, []string) (dataquery.Decision, error) {
	return dataquery.Decision{Reason: "no grant"}, nil
}

func (hasNothing) Visible(context.Context, auth.Principal) (dataquery.Visibility, error) {
	return dataquery.Visibility{Assets: func(string, int) (string, []any) { return "FALSE", nil }}, nil
}

func TestListingTheTablesOfASourceTellsNobodyThatItIsThere(t *testing.T) {
	db := pgtest.TempDB(t)
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "listsasked", Name: "Asks", SupportsQuery: true}, nil))
	t.Cleanup(func() { registry.RemoveCore("listsasked") })
	_, err := db.Exec(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, queryable, served_by_type, served_by_id) VALUES
		('off', 'listsasked', '', false, NULL, NULL), ('on', 'listsasked', '', true, NULL, NULL), ('elsewhere', 'listsasked', '', false, 'user', gen_random_uuid())`)
	require.NoError(t, err)
	svc := dataquery.NewService(dataquery.NewPostgresRepository(db), NewScheduleSourceProvider(runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))), nil, nil, nil, nil, dataquery.Options{MaxRowsDefault: 10, MaxRowsCap: 10, Authorizer: hasNothing{}})
	key := auth.NewServiceAccountPrincipal("2", "key", nil, []string{"assets:view"})
	for _, name := range []string{"none", "off", "on", "elsewhere"} {
		_, err := svc.ListSourceTables(t.Context(), key, name, "", 0)
		rec := httptest.NewRecorder()
		respondServiceError(rec, err)
		assert.Equal(t, http.StatusNotFound, rec.Code, name)
		assert.JSONEq(t, `{"error":"There is no pipeline \"`+name+`\" that you can use. Check its name, or ask an administrator.","code":"source_unavailable"}`, rec.Body.String())
	}
}
