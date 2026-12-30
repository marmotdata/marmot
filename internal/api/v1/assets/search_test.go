package assets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The provider filter has two names. The API documents it as services, and the
// generated clients send that; the UI has always sent providers. A caller who
// reads the docs has to get a filtered result, not the whole catalog.

func filterFor(t *testing.T, rawQuery string) []string {
	t.Helper()

	filter, err := parseFilter(httptest.NewRequest("GET", "/api/v1/assets/search?"+rawQuery, nil))
	require.NoError(t, err)

	return filter.Providers
}

func TestParseFilter_ReadsTheDocumentedServicesName(t *testing.T) {
	assert.Equal(t, []string{"PostgreSQL"}, filterFor(t, "services=PostgreSQL"))
}

func TestParseFilter_StillReadsProvidersForTheUI(t *testing.T) {
	assert.Equal(t, []string{"PostgreSQL"}, filterFor(t, "providers=PostgreSQL"))
}

func TestParseFilter_SplitsSeveralServices(t *testing.T) {
	assert.Equal(t, []string{"PostgreSQL", "MySQL"}, filterFor(t, "services=PostgreSQL,MySQL"))
}

func TestParseFilter_KeepsAServiceNameWithASpace(t *testing.T) {
	// Providers like SQL Server and Unity Catalog carry a space, and the
	// filter has to match the provider exactly.
	assert.Equal(t, []string{"SQL Server"}, filterFor(t, "services=SQL+Server"))
}

func TestParseFilter_NoServiceFilterLeavesTheSearchUnfiltered(t *testing.T) {
	assert.Empty(t, filterFor(t, "q=orders"))
}

func TestLookupMRN_RawAndSluggedNamesMeetAtOneMRN(t *testing.T) {
	want := "mrn://asset/repository/github/marmotdata-marmot"

	for _, name := range []string{"marmotdata-marmot", "marmotdata/marmot", "MarmotData/Marmot"} {
		got, err := lookupMRN("Repository", "GitHub", name)
		require.NoError(t, err, name)
		assert.Equal(t, want, got, name)
	}
}

func TestLookupMRN_KeepsTheZoneAndDotsInTheName(t *testing.T) {
	got, err := lookupMRN("Topic", "Kafka@Prod", "orders.v1")
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/topic/kafka@prod/orders.v1", got)
}

func TestLookupMRN_RejectsEmptySegments(t *testing.T) {
	_, err := lookupMRN("Table", "", "orders")
	assert.Error(t, err)
}

// An encoded slash stays inside one path segment, so the router hands the handler the whole raw name.
func TestLookupRoute_EncodedSlashReachesTheNameSegment(t *testing.T) {
	var gotType, gotService, gotName string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/assets/lookup/{type}/{service}/{name}", func(w http.ResponseWriter, r *http.Request) {
		gotType, gotService, gotName = r.PathValue("type"), r.PathValue("service"), r.PathValue("name")
	})

	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/assets/lookup/Repository/GitHub/marmotdata%2Fmarmot", nil))

	assert.Equal(t, "Repository", gotType)
	assert.Equal(t, "GitHub", gotService)
	assert.Equal(t, "marmotdata/marmot", gotName)
}

// A search with words takes its assets from the search of everything, and answers with the same assets in full, partitions and those that stand for agents included.
func TestWordsAreSearchedLikeEverythingElse(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) SELECT 'k' || i, 'kappa_' || i, 'mrn://asset/table/pg/kappa_' || i, 'Table', '{PostgreSQL}', '{raw}', '{"rows": 3}', '{"columns": "[]"}', 'ada' FROM generate_series(1, 230) i`)
	exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, created_by) VALUES
		('z', 'Kappa', 'mrn://asset/table/pg/kappa', 'Table', '{PostgreSQL}', '{raw,gold}', '{"partition_key": "day"}', 'ada'),
		('p', 'kappa_2026', 'mrn://asset/table/pg/kappa_2026', 'Table', '{PostgreSQL}', '{gold}', '{}', 'ada'),
		('agent', 'Kappa watcher', 'mrn://asset/agent/marmot/kappa', 'Agent', '{Marmot}', '{}', '{}', 'ada')`)
	exec(`INSERT INTO asset_partitions (asset_id, tables, own) VALUES ('p', '{z}', FALSE)`)
	exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT 'p', id FROM users WHERE username = 'admin'`)
	exec(`INSERT INTO tasks (name, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, asset_id) VALUES ('Kappa watcher', 'x', 'manual', 'user', 'u', 1, 1, 1, 1, 1, 'agent')`)
	var admin string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM users WHERE username = 'admin'`).Scan(&admin))

	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	h := (&Handler{assetService: svc, metricsService: metrics.NewService(nil, db)}).WithSearch(search.NewService(search.NewPostgresRepository(db, noRecorder{})))
	ask := func(query string) SearchResponse {
		t.Helper()
		w := httptest.NewRecorder()
		h.searchAssets(w, httptest.NewRequest(http.MethodGet, "/api/v1/assets/search?"+query, nil))
		require.Equal(t, http.StatusOK, w.Code, query+": "+w.Body.String())
		var found SearchResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &found))
		return found
	}
	ids := func(found SearchResponse) []string {
		var ids []string
		for _, a := range found.Assets {
			ids = append(ids, a.ID)
		}
		return ids
	}

	first := ask("q=kappa&limit=20")
	assert.Equal(t, "z", first.Assets[0].ID, "the one called exactly that goes first")
	assert.Len(t, first.Assets, 20)
	assert.Equal(t, 233, first.Total)
	whole, err := svc.Get(t.Context(), "k7")
	require.NoError(t, err)
	assert.Equal(t, whole.Schema, ask("q=kappa_7&limit=1").Assets[0].Schema)

	all := ask("q=kappa&limit=1000")
	assert.Len(t, all.Assets, 233, "more than one search gives at once")
	assert.Subset(t, ids(all), []string{"p", "agent"})
	seen := map[string]bool{}
	for offset := 0; offset < 233; offset += 50 {
		for _, id := range ids(ask(fmt.Sprintf("q=kappa&limit=50&offset=%d", offset))) {
			seen[id] = true
		}
	}
	assert.Len(t, seen, 233, "pages neither repeat nor leave out")

	assert.Equal(t, []string{"agent"}, ids(ask("q=kappa&types=Agent")))
	assert.ElementsMatch(t, []string{"z", "p"}, ids(ask("q=kappa&tags=gold")))
	assert.Equal(t, []string{"z"}, ids(ask("q=kappa&tags=gold,raw")), "an asset has all the tags asked for")
	assert.Equal(t, []string{"p"}, ids(ask("q=kappa&owner_type=user&owner_id="+admin)))
	assert.Equal(t, map[string]int{"Table": 232, "Agent": 1}, ask("q=kappa&calculateCounts=true").Filters.Types)
	assert.Equal(t, 1, ask("q="+url.QueryEscape(`kappa AND @type: "Agent"`)).Total)
	assert.Empty(t, ask("q=nothing").Assets)
	assert.False(t, first.TotalAtLeast)
	assert.Equal(t, "z", ask("q=kapppa").Assets[0].ID, "a slip of the pen still finds what was meant")
	for _, wildcard := range []string{"_", "%", "k_", "k%"} {
		assert.Empty(t, ask("q="+url.QueryEscape(wildcard)).Assets, wildcard)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, created_by) SELECT 'm' || i, 'kappa_more_' || i, 'mrn://asset/table/pg/kappa_more_' || i, 'Table', 'ada' FROM generate_series(1, 800) i`)
	many := ask("q=kappa")
	assert.Equal(t, 1000, many.Total)
	assert.True(t, many.TotalAtLeast)
	assert.Equal(t, 1032, ask("q=kappa&calculateCounts=true&types=Table").Total)
	w := httptest.NewRecorder()
	h.searchAssets(w, httptest.NewRequest(http.MethodGet, "/api/v1/assets/search?q=%22", nil))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// shifting is a search whose rows after the first read stand two places further down than that read had them.
type shifting struct {
	search.Service
	ids []string
}

func (s shifting) Search(_ context.Context, f search.Filter) (*search.Response, error) {
	from := f.Offset
	if from > 0 {
		from -= 2
	}
	found := &search.Response{Total: len(s.ids)}
	for _, id := range s.ids[min(from, len(s.ids)):min(from+f.Limit, len(s.ids))] {
		found.Results = append(found.Results, &search.Result{ID: id})
	}
	return found, nil
}

func TestWordsGiveNoAssetTwice(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by) SELECT 'k' || i, 'kappa_' || i, 'mrn://asset/table/pg/kappa_' || i, 'Table', 'ada' FROM generate_series(1, 400) i`)
	require.NoError(t, err)
	var ids []string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT array_agg(id ORDER BY id) FROM assets`).Scan(&ids))
	h := (&Handler{assetService: asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))}).WithSearch(shifting{ids: ids})
	found, err := h.searchWords(t.Context(), asset.SearchFilter{Query: "kappa", Limit: 250}, &SearchResponse{})
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, a := range found {
		seen[a.ID] = true
	}
	assert.Len(t, found, 250)
	assert.Len(t, seen, 250)
}
