package metrics

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestZeroResultQueriesAreKeptApart(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)
	now := time.Now().UTC()
	require.NoError(t, store.CreatePartition(ctx, now))

	search := func(name, query string) Metric {
		return Metric{Name: name, Type: Counter, Value: 1, Labels: map[string]string{"query_type": "full_text", "query": query}, Timestamp: now}
	}
	require.NoError(t, store.RecordMetrics(ctx, []Metric{
		search(MetricSearchQueries, "orders"),
		search(MetricSearchQueries, "orders"),
		search(MetricSearchQueriesEmpty, "gmv"),
		search(MetricSearchQueriesEmpty, "gmv"),
		search(MetricSearchQueriesEmpty, "chrun"),
	}))

	window := TimeRange{Start: now.Add(-time.Hour), End: now.Add(time.Hour)}
	top, err := store.GetTopQueries(ctx, window, 10)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, "orders", top[0].Query)
	assert.Nil(t, top[0].ResultCount)

	empty, err := store.GetZeroResultQueries(ctx, window, 10)
	require.NoError(t, err)
	require.Len(t, empty, 2)
	assert.Equal(t, "gmv", empty[0].Query)
	assert.EqualValues(t, 2, empty[0].Count)
	require.NotNil(t, empty[0].ResultCount)
	assert.Zero(t, *empty[0].ResultCount)
}

func TestAssetsOwned(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)

	var userID string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO users (username, name) VALUES ('jane', 'Jane') RETURNING id`).Scan(&userID))
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub) VALUES
		('a1', 'orders', 'mrn://table/postgres/orders', 'Table', '{postgres}', 'test', false),
		('a2', 'refunds', 'mrn://table/postgres/refunds', 'Table', '{postgres}', 'test', false),
		('a3', 'stub', 'mrn://table/postgres/stub', 'Table', '{postgres}', 'test', true)`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO asset_owners (asset_id, user_id) VALUES ('a1', $1), ('a3', $1)`, userID)
	require.NoError(t, err)

	owned, total, err := store.GetAssetsOwned(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, owned)
	assert.EqualValues(t, 2, total, "stubs are not catalogued assets")
}

func TestAssetsByOwnerCountsAssetOwners(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)

	var userID, teamID string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO users (username, name) VALUES ('jane', 'Jane Doe') RETURNING id`).Scan(&userID))
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO teams (name) VALUES ('Data platform') RETURNING id`).Scan(&teamID))
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub, metadata) VALUES
		('a1', 'orders', 'mrn://table/postgres/orders', 'Table', '{postgres}', 'test', false, '{"owner": "legacy-owner"}'),
		('a2', 'refunds', 'mrn://table/postgres/refunds', 'Table', '{postgres}', 'test', false, '{"owner": "legacy-owner"}'),
		('a3', 'stub', 'mrn://table/postgres/stub', 'Table', '{postgres}', 'test', true, '{}')`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO asset_owners (asset_id, user_id) VALUES ('a1', $1), ('a3', $1)`, userID)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO asset_owners (asset_id, team_id) VALUES ('a1', $1), ('a2', $1)`, teamID)
	require.NoError(t, err)

	byOwner, err := store.GetAssetsByOwner(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"Jane Doe": 1, "Data platform": 2}, byOwner, "owners are the users and teams added to assets, not metadata fields, and stubs are not counted")
}

func TestTheAssistantIsNotGivenClosedAccountsByOwner(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('gwen', 'Gwen', false), ('lea', 'Lea', true);
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'a', 'mrn://asset/table/pg/a', 'Table', '{pg}', 't');
		INSERT INTO asset_owners (asset_id, user_id) SELECT 'a', id FROM users WHERE name IN ('Gwen', 'Lea')`)
	require.NoError(t, err)
	store := NewPostgresStore(db)
	people, err := store.GetAssetsByOwner(t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"Gwen": 1, "Lea": 1}, people)
	told, err := store.GetAssetsByOwner(origin.WithAssistant(t.Context()))
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"Lea": 1}, told)
}

// Views are kept with the asset's name, which may be closed to people once the asset is gone.
func TestTopAssetsAreThoseInTheCatalog(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := NewPostgresStore(db)
	now := time.Now().UTC()
	require.NoError(t, store.CreatePartition(ctx, now))
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a1', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'test')`)
	require.NoError(t, err)
	view := func(id, name string) Metric {
		return Metric{Name: "asset_views_total", Type: Counter, Value: 1, Labels: map[string]string{"asset_id": id, "asset_type": "Table", "asset_name": name, "asset_provider": "PostgreSQL"}, Timestamp: now}
	}
	require.NoError(t, store.RecordMetrics(ctx, []Metric{view("a1", "orders"), view("a2", "layoffs"), view("a2", "layoffs")}))
	top, err := store.GetTopAssets(ctx, TimeRange{Start: now.Add(-time.Hour), End: now.Add(time.Hour)}, 1)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, "orders", top[0].AssetName)
}
