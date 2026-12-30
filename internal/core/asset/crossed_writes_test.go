package asset

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Two write to an asset at once. The first has read it and stands still before it writes, and the second does all it can meanwhile. What both saved must be there.
func TestTwoWritesThatCrossBothStay(t *testing.T) {
	const pipeline = "run:p/postgresql"
	tag := func(tag string) func(*service, string) error {
		return func(s *service, id string) error { _, err := s.AddTag(context.Background(), id, tag); return err }
	}
	environment := func(s *service, id string) error {
		_, err := s.Update(context.Background(), id, UpdateInput{Environments: map[string]Environment{"live": {Name: "Live"}}})
		return err
	}
	untag := func(s *service, id string) error { _, err := s.RemoveTag(context.Background(), id, "raw"); return err }
	contribute := func(s *service, id string) error {
		_, err := s.Contribute(context.Background(), id, pipeline, RoleNative, ContributionFields{Name: new("orders"), Type: "Table", Description: new("New"), Tags: []string{"raw"}}, true)
		return err
	}
	for _, c := range []struct {
		name          string
		kept          bool
		first, second func(*service, string) error
		check         func(*testing.T, *Asset)
	}{
		{"a tag beside an environment", false, environment, tag("mine"), func(t *testing.T, a *Asset) {
			assert.ElementsMatch(t, []string{"raw", "mine"}, a.Tags)
			assert.Contains(t, a.Environments, "live")
		}},
		{"an environment beside a pipeline", false, contribute, environment, func(t *testing.T, a *Asset) {
			assert.Equal(t, new("New"), a.Description)
			assert.Contains(t, a.Environments, "live")
		}},
		{"a tag taken off beside a tag added, on an asset only people keep", true, tag("mine"), untag, func(t *testing.T, a *Asset) {
			assert.ElementsMatch(t, []string{"kept", "mine"}, a.Tags)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			svc := NewService(NewPostgresRepository(db, quietRecorder{})).(*service)
			_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'p')`)
			require.NoError(t, err)
			_, err = svc.Contribute(t.Context(), "a", pipeline, RoleNative, ContributionFields{Name: new("orders"), Type: "Table", Tags: []string{"raw"}}, true)
			require.NoError(t, err)
			if c.kept {
				require.NoError(t, tag("kept")(svc, "a"))
				left, err := svc.Withdraw(t.Context(), "a", pipeline)
				require.NoError(t, err)
				require.True(t, left.Written)
			}

			// The first statement that updates assets waits for the lock this session holds, before it locks a row itself.
			_, err = db.Exec(t.Context(), `CREATE SEQUENCE writes;
				CREATE FUNCTION wait_first() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF nextval('writes') = 1 THEN PERFORM pg_advisory_xact_lock(1); END IF; RETURN NULL; END $$;
				CREATE TRIGGER wait_first BEFORE UPDATE ON assets FOR EACH STATEMENT EXECUTE FUNCTION wait_first()`)
			require.NoError(t, err)
			hold, err := db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			_, err = hold.Exec(t.Context(), `SELECT pg_advisory_xact_lock(1)`)
			require.NoError(t, err)
			waiting := func(n int) bool {
				var now int
				require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&now))
				return now >= n
			}

			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- c.first(svc, "a") }()
			require.Eventually(t, func() bool { return waiting(1) }, 10*time.Second, 5*time.Millisecond, "the first stands still")
			go func() { second <- c.second(svc, "a") }()
			require.Eventually(t, func() bool { return len(second) == 1 || waiting(2) }, 10*time.Second, 5*time.Millisecond, "the second is through or waits")
			require.NoError(t, hold.Rollback(t.Context()))
			require.NoError(t, <-first)
			require.NoError(t, <-second)

			a, err := svc.Get(t.Context(), "a")
			require.NoError(t, err)
			c.check(t, a)
		})
	}
}

type toldOfUpdates struct {
	NotificationObserver
	times atomic.Int32
}

func (o *toldOfUpdates) OnAssetUpdated(context.Context, *Asset, string, []string) { o.times.Add(1) }

// A pipeline that finds the asset while a person's edit is being saved must not take the edit for its own, as nobody would be told of it.
func TestAnEditIsToldOfWhenSomeoneElseWritesAtTheSameMoment(t *testing.T) {
	svc := NewService(NewPostgresRepository(crossedAsset(t), quietRecorder{})).(*service)
	told := &toldOfUpdates{}
	svc.SetNotificationObserver(told)
	const edits = 100
	for i := range edits {
		var both sync.WaitGroup
		both.Go(func() {
			_, err := svc.Contribute(context.Background(), "a", "api:user:ana", RoleManual, ContributionFields{Type: "Table", Description: new(strconv.Itoa(i))}, false)
			assert.NoError(t, err)
		})
		for range 3 {
			both.Go(func() {
				_, err := svc.AddTag(context.Background(), "a", uuid.NewString())
				assert.NoError(t, err)
			})
		}
		both.Wait()
	}
	assert.EqualValues(t, edits, told.times.Load())
}

// Everybody's edits count towards the same totals, which stay as they are when an edit changes no total.
func TestAnUpdateDoesNotWaitForOneOfAnotherAsset(t *testing.T) {
	db := crossedAsset(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('b', 'items', 'mrn://asset/table/postgresql/items', 'Table', '{PostgreSQL}', 'p')`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	other, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = other.Rollback(context.Background()) }()
	_, err = other.Exec(t.Context(), `UPDATE assets SET description = 'New' WHERE id = 'b'`)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = svc.Update(ctx, "a", UpdateInput{Description: new("New")})
	require.NoError(t, err)
}

// A new lineage edge or note refers to the asset until it is committed, which must not hold up an edit of it.
func TestAnUpdateDoesNotWaitForWhoRefersToTheAsset(t *testing.T) {
	db := crossedAsset(t)
	other, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = other.Rollback(context.Background()) }()
	_, err = other.Exec(t.Context(), `SELECT 1 FROM assets WHERE id = 'a' FOR KEY SHARE`)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = NewService(NewPostgresRepository(db, quietRecorder{})).AddTag(ctx, "a", "gold")
	require.NoError(t, err)
}

func crossedAsset(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'p')`)
	require.NoError(t, err)
	return db
}

// The totals of every type, provider and tag stay right through each change of an asset.
func TestTheTotalsFollowEveryChange(t *testing.T) {
	db := crossedAsset(t)
	for _, change := range []string{
		`tags = '{pii,raw}'`, `description = 'New'`, `tags = '{raw,gold}'`, `type = 'View'`, `providers = '{MySQL,PostgreSQL}'`, `providers = '{MySQL}', tags = '{}'`, `is_stub = true`, `is_stub = true, tags = '{raw}'`, `is_stub = false`,
	} {
		_, err := db.Exec(t.Context(), `UPDATE assets SET `+change)
		require.NoError(t, err)
		var wrong int
		require.NoError(t, db.QueryRow(t.Context(), `
			WITH really AS (
				SELECT 'entity_type' AS dimension, 'asset' AS key FROM assets WHERE NOT is_stub
				UNION ALL SELECT 'type', type FROM assets WHERE NOT is_stub
				UNION ALL SELECT 'provider', unnest(providers) FROM assets WHERE NOT is_stub
				UNION ALL SELECT 'tag', unnest(tags) FROM assets WHERE NOT is_stub
			), counted AS (SELECT dimension, key, count(*) AS n FROM really GROUP BY 1, 2)
			SELECT count(*) FROM counted c FULL JOIN (SELECT * FROM summary_counts WHERE count <> 0 AND dimension IN ('type', 'provider', 'tag') OR dimension = 'entity_type' AND key = 'asset' AND count <> 0) s USING (dimension, key)
			WHERE c.n IS DISTINCT FROM s.count`).Scan(&wrong))
		assert.Zero(t, wrong, change)
	}
}

// Two assets with a link each way move at the same moment, as when two pipelines each find theirs under a new name: neither locks the other out and both links follow.
func TestAssetsLinkedBothWaysMoveAtOnce(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	_, err := db.Exec(t.Context(), `INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'COMPLETE', '{}')`)
	require.NoError(t, err)
	for i := range 60 {
		one, two := "one"+strconv.Itoa(i), "two"+strconv.Itoa(i)
		for _, id := range []string{one, two} {
			_, err = db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, 'mrn://asset/table/postgresql/' || $1::text, 'Table', '{PostgreSQL}', 'p')`, id)
			require.NoError(t, err)
		}
		_, err = db.Exec(t.Context(), `INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type)
			SELECT '11111111-1111-4111-8111-111111111111', 'mrn://asset/table/postgresql/' || a, 'mrn://asset/table/postgresql/' || b, 'FEEDS' FROM (VALUES ($1::text, $2::text), ($2::text, $1::text)) v (a, b)`, one, two)
		require.NoError(t, err)

		var wg sync.WaitGroup
		for _, id := range []string{one, two} {
			wg.Go(func() {
				assert.NoError(t, repo.MoveMRN(context.Background(), id, "mrn://asset/table/postgresql/new."+id, "renamed"))
			})
		}
		wg.Wait()
	}
	var followed int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM lineage_edges WHERE source_mrn LIKE '%/new.%' AND target_mrn LIKE '%/new.%'`).Scan(&followed))
	assert.Equal(t, 120, followed)
}

// Two tables that share partitions are each merged into another at the same moment. What tables a partition is in is written by both merges.
func TestMergesOfTablesThatSharePartitionsDoNotLockEachOther(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	const event = "11111111-1111-4111-8111-111111111111"
	_, err := db.Exec(t.Context(), `INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'COMPLETE', '{}')`, event)
	require.NoError(t, err)
	for i := range 40 {
		round := strconv.Itoa(i)
		_, err = db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by)
			SELECT n || $1::text, n, 'mrn://asset/table/postgresql/' || n || $1::text, 'Table', '{PostgreSQL}', CASE WHEN n LIKE 'p%' THEN '{}' ELSE '{"partition_key": "RANGE (d)"}'::jsonb END, 'p'
			FROM unnest('{old1_,old2_,new1_,new2_,p1_,p2_,p3_,p4_,p5_,p6_}'::text[]) n`, round)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type)
			SELECT $2, 'mrn://asset/table/postgresql/' || t || $1::text, 'mrn://asset/table/postgresql/' || p || $1::text, 'CONTAINS'
			FROM unnest('{old1_,old2_}'::text[]) t, unnest('{p1_,p2_,p3_,p4_,p5_,p6_}'::text[]) p ORDER BY random()`, round, event)
		require.NoError(t, err)
		var wg sync.WaitGroup
		for _, n := range []string{"1_", "2_"} {
			wg.Go(func() { assert.NoError(t, repo.MergeAssets(context.Background(), "old"+n+round, "new"+n+round)) })
		}
		wg.Wait()
	}
	var moved int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM lineage_edges WHERE source_mrn LIKE '%/new%'`).Scan(&moved))
	assert.Equal(t, 480, moved)
}

// The tables share no partition here, but partitions of their partitions.
func TestMergesOfTablesThatSharePartitionsOfPartitionsDoNotLockEachOther(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	const event = "11111111-1111-4111-8111-111111111111"
	_, err := db.Exec(t.Context(), `INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'COMPLETE', '{}')`, event)
	require.NoError(t, err)
	for i := range 40 {
		round := strconv.Itoa(i)
		_, err = db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by)
			SELECT n || $1::text, n, 'mrn://asset/table/postgresql/' || n || $1::text, 'Table', '{PostgreSQL}', CASE WHEN n LIKE 'r%' THEN '{}' ELSE '{"partition_key": "RANGE (d)"}'::jsonb END, 'p'
			FROM unnest('{old1_,old2_,new1_,new2_,q3_,q4_,q5_,q6_,r1_,r2_}'::text[]) n`, round)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type)
			SELECT $2, 'mrn://asset/table/postgresql/' || t || $1::text, 'mrn://asset/table/postgresql/' || p || $1::text, 'CONTAINS'
			FROM (VALUES ('old1_', 'q3_'), ('old1_', 'q4_'), ('old2_', 'q5_'), ('old2_', 'q6_'), ('q3_', 'r1_'), ('q4_', 'r2_'), ('q5_', 'r2_'), ('q6_', 'r1_')) e(t, p)`, round, event)
		require.NoError(t, err)
		var wg sync.WaitGroup
		for _, n := range []string{"1_", "2_"} {
			wg.Go(func() { assert.NoError(t, repo.MergeAssets(context.Background(), "old"+n+round, "new"+n+round)) })
		}
		wg.Wait()
	}
}
