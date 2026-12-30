package search

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// What stands beside a listing is counted by statements of its own, and has to be what counting the rows of every page gives.
func TestAListingCountsWhatItsPagesHold(t *testing.T) {
	db := pgtest.TempDB(t)
	gateTasks(t)
	_, team := seedAgents(t, db)
	seedPartitions(t, db)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	var ada string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ('ada', 'Ada') RETURNING id::text`).Scan(&ada))
	exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub) VALUES
		('model', 'orders', 'mrn://asset/model/dbt/orders', 'Model', '{dbt,PostgreSQL}', '{money,gold}', 'test', FALSE),
		('stub', 'not read yet', 'mrn://asset/table/postgresql/stub', 'Table', '{PostgreSQL}', '{money}', 'test', TRUE)`)
	exec(`INSERT INTO asset_owners (asset_id, user_id) VALUES ('a1', $1), ('model', $1), ('stub', $1), ('payment', $1), ('mirror', $1)`, ada)
	exec(`INSERT INTO asset_owners (asset_id, team_id) VALUES ('payment_y2025', $1), ('payment_y2025_04', $1)`, team)
	exec(`INSERT INTO data_products (name, tags) VALUES ('Money', '{money}')`)
	exec(`INSERT INTO data_product_owners (data_product_id, team_id) SELECT id, $1 FROM data_products`, team)
	exec(`INSERT INTO glossary_term_owners (glossary_term_id, user_id) SELECT id, $1 FROM glossary_terms`, ada)
	exec(`UPDATE teams SET tags = '{finance}'`)

	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	everyone := holder{permissions: []string{"tasks:view"}}
	tests := map[string]Filter{
		"everything":                {Viewer: everyone},
		"everything but agents":     {},
		"agents not asked for":      {Viewer: everyone, Types: []ResultType{ResultTypeAsset, ResultTypeGlossary, ResultTypeTeam, ResultTypeDataProduct}},
		"assets":                    {Viewer: everyone, Types: []ResultType{ResultTypeAsset}},
		"terms and products":        {Types: []ResultType{ResultTypeGlossary, ResultTypeDataProduct}},
		"a type":                    {AssetTypes: []string{"Table"}},
		"a type nothing has":        {AssetTypes: []string{"Queue"}},
		"a provider":                {Providers: []string{"PostgreSQL"}},
		"two providers":             {Providers: []string{"PostgreSQL", "dbt"}},
		"a tag":                     {Tags: []string{"money"}},
		"two tags":                  {Tags: []string{"disputed", "gold"}},
		"a type and a tag":          {AssetTypes: []string{"Table"}, Tags: []string{"money"}},
		"a person":                  {Owners: []string{ada}},
		"a team":                    {Owners: []string{team}},
		"both":                      {Owners: []string{ada, team}},
		"a person's tables":         {Owners: []string{ada}, AssetTypes: []string{"Table"}},
		"nobody":                    {Owners: []string{uuid.NewString()}},
		"no id":                     {Owners: []string{"ada"}},
		"an id written another way": {Owners: []string{strings.ToUpper(ada)}},
	}
	for name, filter := range tests {
		t.Run(name, func(t *testing.T) {
			want := Facets{Types: map[ResultType]int{}}
			assetTypes, providers, tags, owners := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
			filter.Limit = 7
			total, first := 0, (*Response)(nil)
			for {
				page, err := svc.Search(t.Context(), filter)
				require.NoError(t, err)
				if first == nil {
					first = page
				}
				for _, r := range page.Results {
					total++
					want.Types[r.Type]++
					if r.Type == ResultTypeAsset {
						assetTypes[r.Metadata["type"].(string)]++
						for _, p := range r.Metadata["providers"].([]string) {
							providers[p]++
						}
					}
					if t, ok := r.Metadata["tags"].([]string); ok {
						for _, tag := range t {
							tags[tag]++
						}
					}
					for _, o := range r.Owners {
						owners[o.ID+o.Kind+o.Name]++
					}
				}
				if len(page.Results) < filter.Limit {
					break
				}
				filter.Offset += filter.Limit
			}
			assert.Equal(t, total, first.Total)
			assert.Equal(t, want.Types, first.Facets.Types)
			assert.Equal(t, assetTypes, facetValues(first.Facets.AssetTypes))
			assert.Equal(t, providers, facetValues(first.Facets.Providers))
			got := map[string]int{}
			for _, o := range first.Facets.Owners {
				got[o.Value+o.Kind+o.Label] = o.Count
			}
			assert.Equal(t, owners, got)
			// A listing of everything takes its tags from the counts kept, which are of assets only
			if name != "everything" && name != "everything but agents" {
				assert.Equal(t, tags, facetValues(first.Facets.Tags))
			}
			assert.True(t, slices.IsSortedFunc(first.Facets.Tags, func(a, b FacetValue) int { return b.Count - a.Count }), "the most used first")

			filter.Offset, filter.Part = 0, PartResults
			page, err := svc.Search(t.Context(), filter)
			require.NoError(t, err)
			assert.Equal(t, first.Results, page.Results)
			assert.Nil(t, page.Facets)
			filter.Part = PartCounts
			counts, err := svc.Search(t.Context(), filter)
			require.NoError(t, err)
			assert.Empty(t, counts.Results)
			assert.Equal(t, first.Total, counts.Total)
			assert.Equal(t, first.Facets, counts.Facets)
		})
	}

	both, err := svc.Search(t.Context(), Filter{Query: "refund", Part: PartCounts})
	require.NoError(t, err)
	assert.NotEmpty(t, both.Results, "a search with words gives its results with the counts")
	assert.NotNil(t, both.Facets)
	page, err := svc.Search(t.Context(), Filter{Query: "refund", Part: PartResults})
	require.NoError(t, err)
	assert.Equal(t, both.Results, page.Results)
	assert.Zero(t, page.Total)
	assert.Nil(t, page.Facets)
}
