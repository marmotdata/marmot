package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// holder is a key with exactly the permissions listed. Anything else a search asked of it but whether it is a person would panic.
type holder struct {
	auth.Principal
	permissions []string
}

func (h holder) HasPermission(resource, action string) bool {
	for _, p := range h.permissions {
		if p == resource+":"+action {
			return true
		}
	}
	return false
}

func (h holder) AsUser() *user.User { return nil }

var (
	mayView = holder{permissions: []string{"assets:view", "tasks:view"}}
	mayNot  = holder{permissions: []string{"assets:view", "tasks:manage", "secrets:view"}}
)

// gateTasks registers the rule the server registers, and puts the gates back as they were afterwards.
func gateTasks(t *testing.T) {
	t.Helper()
	gates.Lock()
	was := map[ResultType]gate{}
	for k, v := range gates.byType {
		was[k] = v
	}
	gates.Unlock()
	t.Cleanup(func() {
		gates.Lock()
		defer gates.Unlock()
		gates.byType = was
	})
	RegisterGate(ResultTypeTask, "tasks", "view")
}

func typesOf(results []*Result) map[ResultType]int {
	out := map[ResultType]int{}
	for _, r := range results {
		out[r.Type]++
	}
	return out
}

func facetValues(fv []FacetValue) map[string]int {
	out := map[string]int{}
	for _, f := range fv {
		out[f.Value] = f.Count
	}
	return out
}

// seedAgents makes a catalog holding a table, a term and an agent about refunds, the asset that stands for the agent and a row of a type nobody registered.
func seedAgents(t *testing.T, db *pgxpool.Pool) (agentID, teamID string) {
	t.Helper()
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		_, err := db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, description, created_by) VALUES
		('a1', 'refunds', 'mrn://table/pg/refunds', 'Table', '{PostgreSQL}', '{money}', 'Every refund', 'test'),
		('mirror', 'Refund watcher', 'mrn://agent/marmot/refund-watcher', 'Agent', '{Marmot}', '{watch}', 'Watches refund rows', 'test'),
		('reported', 'Refund bot', 'mrn://agent/langchain/refund-bot', 'Agent', '{LangChain}', '{}', 'A refund agent running elsewhere', 'test')`)
	exec(`INSERT INTO glossary_terms (name, definition) VALUES ('Refund', 'Money given back')`)
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO teams (name) VALUES ('Finance') RETURNING id::text`).Scan(&teamID))
	exec(`INSERT INTO asset_owners (asset_id, team_id) VALUES ('a1', $1), ('mirror', $1)`, teamID)
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO tasks (name, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, asset_id)
		VALUES ('Refund watcher', 'Say how many refund rows arrived', 'manual', 'user', 'u', 1, 1, 1, 1, 1, 'mirror') RETURNING id::text`).Scan(&agentID))
	exec(`INSERT INTO search_index (type, entity_id, name, description, url_path, updated_at, search_text) VALUES ('secret', 's1', 'Refund secret', 'refund rows', '/secrets/s1', now(), to_tsvector('english', 'Refund secret rows'))`)
	return agentID, teamID
}

func TestVisibleTypes(t *testing.T) {
	gateTasks(t)
	assert.ElementsMatch(t, openTypes, VisibleTypes(nil), "without a person every gated type is left out")
	assert.ElementsMatch(t, openTypes, VisibleTypes(mayNot))
	assert.ElementsMatch(t, append([]ResultType{ResultTypeTask}, openTypes...), VisibleTypes(mayView))
	assert.NotContains(t, VisibleTypes(auth.NewOperatorPrincipal()), ResultType("secret"), "a type nobody registered is hidden from an admin too")

	RegisterGate(ResultTypeTeam, "teams", "view")
	assert.NotContains(t, VisibleTypes(nil), ResultTypeTeam, "a gate on one of the open types closes it")
	assert.NotContains(t, VisibleTypes(mayView), ResultTypeTeam)
}

func TestWithoutAGateNobodySeesAnAgent(t *testing.T) {
	gateTasks(t)
	gates.Lock()
	delete(gates.byType, ResultTypeTask)
	gates.Unlock()
	assert.ElementsMatch(t, openTypes, VisibleTypes(auth.NewOperatorPrincipal()))
}

func TestTheViewerNeverComesFromARequest(t *testing.T) {
	var f Filter
	require.NoError(t, json.Unmarshal([]byte(`{"query":"x","Viewer":null,"viewer":null,"HiddenAssets":["a"],"hidden_assets":["a"]}`), &f))
	assert.Nil(t, f.Viewer)
	assert.Nil(t, f.HiddenAssets)
}

func TestSearchGatesAgents(t *testing.T) {
	gateTasks(t)
	db := pgtest.TempDB(t)
	agentID, teamID := seedAgents(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	ctx := t.Context()

	// Every shape of search the store answers in its own way, none of which names agents.
	shapes := map[string]Filter{
		"browse":            {},
		"browse by name":    {Sort: SortName},
		"browse popular":    {Sort: SortPopular},
		"prefix":            {Query: "re"},
		"word":              {Query: "refund"},
		"word popular":      {Query: "refund", Sort: SortPopular},
		"words":             {Query: "refund rows"},
		"misspelt":          {Query: "watchr"},
		"name condition":    {Query: `@name contains "efund"`},
		"either condition":  {Query: `@name contains "efund" OR @name contains "atcher"`},
		"negated condition": {Query: `NOT @name: "nothing"`},
		"either, with text": {Query: `@name contains "efund" OR @type: "Table" refund`},
	}
	for name, f := range shapes {
		t.Run(name, func(t *testing.T) {
			for who, viewer := range map[string]auth.Principal{"nobody": nil, "without the permission": mayNot} {
				f.Viewer = viewer
				resp, err := svc.Search(ctx, f)
				require.NoError(t, err)
				got := typesOf(resp.Results)
				assert.Zero(t, got[ResultTypeTask], who)
				assert.Zero(t, got["secret"], who)
				assert.NotContains(t, resp.Facets.Types, ResultTypeTask, who)
				assert.NotContains(t, resp.Facets.Types, ResultType("secret"), who)
				for _, r := range resp.Results {
					assert.NotEqual(t, "mirror", r.ID, "%s: the asset that stands for an agent would give it away", who)
				}
				if resp.Total > 0 {
					assert.Equal(t, len(resp.Results), resp.Total, "%s: the total counts something not shown", who)
				}

				// Asking for agents by name changes nothing
				for _, asked := range []ResultType{"task", "agent", "secret"} {
					f := f
					f.Types = []ResultType{asked}
					resp, err := svc.Search(ctx, f)
					require.NoError(t, err)
					assert.Empty(t, resp.Results, "%s asking for %s", who, asked)
					assert.Zero(t, resp.Total)
					assert.Empty(t, resp.Facets.Types)
					assert.Empty(t, resp.Facets.AssetTypes)
					assert.Empty(t, resp.Facets.Owners)
				}
			}

			f.Viewer = mayView
			resp, err := svc.Search(ctx, f)
			require.NoError(t, err)
			got := typesOf(resp.Results)
			assert.Equal(t, 1, got[ResultTypeTask], "one result for the agent: %v", names(resp.Results))
			assert.Zero(t, got["secret"])
			for _, r := range resp.Results {
				assert.NotEqual(t, "mirror", r.ID)
				if r.Type == ResultTypeTask {
					assert.Equal(t, agentID, r.ID)
					assert.Equal(t, "/agents/"+agentID, r.URL)
				}
			}
			if resp.Total > 0 {
				assert.Equal(t, len(resp.Results), resp.Total)
			}
		})
	}

	t.Run("counts of a listing", func(t *testing.T) {
		// The first is answered from the counts kept beside the index and the second by counting, so the two must agree
		for name, f := range map[string]Filter{"cached": {}, "counted": {Types: []ResultType{ResultTypeAsset, ResultTypeGlossary}}} {
			resp, err := svc.Search(ctx, f)
			require.NoError(t, err)
			assert.Equal(t, 2, resp.Facets.Types[ResultTypeAsset], name)
			assert.Equal(t, map[string]int{"Table": 1, "Agent": 1}, facetValues(resp.Facets.AssetTypes), "%s: only the agent running elsewhere is an asset", name)
			assert.Equal(t, map[string]int{"PostgreSQL": 1, "LangChain": 1}, facetValues(resp.Facets.Providers), name)
			assert.Equal(t, map[string]int{"money": 1}, facetValues(resp.Facets.Tags), name)
			require.Len(t, resp.Facets.Owners, 1, name)
			assert.Equal(t, 1, resp.Facets.Owners[0].Count, "%s: the team owns one asset that can be shown", name)
		}

		resp, err := svc.Search(ctx, Filter{Viewer: mayView})
		require.NoError(t, err)
		assert.Equal(t, map[ResultType]int{ResultTypeAsset: 2, ResultTypeGlossary: 1, ResultTypeTeam: 1, ResultTypeTask: 1}, resp.Facets.Types)
		assert.Equal(t, 5, resp.Total)
	})

	t.Run("filters that only the agent's asset would match", func(t *testing.T) {
		for name, f := range map[string]Filter{
			"provider":     {Providers: []string{"Marmot"}},
			"tag":          {Tags: []string{"watch"}},
			"in a query":   {Query: `@provider: "Marmot"`},
			"tag in query": {Query: `@tag: "watch"`},
		} {
			for _, viewer := range []auth.Principal{nil, mayNot, mayView} {
				f.Viewer = viewer
				resp, err := svc.Search(ctx, f)
				require.NoError(t, err)
				assert.Empty(t, resp.Results, name)
				assert.Zero(t, resp.Total, name)
			}
		}
		resp, err := svc.Search(ctx, Filter{Owners: []string{teamID}})
		require.NoError(t, err)
		assert.Equal(t, []string{"refunds"}, names(resp.Results))
		assert.Equal(t, 1, resp.Total)
	})

	t.Run("agents by kind", func(t *testing.T) {
		for _, f := range []Filter{
			{Query: "@kind:agent"},
			{Query: `@kind: "agent"`},
			{Query: `@kind = "Agent"`},
			{Query: "@kind:task"},
			{Query: "refund @kind:agent"},
			{Types: []ResultType{"agent"}},
			{Types: []ResultType{"task"}},
			{Types: []ResultType{"agent", "task"}},
		} {
			f.Viewer = mayView
			resp, err := svc.Search(ctx, f)
			require.NoError(t, err)
			require.Len(t, resp.Results, 1, "%+v", f)
			assert.Equal(t, agentID, resp.Results[0].ID)

			f.Viewer = mayNot
			resp, err = svc.Search(ctx, f)
			require.NoError(t, err)
			assert.Empty(t, resp.Results, "%+v", f)
			assert.Zero(t, resp.Total)
			assert.Empty(t, resp.Facets.Types)
		}
	})

	t.Run("a condition narrows a filter whatever it holds", func(t *testing.T) {
		resp, err := svc.Search(ctx, Filter{Query: `@name contains "efund" OR @name contains "inance"`, Types: []ResultType{ResultTypeTeam}})
		require.NoError(t, err)
		assert.Equal(t, []string{"Finance"}, names(resp.Results))
	})
}

func TestCachedFacetsKeepTheirOrderWhenAssetsAreHidden(t *testing.T) {
	gateTasks(t)
	db := pgtest.TempDB(t)
	ctx := t.Context()
	// Sixty tags with two assets each and one carried by three, two of them assets of agents, which must fall behind the rest
	for i := range 60 {
		_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'x'||$1||'_'||n, 'x', 'mrn://table/p/'||$1||'_'||n, 'Table', '{P}', ARRAY[$1::text], 'test' FROM generate_series(1,2) n`, fmt.Sprintf("t%02d", i))
		require.NoError(t, err)
	}
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'm'||n, 'm', 'mrn://agent/marmot/m'||n, 'Agent', '{Marmot}', '{common}', 'test' FROM generate_series(1,3) n`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO tasks (name, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, asset_id) SELECT 'm'||n, 'p', 'manual', 'user', 'u', 1, 1, 1, 1, 1, 'm'||n FROM generate_series(1,2) n`)
	require.NoError(t, err)

	resp, err := NewService(NewPostgresRepository(db, quietRecorder{})).Search(ctx, Filter{})
	require.NoError(t, err)
	require.Len(t, resp.Facets.Tags, maxFacetResults)
	for i, f := range resp.Facets.Tags {
		assert.Equal(t, FacetValue{Value: fmt.Sprintf("t%02d", i), Count: 2}, f)
	}
	assert.Equal(t, map[string]int{"Table": 120, "Agent": 1}, facetValues(resp.Facets.AssetTypes))
	assert.Equal(t, 121, resp.Total)
}

// mirrorPG is a Postgres search service that knows the assets standing for agents.
type mirrorPG struct {
	mockPGService
	ids []string
	err error
}

func (m *mirrorPG) MirrorAssets(context.Context) ([]string, error) { return m.ids, m.err }

func TestExternalSearchCarriesWhatTheViewerMaySee(t *testing.T) {
	gateTasks(t)
	var got *Filter
	indexer := &mockIndexer{searchFunc: func(_ context.Context, f Filter) ([]*Result, int, *Facets, error) {
		got = &f
		return nil, 0, &Facets{}, nil
	}}
	pg := &mirrorPG{ids: []string{"mirror"}}
	svc := NewExternalSearchService(indexer, pg, time.Second)

	for name, c := range map[string]struct {
		filter Filter
		want   []ResultType
	}{
		"nobody":                  {Filter{}, openTypes},
		"without the permission":  {Filter{Viewer: mayNot}, openTypes},
		"with it":                 {Filter{Viewer: mayView}, append([]ResultType{ResultTypeTask}, openTypes...)},
		"asking for agents":       {Filter{Viewer: mayView, Types: []ResultType{"agent"}}, []ResultType{ResultTypeTask}},
		"asking for more than ok": {Filter{Viewer: mayNot, Types: []ResultType{"agent", "asset"}}, []ResultType{ResultTypeAsset}},
	} {
		got = nil
		c.filter.Query = "refund"
		_, err := svc.Search(t.Context(), c.filter)
		require.NoError(t, err)
		require.NotNil(t, got, name)
		assert.ElementsMatch(t, c.want, got.Types, name)
		assert.Equal(t, []string{"mirror"}, got.HiddenAssets, name)
	}

	got = nil
	resp, err := svc.Search(t.Context(), Filter{Query: "refund", Types: []ResultType{"agent"}, Viewer: mayNot})
	require.NoError(t, err)
	assert.Nil(t, got, "a search for only what the viewer may not see is not asked of the index")
	assert.Empty(t, resp.Results)
	assert.Empty(t, resp.Facets.Types)

	pg.err = errors.New("no database")
	_, err = svc.Search(t.Context(), Filter{Query: "refund"})
	require.Error(t, err, "not knowing what to hide is an error, not a search that hides nothing")
	assert.Nil(t, got)
}

func TestTheSearchServiceKnowsTheAssetsOfAgents(t *testing.T) {
	db := pgtest.TempDB(t)
	seedAgents(t, db)
	m, ok := NewService(NewPostgresRepository(db, quietRecorder{})).(mirrorLister)
	require.True(t, ok, "the external search asks the service for them")
	ids, err := m.MirrorAssets(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"mirror"}, ids)
}
