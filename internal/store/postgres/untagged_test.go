package postgres_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataproduct"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type untaggedMetrics struct{}

func (untaggedMetrics) RecordSearchQuery(context.Context, string, string)               {}
func (untaggedMetrics) RecordAssetView(context.Context, string, string, string, string) {}
func (untaggedMetrics) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (untaggedMetrics) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (untaggedMetrics) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

// requireFound checks that each word finds what it is given with, first.
func requireFound(t *testing.T, pool *pgxpool.Pool, words map[string]string) {
	t.Helper()
	svc := search.NewService(search.NewPostgresRepository(pool, untaggedMetrics{}))
	for word, want := range words {
		found, err := svc.Search(t.Context(), search.Filter{Query: word, Limit: 5})
		require.NoError(t, err)
		if assert.NotEmpty(t, found.Results, word) {
			assert.Equal(t, want, found.Results[0].Name, word)
		}
	}
}

func TestWhatHasNoTagsIsFoundByItsText(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := t.Context()
	_, err := glossary.NewService(glossary.NewPostgresRepository(pool, untaggedMetrics{})).
		SyncTerms(ctx, "run", []glossary.TermInput{{Name: "Churn", Definition: "Walruses that left"}})
	require.NoError(t, err)
	growth, err := team.NewService(team.NewPostgresRepository(pool)).CreateTeam(ctx, "Growth", "Looks after okapis", nil)
	require.NoError(t, err)
	about := "Every pangolin sold"
	_, err = dataproduct.NewService(dataproduct.NewPostgresRepository(pool, untaggedMetrics{})).
		Create(ctx, dataproduct.CreateInput{Name: "Sales", Description: &about, Owners: []dataproduct.OwnerInput{{ID: growth.ID, Type: "team"}}})
	require.NoError(t, err)
	name, mrn, summary := "Retention", "mrn://asset/policy/marmot/retention", "Keep narwhals for seven years"
	_, err = asset.NewService(asset.NewPostgresRepository(pool, untaggedMetrics{})).
		Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "Policy", Providers: []string{"Marmot"}, CreatedBy: "test", Description: &summary})
	require.NoError(t, err)

	requireFound(t, pool, map[string]string{"walrus": "Churn", "okapi": "Growth", "pangolin": "Sales", "narwhal": "Retention"})
}

// Postgres refuses to work out a search text from an empty tag, so it is left out, and so is a tag that is there twice, everywhere alike.
func TestAnEmptyOrRepeatedTagIsLeftOut(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := t.Context()
	tags := []string{"finance", "", "finance"}
	terms := glossary.NewService(glossary.NewPostgresRepository(pool, untaggedMetrics{}))
	run := []glossary.TermInput{{Name: "Churn", Definition: "Walruses that left", Tags: tags}}
	synced, err := terms.SyncTerms(ctx, "run", run)
	require.NoError(t, err)
	require.Empty(t, synced.Failed)
	churn, err := terms.Get(ctx, synced.IDsByName["Churn"])
	require.NoError(t, err)
	assert.Equal(t, []string{"finance"}, churn.Tags)
	synced, err = terms.SyncTerms(ctx, "run", run)
	require.NoError(t, err)
	assert.Equal(t, 1, synced.Unchanged, "the next run has nothing to change")

	teams := team.NewService(team.NewPostgresRepository(pool))
	growth, err := teams.CreateTeam(ctx, "Growth", "Looks after okapis", nil)
	require.NoError(t, err)
	require.NoError(t, teams.UpdateTeamFields(ctx, growth.ID, nil, nil, nil, tags))
	growth, err = teams.GetTeam(ctx, growth.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"finance"}, growth.Tags)

	about := "Every pangolin sold"
	products := dataproduct.NewService(dataproduct.NewPostgresRepository(pool, untaggedMetrics{}))
	sales, err := products.Create(ctx, dataproduct.CreateInput{Name: "Sales", Description: &about, Tags: tags, Owners: []dataproduct.OwnerInput{{ID: growth.ID, Type: "team"}}})
	require.NoError(t, err)
	assert.Equal(t, []string{"finance"}, sales.Tags)
	sales, err = products.Update(ctx, sales.ID, dataproduct.UpdateInput{Tags: append(tags, "daily")})
	require.NoError(t, err)
	assert.Equal(t, []string{"finance", "daily"}, sales.Tags)
	name, mrn, summary := "Retention", "mrn://asset/policy/marmot/retention", "Keep narwhals for seven years"
	assets := asset.NewService(asset.NewPostgresRepository(pool, untaggedMetrics{}))
	retention, err := assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "Policy", Providers: []string{"Marmot"}, CreatedBy: "test", Description: &summary, Tags: tags})
	require.NoError(t, err)
	assert.Equal(t, []string{"finance"}, retention.Tags)
	for _, tag := range []string{"", "finance", "daily", "daily"} {
		retention, err = assets.AddTag(ctx, retention.ID, tag)
		require.NoError(t, err)
	}
	assert.ElementsMatch(t, []string{"finance", "daily"}, retention.Tags)
	retention, err = assets.Update(ctx, retention.ID, asset.UpdateInput{Tags: append(tags, "daily")})
	require.NoError(t, err)
	assert.Equal(t, []string{"finance", "daily"}, retention.Tags)

	requireFound(t, pool, map[string]string{"walrus": "Churn", "okapi": "Growth", "pangolin": "Sales", "narwhal": "Retention"})
}

// What an earlier release stored stays until it is saved again, and the filters offer no nameless tag for it. Those of a search count its entry once; those of a whole list are counted as tags are stored, which the next save or run mends.
func TestFiltersLeaveOutEmptyAndRepeatedTags(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := t.Context()
	exec(t, pool, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) VALUES ('1', 'pangolin', 'mrn://asset/table/pg/pangolin', 'Table', '{pg}', '{daily,"",daily}', 'test')`)
	exec(t, pool, `INSERT INTO data_products (name, tags) VALUES ('Sales', '{daily,"",daily}')`)

	products, err := dataproduct.NewService(dataproduct.NewPostgresRepository(pool, untaggedMetrics{})).GetFacets(ctx)
	require.NoError(t, err)
	assert.Equal(t, []dataproduct.TagFacet{{Tag: "daily", Count: 1}}, products.Tags)
	_, _, assets, err := asset.NewService(asset.NewPostgresRepository(pool, untaggedMetrics{})).Search(ctx, asset.SearchFilter{Query: "pangolin", Limit: 5}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"daily": 1}, assets.Tags)
	searches := search.NewService(search.NewPostgresRepository(pool, untaggedMetrics{}))
	found, err := searches.Search(ctx, search.Filter{Query: "pangolin", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, []search.FacetValue{{Value: "daily", Count: 1}}, found.Facets.Tags)
	for _, all := range []search.Filter{{Limit: 5}, {AssetTypes: []string{"Table"}, Limit: 5}} {
		listed, err := searches.Search(ctx, all)
		require.NoError(t, err)
		if assert.Len(t, listed.Facets.Tags, 1) {
			assert.Equal(t, "daily", listed.Facets.Tags[0].Value)
		}
	}
}

func TestWhatWasSavedWithoutTagsBeforeIsFoundByItsText(t *testing.T) {
	pool := pgtest.TempDB(t)
	for _, m := range migrateTo(t, pool, 0) {
		if strings.Contains(m.Name, "tags_never_null") {
			migrateTo(t, pool, m.Sequence-1)
		}
	}
	exec(t, pool, `INSERT INTO glossary_terms (name, definition, updated_at) SELECT 'Term ' || n, 'word' || n || 'x', '2020-01-01' FROM generate_series(1, 600) n`)
	exec(t, pool, `INSERT INTO teams (name, description, updated_at) VALUES ('Growth', 'Looks after okapis', '2020-01-01')`)
	exec(t, pool, `INSERT INTO glossary_terms (name, definition, tags) VALUES ('Tagged', 'Keeps its walrus', '{sea}')`)
	migrateTo(t, pool, 0)

	requireFound(t, pool, map[string]string{"word1x": "Term 1", "word600x": "Term 600", "okapi": "Growth", "sea": "Tagged"})
	var touched int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM glossary_terms WHERE name LIKE 'Term %' AND updated_at <> '2020-01-01') + (SELECT count(*) FROM teams WHERE updated_at <> '2020-01-01')`).Scan(&touched))
	assert.Zero(t, touched, "nobody changed them")
}
