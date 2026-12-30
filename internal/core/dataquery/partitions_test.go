package dataquery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func partMRN(name string) string { return "mrn://asset/table/postgresql/shop." + name }

// newPartitionedShop has payment, split into p1 and p2, with p2 split again into p2a, and customer beside it.
func newPartitionedShop(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := pgtest.TempDB(t)
	for _, q := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by)
		 SELECT n, n, 'mrn://asset/table/postgresql/shop.' || n, 'Table', '{PostgreSQL}', CASE WHEN n IN ('payment', 'p2') THEN '{"partition_key": "RANGE (d)"}'::jsonb ELSE '{}' END, 'test'
		 FROM unnest(ARRAY['payment', 'p1', 'p2', 'p2a', 'customer']) n`,
		`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'T', '{}')`,
		`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id)
		 SELECT 'mrn://asset/table/postgresql/shop.' || s, 'mrn://asset/table/postgresql/shop.' || t, k, '11111111-1111-4111-8111-111111111111'
		 FROM (VALUES ('payment', 'p1', 'CONTAINS'), ('payment', 'p2', 'CONTAINS'), ('p2', 'p2a', 'CONTAINS'), ('p1', 'customer', 'FOREIGN_KEY')) v(s, t, k)`,
	} {
		_, err := db.Exec(context.Background(), q)
		require.NoError(t, err)
	}
	return db
}

func TestQueriesOfPartitionsAreQueriesOfTheTableOnceEach(t *testing.T) {
	for name, more := range map[string]int{"few partitions": 0, "many partitions": 600} {
		t.Run(name, func(t *testing.T) { testQueriesOfPartitions(t, more) })
	}
}

func testQueriesOfPartitions(t *testing.T, more int) {
	ctx := context.Background()
	db := newPartitionedShop(t)
	for _, q := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'm' || i, 'm' || i, 'mrn://asset/table/postgresql/shop.m' || i, 'Table', '{PostgreSQL}', 'test' FROM generate_series(1, $1::int) i`,
		`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id) SELECT 'mrn://asset/table/postgresql/shop.payment', 'mrn://asset/table/postgresql/shop.m' || i, 'CONTAINS', '11111111-1111-4111-8111-111111111111' FROM generate_series(1, $1::int) i`,
	} {
		_, err := db.Exec(ctx, q, more)
		require.NoError(t, err)
	}
	repo := NewPostgresRepository(db)
	run := func(who, statement string, read ...string) {
		t.Helper()
		q := &Query{PrincipalType: "user", PrincipalID: who, AuditSubject: "user:" + who, Client: ClientAPI, SourceName: "shop", Statement: statement, Decision: DecisionAllowed, Status: StatusRunning}
		for _, r := range read {
			q.ReferencedMRNs = append(q.ReferencedMRNs, partMRN(r))
		}
		require.NoError(t, repo.CreateQuery(ctx, q))
		require.NoError(t, repo.CompleteQuery(ctx, q.ID, QueryOutcome{Status: StatusCompleted}))
	}
	run("ada", "whole", "p1", "p2a")
	run("ada", "one month", "p1")
	run("bob", "lowest", "p2a", "customer")
	run("bob", "by name", "payment")
	run("bob", "other", "customer")

	day := time.Now().UTC().Truncate(time.Hour)
	window := StatsFilter{From: day.Add(-24 * time.Hour), To: day.Add(time.Hour)}
	for _, c := range []struct {
		table, who string
		want       []string
		people     int64
	}{
		{"payment", "", []string{"by name", "lowest", "one month", "whole"}, 2},
		{"payment", "ada", []string{"one month", "whole"}, 1},
		{"p2", "", []string{"lowest", "whole"}, 2},
		{"p1", "", []string{"one month", "whole"}, 1},
		{"customer", "", []string{"lowest", "other"}, 1},
		{"customer", "ada", nil, 0},
	} {
		t.Run(c.table+" for "+c.who, func(t *testing.T) {
			filter, stats := QueryFilter{MRN: partMRN(c.table), PrincipalID: c.who, Limit: 50}, window
			if c.who != "" {
				stats.PrincipalType, stats.PrincipalID = "user", c.who
			}
			got, total, err := repo.ListQueries(ctx, filter)
			require.NoError(t, err)
			var listed, exported []string
			for _, q := range got {
				listed = append(listed, q.Statement)
			}
			assert.ElementsMatch(t, c.want, listed)
			assert.Equal(t, len(c.want), total)
			require.NoError(t, repo.EachQuery(ctx, filter, func(q *Query) error {
				exported = append(exported, q.Statement)
				return nil
			}))
			assert.ElementsMatch(t, c.want, exported)

			s, err := repo.AssetStats(ctx, partMRN(c.table), stats)
			require.NoError(t, err)
			assert.EqualValues(t, len(c.want), s.Queries)
			assert.Equal(t, c.people, s.People)
			var perDay int64
			for _, n := range s.PerDay {
				perDay += n
			}
			assert.EqualValues(t, len(c.want), perDay)
			counts, err := assetdetail.NewStore(db).TabCounts(ctx, c.table, partMRN(c.table), true, assetdetail.QueryScope{PrincipalType: stats.PrincipalType, PrincipalID: stats.PrincipalID})
			require.NoError(t, err)
			require.NotNil(t, counts.Queries)
			assert.EqualValues(t, len(c.want), *counts.Queries, "the tab says what it holds")
			assert.Equal(t, len(c.want) > 0, s.MedianDurationMs != nil)
		})
	}

	// Marmot's own checks are no one's queries
	require.NoError(t, repo.CreateQuery(ctx, &Query{PrincipalType: PrincipalMarmot, PrincipalID: "checks", AuditSubject: "marmot", Client: ClientAPI, SourceName: "shop", Statement: "check", ReferencedMRNs: []string{partMRN("p1")}, Decision: DecisionAllowed, Status: StatusCompleted}))

	f := window
	f.Interval, f.Limit = IntervalHour, 6
	stats, err := repo.Stats(ctx, f)
	require.NoError(t, err)
	top := map[string]int64{}
	for _, g := range stats.TopTables {
		top[g.Key] = g.Total
	}
	assert.Equal(t, map[string]int64{partMRN("payment"): 4, partMRN("customer"): 2}, top, "a table is counted with its partitions, a query once")
	assert.EqualValues(t, 2, stats.Totals.Tables)
	f.PrincipalType, f.PrincipalID = "user", "ada"
	stats, err = repo.Stats(ctx, f)
	require.NoError(t, err)
	require.Len(t, stats.TopTables, 1)
	assert.EqualValues(t, 2, stats.TopTables[0].Allowed)

	// As for any table, a running query is listed and counted once it is done.
	running := &Query{PrincipalType: "user", PrincipalID: "cat", AuditSubject: "user:cat", Client: ClientAPI, SourceName: "shop", Statement: "running", ReferencedMRNs: []string{partMRN("p1")}, Decision: DecisionAllowed, Status: StatusRunning}
	require.NoError(t, repo.CreateQuery(ctx, running))
	_, total, err := repo.ListQueries(ctx, QueryFilter{MRN: partMRN("payment"), Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 6, total, "and Marmot's check, which is listed but not counted")
	s, err := repo.AssetStats(ctx, partMRN("payment"), window)
	require.NoError(t, err)
	assert.EqualValues(t, 4, s.Queries)
	counts, err := assetdetail.NewStore(db).TabCounts(ctx, "payment", partMRN("payment"), true, assetdetail.QueryScope{})
	require.NoError(t, err)
	assert.EqualValues(t, 4, *counts.Queries)
}

// Settings that say which database is read make the planner expect one table where there are thousands.
func TestListingWhatSettingsPinIsQuick(t *testing.T) {
	l := newListing(t)
	l.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by, tags)
		SELECT 'a' || n, 't' || n, 'mrn://asset/table/spanner/i.d.t' || n, 'Table', '{Spanner}', '{"instance_id": "i", "database_id": "d"}', 'test', '{}' FROM generate_series(1, 5000) n`)
	l.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT id, $1 FROM assets`, l.source)
	l.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) SELECT date_trunc('hour', now()) - h * interval '1 hour', 'mrn://asset/table/spanner/i.d.t' || n, 'user', 'u', 'u', 'allowed', n FROM generate_series(1, 5000) n, generate_series(1, 20) h`)
	l.exec(`ANALYZE`)
	start := time.Now()
	tables, _, err := l.repo.ListSourceTables(context.Background(), SourceTablesFilter{SourceID: l.source, Limit: 2, Metadata: map[string]string{"instance_id": "i", "database_id": "d"}})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
	require.Len(t, tables, 2)
	assert.Equal(t, "t5000", tables[0].Name)
	assert.Equal(t, int64(100000), tables[0].Queries)
}
