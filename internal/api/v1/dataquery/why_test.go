package dataquery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	}{{person, "An administrator can"}, {key, "An administrator can"}, {editor, "You can"}} {
		rec := httptest.NewRecorder()
		respondServiceError(rec, p.WhyNoQueries(t.Context(), asked.who, "on", refused))
		var body SourceUnavailableResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "query failed: Invalid password. "+asked.want+" check the sign-in in the pipeline's settings.", body.Error)
		assert.Equal(t, asked.want == "You can", body.PipelineID != "", "only who may change them is led to the settings")
	}
	require.EqualError(t, p.WhyNoQueries(t.Context(), key, "on", dataquery.ErrSourceNotFound), nothing("on"), "it is there and has nothing for them, which they are not told")
	assert.NoError(t, p.WhyNoQueries(t.Context(), person, "on", dataquery.ErrQueryFailed), "nothing here stands in its way, so the first error stands")
	assert.NoError(t, p.WhyNoQueries(context.Background(), person, "off", dataquery.ErrPluginsLoading), "which goes away by itself")
}
