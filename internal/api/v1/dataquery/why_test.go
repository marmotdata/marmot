package dataquery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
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
	refused := &dataquery.SignInError{Err: fmt.Errorf("%w: password authentication failed for user reader at 10.0.0.1", dataquery.ErrQueryFailed)}
	const kept = `The system behind pipeline "on" did not accept the account it signs in with. `
	editor := auth.NewServiceAccountPrincipal("3", "editor", nil, []string{"assets:query", "ingestion:view", "ingestion:manage"})
	for _, asked := range []struct {
		who  auth.Principal
		want string
	}{{person, kept + "An administrator can check the sign-in in the pipeline's settings."}, {key, kept + "An administrator can check the sign-in."}, {editor, "query failed: password authentication failed for user reader at 10.0.0.1. You can check the sign-in in the pipeline's settings."}} {
		rec := httptest.NewRecorder()
		respondServiceError(rec, p.WhyNoQueries(t.Context(), asked.who, "on", refused))
		var body SourceUnavailableResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, asked.want, body.Error)
		assert.Equal(t, asked.who.ID() == editor.ID(), body.PipelineID != "", "only who may change them is led to the settings")
	}
	require.EqualError(t, p.WhyNoQueries(t.Context(), key, "on", dataquery.ErrSourceNotFound), nothing("on"), "it is there and has nothing for them, which they are not told")
	assert.NoError(t, p.WhyNoQueries(t.Context(), person, "on", dataquery.ErrQueryFailed), "nothing here stands in its way, so the first error stands")
	assert.NoError(t, p.WhyNoQueries(context.Background(), person, "off", dataquery.ErrPluginsLoading), "which goes away by itself")
}

// hasNothing shows nobody a table of any source, and lets them query as far as admits.
type hasNothing struct{ admits bool }

func (a hasNothing) Admits(context.Context, auth.Principal) bool { return a.admits }

func (hasNothing) Authorize(context.Context, auth.Principal, *dataquery.Source, []string) (dataquery.Decision, error) {
	return dataquery.Decision{Reason: "no grant"}, nil
}

func (hasNothing) Visible(context.Context, auth.Principal) (dataquery.Visibility, error) {
	return dataquery.Visibility{Assets: func(string, int) (string, []any) { return "FALSE", nil }}, nil
}

// itsOwn is what differs between any two refusals.
var itsOwn = regexp.MustCompile(`"(query_id|decided_at)":"[^"]*"`)

func TestNeitherAQueryNorAListOfTablesTellsThatASourceIsThere(t *testing.T) {
	db := pgtest.TempDB(t)
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "listsasked", Name: "Asks", SupportsQuery: true}, nil))
	t.Cleanup(func() { registry.RemoveCore("listsasked") })
	_, err := db.Exec(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, queryable, served_by_type, served_by_id) VALUES
		('is-off', 'listsasked', '', false, NULL, NULL), ('is-on', 'listsasked', '', true, NULL, NULL), ('elsewhere', 'listsasked', '', false, 'user', gen_random_uuid())`)
	require.NoError(t, err)
	provider := NewScheduleSourceProvider(runs.NewScheduleService(runs.NewSchedulePostgresRepository(db)))
	key := auth.NewServiceAccountPrincipal("2", "key", nil, []string{"assets:view", "assets:query"})
	for _, admits := range []bool{true, false} {
		svc := dataquery.NewService(dataquery.NewPostgresRepository(db), provider, nil, nil, nil, nil, dataquery.Options{MaxRowsDefault: 10, MaxRowsCap: 10, Authorizer: hasNothing{admits}})
		answer := func(name string, query bool) string {
			var err error
			if query {
				_, err = svc.Query(t.Context(), key, dataquery.QueryInput{Source: name, Statement: "SELECT 1"}, dataquery.ClientAPI)
			} else {
				_, err = svc.ListSourceTables(t.Context(), key, name, "", 0)
			}
			rec := httptest.NewRecorder()
			respondServiceError(rec, err)
			return strconv.Itoa(rec.Code) + " " + itsOwn.ReplaceAllString(strings.ReplaceAll(rec.Body.String(), name, "N"), "")
		}
		for _, query := range []bool{false, true} {
			missing := answer("nowhere", query)
			for _, name := range []string{"is-off", "elsewhere", "is-on"} {
				if name == "is-on" && query && admits {
					// Its plugin is asked then, and this one has no code to ask
					continue
				}
				assert.Equal(t, missing, answer(name, query), "%s, admits %v, query %v", name, admits, query)
			}
		}
	}
}

// The log keeps what a source said of a refused sign-in, and shows it to whoever may manage pipelines.
func TestALoggedRefusedSignInIsReadAsItWasTold(t *testing.T) {
	const words = "connecting to MySQL: Error 1045 (28000): Access denied for user 'reader'@'10.0.0.1'"
	db := pgtest.TempDB(t)
	repo := dataquery.NewPostgresRepository(db)
	h := NewHandler(dataquery.NewService(repo, NewScheduleSourceProvider(runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))), nil, nil, nil, nil, dataquery.Options{}), nil, nil, nil)
	var ids []string
	for _, decision := range []string{dataquery.DecisionAllowed, dataquery.DecisionDenied} {
		said := words
		q := &dataquery.Query{PrincipalType: "service_account", PrincipalID: "1", AuditSubject: "service_account:x", Client: dataquery.ClientAPI, SourceName: "shop", Statement: "SELECT 1", Decision: decision, DecisionDetail: map[string]any{"reason": words}, Status: dataquery.StatusRunning}
		require.NoError(t, repo.CreateQuery(t.Context(), q))
		require.NoError(t, repo.CompleteQuery(t.Context(), q.ID, dataquery.QueryOutcome{Status: dataquery.StatusFailed, Reason: dataquery.ReasonSourceError, Error: &said}))
		ids = append(ids, q.ID)
	}
	for may, perms := range map[bool][]string{false: {"assets:query", "ingestion:view", "access:view"}, true: {"assets:query", "ingestion:manage"}} {
		read := func(handler http.HandlerFunc, id string) string {
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("1", "x", nil, perms)), http.MethodGet, "/", nil)
			req.SetPathValue("id", id)
			rec := httptest.NewRecorder()
			handler(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), ids[0])
			return rec.Body.String()
		}
		for name, got := range map[string]string{"one": read(h.getQuery, ids[0]), "the list": read(h.listQueries, ""), "the export": read(h.exportQueries, "")} {
			assert.Equal(t, may, strings.Contains(got, words), "%s: %s", name, got)
			assert.Equal(t, !may, strings.Contains(got, "The source did not accept the pipeline's sign-in."), "%s: %s", name, got)
		}
	}
}
