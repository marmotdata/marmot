package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The count over a search's results says how many there are, however the text was matched, and so do the counts beside its filters.
func TestTextSearchCountsWhatItLists(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at) VALUES
			('a1', 'parcel_scans', 'mrn://table/pg/parcel_scans', 'table', '{postgresql}', '{raw}', '{}', '{}', 'test', now()),
			('a2', 'parcel_scans_daily', 'mrn://table/pg/parcel_scans_daily', 'table', '{postgresql,dbt}', '{gold}', '{}', '{}', 'test', now()),
			('a3', 'parcel events', 'mrn://topic/kafka/parcel_events', 'topic', '{kafka}', '{raw}', '{}', '{}', 'test', now()),
			('a4', 'depots', 'mrn://table/pg/depots', 'table', '{postgresql}', '{}', '{}', '{}', 'test', now())`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO glossary_terms (name, definition) VALUES ('Parcel event', 'Something that happened to a parcel, such as a scan')`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))

	tests := []struct {
		name  string
		in    Filter
		want  int
		kinds map[ResultType]int
	}{
		{"one word, by likeness", Filter{Query: "parcel"}, 4, map[ResultType]int{ResultTypeAsset: 3, ResultTypeGlossary: 1}},
		{"a misspelt word", Filter{Query: "depotts"}, 1, map[ResultType]int{ResultTypeAsset: 1}},
		{"two words, in full text", Filter{Query: "parcel event"}, 2, map[ResultType]int{ResultTypeAsset: 1, ResultTypeGlossary: 1}},
		{"a phrase in quotes", Filter{Query: `"parcel event"`}, 2, map[ResultType]int{ResultTypeAsset: 1, ResultTypeGlossary: 1}},
		{"two letters, by prefix", Filter{Query: "de"}, 1, map[ResultType]int{ResultTypeAsset: 1}},
		{"one kind", Filter{Query: "parcel", Types: []ResultType{ResultTypeGlossary}}, 1, map[ResultType]int{ResultTypeGlossary: 1}},
		{"with a filter beside it", Filter{Query: "parcel", Types: []ResultType{ResultTypeAsset}, Tags: []string{"raw"}}, 2, map[ResultType]int{ResultTypeAsset: 2}},
		{"with a filter in the text", Filter{Query: `parcel AND @type: "topic"`}, 1, map[ResultType]int{ResultTypeAsset: 1}},
		{"nothing", Filter{Query: "zebra crossing"}, 0, map[ResultType]int{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := svc.Search(ctx, tc.in)
			require.NoError(t, err)
			assert.Len(t, resp.Results, tc.want)
			assert.Equal(t, tc.want, resp.Total)
			assert.Equal(t, tc.kinds, resp.Facets.Types)
		})
	}

	resp, err := svc.Search(ctx, Filter{Query: "parcel", Limit: 1, Offset: 1})
	require.NoError(t, err)
	assert.Len(t, resp.Results, 1)
	assert.Equal(t, 4, resp.Total, "a page counts every result, so there is a next page to go to")
	assert.Equal(t, []FacetValue{{Value: "table", Count: 2}, {Value: "topic", Count: 1}}, resp.Facets.AssetTypes)
	assert.Equal(t, []FacetValue{{Value: "postgresql", Count: 2}, {Value: "dbt", Count: 1}, {Value: "kafka", Count: 1}}, resp.Facets.Providers)
	assert.Equal(t, []FacetValue{{Value: "raw", Count: 2}, {Value: "gold", Count: 1}}, resp.Facets.Tags)
}

// Counting stops where listing does, so a common word costs no more on a large catalog.
func TestTextSearchCountsWithinItsWindow(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, fmt.Sprintf(`
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
		SELECT 'w' || n, 'sensor reading ' || n, 'mrn://table/pg/reading_' || n, 'table', '{postgresql}', '{}', '{}', '{}', 'test', now()
		FROM generate_series(1, %d) n`, structuredResultWindow+20))
	require.NoError(t, err)
	resp, err := NewService(NewPostgresRepository(db, quietRecorder{})).Search(ctx, Filter{Query: "sensor reading"})
	require.NoError(t, err)
	assert.Equal(t, structuredResultWindow, resp.Total)
}
