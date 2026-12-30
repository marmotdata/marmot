package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// seedPartitions has payment split into two years and those into months, and customer beside it. One month alone is tagged.
func seedPartitions(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(context.Background(), q, args...)
		require.NoError(t, err)
	}
	table := func(name, metadata, tags string) {
		t.Helper()
		exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) VALUES ($1::text, $1::text, 'mrn://asset/table/postgresql/shop.public.' || $1::text, 'Table', '{PostgreSQL}', $2, $3, '{"columns": "[{\"name\": \"amount\"}]"}', 'test')`, name, tags, metadata)
	}
	const split = `{"partition_key": "RANGE (paid_at)"}`
	table("payment", split, "{money}")
	table("payment_y2025", split, "{}")
	table("payment_y2026", split, "{}")
	table("customer", "{}", "{}")
	exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'T', '{}')`)
	contains := func(from, to string) {
		t.Helper()
		exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id) VALUES ('mrn://asset/table/postgresql/shop.public.' || $1::text, 'mrn://asset/table/postgresql/shop.public.' || $2::text, 'CONTAINS', '11111111-1111-4111-8111-111111111111')`, from, to)
	}
	for _, year := range []string{"payment_y2025", "payment_y2026"} {
		contains("payment", year)
		for month := 1; month <= 12; month++ {
			name, tags := fmt.Sprintf("%s_%02d", year, month), "{}"
			if name == "payment_y2026_03" {
				tags = "{disputed}"
			}
			table(name, "{}", tags)
			contains(year, name)
		}
	}
}

func TestASearchThatFindsATableLeavesOutItsPartitions(t *testing.T) {
	db := pgtest.TempDB(t)
	seedPartitions(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for name, tc := range map[string]struct {
		in   Filter
		want []string
	}{
		"the table by name":                {Filter{Query: "payment"}, []string{"payment", "payment_y2026_03"}},
		"the table being typed":            {Filter{Query: "paym"}, []string{"payment", "payment_y2026_03"}},
		"the table in full":                {Filter{Query: "shop.public.payment"}, []string{"payment", "payment_y2026_03"}},
		"a column that all of them have":   {Filter{Query: "amount"}, []string{"customer", "payment", "payment_y2026_03"}},
		"a filter alone":                   {Filter{AssetTypes: []string{"Table"}}, []string{"customer", "payment", "payment_y2026_03"}},
		"a condition":                      {Filter{Query: `@type: "Table"`}, []string{"customer", "payment", "payment_y2026_03"}},
		"everything":                       {Filter{}, []string{"customer", "payment", "payment_y2026_03"}},
		"by name":                          {Filter{Sort: SortName}, []string{"customer", "payment", "payment_y2026_03"}},
		"a filter the table does not meet": {Filter{Tags: []string{"disputed"}}, []string{"payment_y2026_03"}},
		"a word and a filter the table does not meet": {Filter{Query: "payment", Tags: []string{"disputed"}}, []string{"payment_y2026_03"}},
		"terms alone": {Filter{Query: "payment", Types: []ResultType{ResultTypeGlossary}}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ElementsMatch(t, tc.want, namesOf(t, svc, tc.in))
			resp, err := svc.Search(context.Background(), tc.in)
			require.NoError(t, err)
			assert.Equal(t, len(tc.want), resp.Facets.Types[ResultTypeAsset])
			if len(tc.want) > 0 {
				assert.Equal(t, []FacetValue{{Value: "Table", Count: len(tc.want)}}, resp.Facets.AssetTypes)
				assert.Equal(t, []FacetValue{{Value: "PostgreSQL", Count: len(tc.want)}}, resp.Facets.Providers)
			}
			for _, r := range resp.Results {
				assert.Equal(t, map[string]int{"payment": 24}[r.Name], r.Partitions, r.Name)
			}
		})
	}
}

func TestASearchForAPartitionByNameFindsItFirst(t *testing.T) {
	db := pgtest.TempDB(t)
	seedPartitions(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, q := range []string{"payment_y2026_03", "PAYMENT_Y2026_03", "shop.public.payment_y2026_03", `"payment_y2026_03"`} {
		got := namesOf(t, svc, Filter{Query: q})
		if assert.NotEmpty(t, got, q) {
			assert.Equal(t, "payment_y2026_03", got[0], q)
		}
	}
	got := namesOf(t, svc, Filter{Query: "payment_y2"})
	assert.Contains(t, got, "payment_y2025", "half a name")
	assert.Contains(t, got, "payment_y2026")
	got = namesOf(t, svc, Filter{Query: "payment_y2026"})
	assert.Equal(t, "payment_y2026", got[0])
	assert.NotContains(t, got, "payment_y2026_04", "a year is a table with partitions of its own")
}

func TestPartitionsAreKeptAsTheCatalogChanges(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	seedPartitions(t, db)
	of := func(id string) (tables []string) {
		t.Helper()
		_ = db.QueryRow(ctx, `SELECT tables FROM asset_partitions WHERE asset_id = $1`, id).Scan(&tables)
		return tables
	}
	exec := func(q string) {
		t.Helper()
		_, err := db.Exec(ctx, q)
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"payment_y2025", "payment"}, of("payment_y2025_01"), "the nearest first")
	assert.Equal(t, []string{"payment"}, of("payment_y2025"))
	assert.Empty(t, of("payment"))
	assert.Empty(t, of("customer"))

	exec(`UPDATE assets SET metadata = '{}' WHERE id = 'payment'`)
	assert.Equal(t, []string{"payment_y2025"}, of("payment_y2025_01"), "a table that is partitioned no more")
	assert.Empty(t, of("payment_y2025"))
	exec(`UPDATE assets SET metadata = '{"partition_key": "x"}' WHERE id = 'payment'`)
	assert.Equal(t, []string{"payment_y2025", "payment"}, of("payment_y2025_01"))

	exec(`DELETE FROM lineage_edges WHERE source_mrn LIKE '%.payment' AND target_mrn LIKE '%.payment_y2025'`)
	assert.Equal(t, []string{"payment_y2025"}, of("payment_y2025_01"), "a partition taken off its table")
	assert.Empty(t, of("payment_y2025"))

	exec(`DELETE FROM lineage_edges WHERE source_mrn LIKE '%.payment' OR target_mrn LIKE '%.payment'`)
	exec(`DELETE FROM assets WHERE id = 'payment'`)
	assert.Equal(t, []string{"payment_y2026"}, of("payment_y2026_01"))
	exec(`DELETE FROM lineage_edges WHERE source_mrn LIKE '%.payment_y2026_01' OR target_mrn LIKE '%.payment_y2026_01'`)
	exec(`DELETE FROM assets WHERE id = 'payment_y2026_01'`)
	assert.Empty(t, of("payment_y2026_01"))
}

func TestTheIndexIsToldOfPartitionsOnce(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	require.NoError(t, repo.ListUnsent(ctx, true))
	seedPartitions(t, db)
	send := func(fail error) map[string][]string {
		t.Helper()
		got := map[string][]string{}
		_, err := repo.SendUnsent(ctx, 100, func(docs []SearchDocument, _ []EntityRef, _ int64) error {
			for _, d := range docs {
				got[d.EntityID] = d.PartitionOf
			}
			return fail
		})
		require.ErrorIs(t, err, fail)
		return got
	}
	assert.Len(t, send(ErrIndexUnavailable), 28, "the index does not answer")
	assert.Empty(t, send(ErrIndexUnavailable)["payment_y2026_03"], "it has a tag of its own")
	assert.Equal(t, []string{"payment_y2025", "payment"}, send(nil)["payment_y2025_01"])
	assert.Empty(t, send(nil))

	_, err := db.Exec(ctx, `DELETE FROM lineage_edges WHERE target_mrn LIKE '%.payment_y2025_01'`)
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"payment_y2025_01": nil}, send(nil), "a partition no more")
	_, err = db.Exec(ctx, `UPDATE lineage_edges SET type = 'CONTAINS'`)
	require.NoError(t, err)
	assert.Empty(t, send(nil), "a run that changes nothing")
}

func TestAPartitionWithATagOrAnOwnerOfItsOwnIsShownBesideItsTable(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	seedPartitions(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	exec := func(q string) {
		t.Helper()
		_, err := db.Exec(ctx, q)
		require.NoError(t, err)
	}
	shown := func() []string {
		t.Helper()
		// Each count is what its filter then lists
		all, err := svc.Search(ctx, Filter{Limit: 100})
		require.NoError(t, err)
		for _, tag := range all.Facets.Tags {
			assert.Len(t, namesOf(t, svc, Filter{Tags: []string{tag.Value}}), tag.Count, tag.Value)
		}
		for _, provider := range all.Facets.Providers {
			assert.Len(t, namesOf(t, svc, Filter{Providers: []string{provider.Value}}), provider.Count, provider.Value)
		}
		for _, owner := range all.Facets.Owners {
			assert.Len(t, namesOf(t, svc, Filter{Owners: []string{owner.Value}}), owner.Count, owner.Label)
		}
		return namesOf(t, svc, Filter{Types: []ResultType{ResultTypeAsset}, Limit: 100})
	}
	assert.ElementsMatch(t, []string{"payment", "customer", "payment_y2026_03"}, shown())

	exec(`UPDATE assets SET tags = '{money,disputed}' WHERE id = 'payment'`)
	assert.ElementsMatch(t, []string{"payment", "customer", "payment_y2026_03"}, shown(), "the year between them lacks the tag")
	exec(`UPDATE assets SET tags = '{disputed}' WHERE id = 'payment_y2026'`)
	assert.ElementsMatch(t, []string{"payment", "customer"}, shown())
	exec(`UPDATE assets SET tags = '{}' WHERE id = 'payment_y2026_03'`)
	assert.ElementsMatch(t, []string{"payment", "customer"}, shown())

	exec(`UPDATE assets SET providers = providers || '{Airflow}' WHERE id = 'payment_y2026_03'`)
	assert.ElementsMatch(t, []string{"payment", "customer", "payment_y2026_03"}, shown())
	exec(`UPDATE assets SET providers = array_remove(providers, 'Airflow') WHERE id = 'payment_y2026_03'`)
	assert.ElementsMatch(t, []string{"payment", "customer"}, shown())

	exec(`INSERT INTO teams (name) VALUES ('Finance')`)
	exec(`INSERT INTO asset_owners (asset_id, team_id) SELECT 'payment_y2025', id FROM teams`)
	assert.ElementsMatch(t, []string{"payment", "customer", "payment_y2025"}, shown())
	exec(`INSERT INTO asset_owners (asset_id, team_id) SELECT 'payment', id FROM teams`)
	assert.ElementsMatch(t, []string{"payment", "customer"}, shown())
	exec(`DELETE FROM asset_owners WHERE asset_id = 'payment'`)
	assert.ElementsMatch(t, []string{"payment", "customer", "payment_y2025"}, shown())
}
