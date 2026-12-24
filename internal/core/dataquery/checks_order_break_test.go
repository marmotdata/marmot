package dataquery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type listing struct {
	*testing.T
	repo   *PostgresRepository
	source string
	exec   func(statement string, args ...any)
}

func newListing(t *testing.T) *listing {
	t.Helper()
	db := pgtest.TempDB(t)
	l := &listing{T: t, repo: NewPostgresRepository(db)}
	l.exec = func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(context.Background(), statement, args...)
		require.NoError(t, err)
	}
	require.NoError(t, db.QueryRow(context.Background(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'postgresql', '{}', '', true, true) RETURNING id`).Scan(&l.source))
	l.exec(`INSERT INTO lineage_events (event_id, event_type, event_time, event_data) VALUES ('00000000-0000-0000-0000-000000000001', 'COMPLETE', now(), '{}')`)
	return l
}

func (l *listing) first(limit int) (ids []string, took time.Duration) {
	l.Helper()
	start := time.Now()
	tables, _, err := l.repo.ListSourceTables(context.Background(), SourceTablesFilter{SourceID: l.source, Limit: limit, ByWorth: true})
	require.NoError(l, err)
	for _, t := range tables {
		ids = append(ids, t.AssetID)
	}
	return ids, time.Since(start)
}

// Software with a schema for each client has the same table hundreds of times, and which 200 are counted should not change from run to run.
func TestTablesOfOneNameKeepTheirOrder(t *testing.T) {
	l := newListing(t)
	l.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by, tags)
		SELECT 'a' || n, 'orders', 'mrn://asset/table/postgresql/db.tenant_' || n || '.orders', 'Table', '{PostgreSQL}', '{"row_count": 10}', 'test', '{}' FROM generate_series(1, 400) n`)
	l.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT id, $1 FROM assets`, l.source)
	before, _ := l.first(200)
	// What a pipeline run does to some of them
	l.exec(`UPDATE assets SET metadata = metadata || '{"size": 1}' WHERE id LIKE 'a%5' OR id LIKE 'a%2'`)
	l.exec(`UPDATE asset_schedules SET schedule_id = schedule_id WHERE asset_id LIKE 'a%5'`)
	after, _ := l.first(200)
	assert.ElementsMatch(t, before, after)
}

// A table that was a partition is one of its own once the edge is gone, and the other way round.
func TestFromPartitionToTableAndBack(t *testing.T) {
	l := newListing(t)
	for name, metadata := range map[string]string{"events": `{"partition_key": "RANGE (day)"}`, "events_1": `{}`} {
		l.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by, tags) VALUES ($1::text, $1::text, 'mrn://asset/table/postgresql/db.public.' || $1::text, 'Table', '{PostgreSQL}', $2, 'test', '{}')`, name, metadata)
		l.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, name, l.source)
	}
	attach := func() {
		l.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ('mrn://asset/table/postgresql/db.public.events', 'mrn://asset/table/postgresql/db.public.events_1', '00000000-0000-0000-0000-000000000001', 'CONTAINS')`)
	}
	got, _ := l.first(10)
	assert.Equal(t, []string{"events", "events_1"}, got)
	attach()
	got, _ = l.first(10)
	assert.Equal(t, []string{"events"}, got)
	l.exec(`DELETE FROM lineage_edges`)
	got, _ = l.first(10)
	assert.Equal(t, []string{"events", "events_1"}, got)
	// A loop of edges ends
	attach()
	l.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ('mrn://asset/table/postgresql/db.public.events_1', 'mrn://asset/table/postgresql/db.public.events', '00000000-0000-0000-0000-000000000001', 'CONTAINS')`)
	_, err := l.repo.PartitionsOf(context.Background(), []string{"events"})
	require.NoError(t, err)
}

// The list is read after every pipeline run.
func TestListingALargeSourceIsQuick(t *testing.T) {
	l := newListing(t)
	l.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by, tags)
		SELECT 'a' || n, 't' || n, 'mrn://asset/table/postgresql/db.public.t' || n, 'Table', '{PostgreSQL}', CASE WHEN n <= 100 THEN '{"partition_key": "RANGE (day)"}' ELSE '{}' END::jsonb, 'test', '{}' FROM generate_series(1, 10000) n`)
	l.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT id, $1 FROM assets`, l.source)
	l.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) SELECT 'mrn://asset/table/postgresql/db.public.t' || (n % 100 + 1), 'mrn://asset/table/postgresql/db.public.t' || n, '00000000-0000-0000-0000-000000000001', 'CONTAINS' FROM generate_series(101, 5000) n`)
	l.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) SELECT 'mrn://asset/table/postgresql/db.public.t' || n, 'mrn://asset/table/postgresql/db.public.t' || (5000 + n % 50), '00000000-0000-0000-0000-000000000001', 'FOREIGN_KEY' FROM generate_series(5100, 10000) n`)
	l.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) SELECT date_trunc('hour', now()) - h * interval '1 hour', 'mrn://asset/table/postgresql/db.public.t' || n, 'user', 'u', 'u', 'allowed', 1 FROM generate_series(1, 2000) n, generate_series(1, 50) h`)
	l.exec(`ANALYZE`)
	got, took := l.first(maxTablesRead)
	t.Log(len(got), got[:3], took)
	assert.Less(t, took, 5*time.Second)
	parts, err := l.repo.PartitionsOf(context.Background(), got)
	require.NoError(t, err)
	assert.Len(t, parts, 100, fmt.Sprint(len(parts)))
}
