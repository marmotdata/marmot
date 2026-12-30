package asset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAnAssetSearchCanLeaveOutThePartitionsOfTheTablesItFinds(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	for _, q := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, created_by)
		 SELECT n, n, 'mrn://asset/table/postgresql/shop.' || n, 'Table', '{PostgreSQL}', CASE WHEN n = 'payment_p2' THEN '{disputed}'::text[] ELSE '{}' END, CASE WHEN n = 'payment' THEN '{"partition_key": "RANGE (d)"}'::jsonb ELSE '{}' END, 'test'
		 FROM unnest(ARRAY['payment', 'payment_p1', 'payment_p2', 'customer']) n`,
		`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'T', '{}')`,
		`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id)
		 SELECT 'mrn://asset/table/postgresql/shop.payment', 'mrn://asset/table/postgresql/shop.' || p, 'CONTAINS', '11111111-1111-4111-8111-111111111111' FROM unnest(ARRAY['payment_p1', 'payment_p2']) p`,
	} {
		_, err := db.Exec(ctx, q)
		require.NoError(t, err)
	}
	repo := NewPostgresRepository(db, quietRecorder{})
	for name, tc := range map[string]struct {
		in   SearchFilter
		want []string
	}{
		"everything":          {SearchFilter{FoldPartitions: true}, []string{"customer", "payment", "payment_p2"}},
		"the table":           {SearchFilter{Query: "payment", AskedName: "payment", FoldPartitions: true}, []string{"payment"}},
		"a tag of one":        {SearchFilter{Tags: []string{"disputed"}, FoldPartitions: true}, []string{"payment_p2"}},
		"not asked to":        {SearchFilter{}, []string{"customer", "payment", "payment_p1", "payment_p2"}},
		"one by its own name": {SearchFilter{Query: "payment_p1", AskedName: "payment_p1", Types: []string{"Table"}, FoldPartitions: true}, []string{"payment_p1"}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Limit = 10
			found, total, counts, err := repo.Search(ctx, tc.in, true)
			require.NoError(t, err)
			names := []string{}
			for _, a := range found {
				names = append(names, *a.Name)
			}
			if tc.in.Query == "" {
				assert.ElementsMatch(t, tc.want, names)
				assert.Equal(t, map[string]int{"Table": len(tc.want)}, counts.Types)
			} else {
				require.NotEmpty(t, names)
				assert.Equal(t, tc.want[0], names[0])
			}
			assert.Len(t, names, total)
		})
	}
	found, _, _, err := repo.Search(ctx, SearchFilter{Query: "payment", AskedName: "payment", FoldPartitions: true, Limit: 10}, false)
	require.NoError(t, err)
	assert.Len(t, found, 2, "payment and the one with a tag of its own")

	summary, err := repo.Summary(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, summary.Types["Table"].Count)
	assert.Equal(t, map[string]int{"PostgreSQL": 3}, summary.Providers)
	assert.Equal(t, map[string]int{"disputed": 1}, summary.Tags)
}
