package runs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataproduct"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const thirdTable = "mrn://asset/table/postgresql/wh.raw.third"

func countOf(t *testing.T, db *pgxpool.Pool, q string, args ...any) (n int) {
	t.Helper()
	require.NoError(t, db.QueryRow(context.Background(), q, args...).Scan(&n))
	return n
}

func mustExec(t *testing.T, db *pgxpool.Pool, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(context.Background(), q, args...)
	require.NoError(t, err)
}

// The other end of a drawn edge was renamed, or merged into another, while this one was away.
func TestRemovedEdgeWhoseOtherEndGotAnotherMRN(t *testing.T) {
	t.Parallel()
	const renamed = "mrn://asset/table/postgresql/wh.sales.new"
	for _, how := range []string{"renamed", "merged"} {
		t.Run(how, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, nil)
			env.run(t, "q", []CreateAssetInput{tableAt(newTable), tableAt("mrn://asset/table/postgresql/wh.raw.w")}, nil)
			_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "", nil)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(thirdTable)}, nil)
			require.Nil(t, env.find(t, oldTable))
			if how == "renamed" {
				require.NoError(t, env.assets.MoveMRN(t.Context(), env.find(t, newTable).ID, renamed, "x"))
			} else {
				_, err := env.assets.Merge(t.Context(), env.find(t, newTable).ID, env.find(t, "mrn://asset/table/postgresql/wh.raw.w").ID)
				require.NoError(t, err)
			}
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, nil)
			assert.Equal(t, 1, countOf(t, db, `SELECT count(*) FROM lineage_edges WHERE source_mrn = $1`, oldTable), "drawn edge")
		})
	}
}

// One pipeline drops a table in the moment another first sends it, as when a pipeline is replaced by another.
func TestRemovedHandoverAtOnce(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	mustExec(t, db, writtenFixture)
	const n = 60
	all := []CreateAssetInput{tableAt(thirdTable)}
	for i := range n {
		all = append(all, tableAt(fmt.Sprintf("mrn://asset/table/postgresql/wh.raw.h%02d", i)))
	}
	env.run(t, "p", all, nil)
	mustExec(t, db, `INSERT INTO asset_subscriptions (asset_id, user_id, notification_types) SELECT id, '00000000-0000-0000-0000-000000000001', '["schema_change"]' FROM assets WHERE type = 'Table'`)
	ids := map[string]string{}
	for _, a := range all[1:] {
		ids[*a.MRN] = env.find(t, *a.MRN).ID
	}
	var wg sync.WaitGroup
	var res *ProcessAssetsResponse
	wg.Go(func() { env.run(t, "p", all[:1], nil) })
	wg.Go(func() { res, _ = env.run(t, "q", all, nil) })
	wg.Wait()
	missing, other, failed := 0, 0, 0
	for m, id := range ids {
		if a := env.find(t, m); a == nil {
			missing++
		} else if a.ID != id {
			other++
		}
	}
	for _, a := range res.Assets {
		if a.Status == StatusFailed {
			failed++
		}
	}
	t.Logf("handover of %d: %d missing, %d with a new id, %d failed, %d rows left", n, missing, other, failed, countOf(t, db, `SELECT count(*) FROM removed_assets`))
	env.run(t, "q", all, nil)
	other = 0
	for m, id := range ids {
		if env.find(t, m).ID != id {
			other++
		}
	}
	assert.Zero(t, other)
	assert.Equal(t, n, countOf(t, db, `SELECT count(*) FROM asset_subscriptions s JOIN assets a ON a.id = s.asset_id WHERE a.name LIKE 'h%'`), "followers")
}

// A run cut short between assets, then the next.
func TestRemovedCancelled(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	ctx, cancel := context.WithCancel(ReadInFull(t.Context()))
	run, err := env.service.StartRun(ctx, "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	many := []CreateAssetInput{tableAt(newTable), tableAt(oldTable)}
	for i := range 200 {
		many = append(many, tableAt(fmt.Sprintf("mrn://asset/table/postgresql/wh.raw.m%d", i)))
	}
	go func() {
		for countOf(t, db, `SELECT count(*) FROM assets WHERE mrn = $1`, oldTable) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	_, err = env.service.ProcessEntities(ctx, run.RunID, many, nil, nil, nil, nil, "p", "postgresql")
	t.Logf("cut short: %v", err)
	assert.Equal(t, was.ID, env.find(t, oldTable).ID)
	_ = env.service.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, &plugin.RunSummary{}, "cut")
	env.run(t, "p", many, nil)
	assert.Equal(t, was.ID, env.find(t, oldTable).ID)
	assert.Equal(t, 2, rowsOf(t, db, was.ID).followers)
}

func TestRemovedAgainAndAgain(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	both := []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}
	for i := range 5 {
		env.run(t, "p", both, nil)
		now := env.find(t, oldTable)
		require.Equal(t, was.ID, now.ID, i)
		require.True(t, was.CreatedAt.Equal(now.CreatedAt), "%v %v", was.CreatedAt, now.CreatedAt)
		if i == 0 {
			_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "", nil)
			require.NoError(t, err)
		}
		n := rowsOf(t, db, was.ID)
		require.Equal(t, []int{2, 2, 1, 0}, []int{n.followers, n.products, n.tasks, n.rows})
		require.Equal(t, 1, countOf(t, db, `SELECT count(*) FROM lineage_edges`))
		env.run(t, "p", both[1:], nil)
		require.Nil(t, env.find(t, oldTable))
	}
}

// A person makes the asset again by hand, so its row stays. Another asset that names the MRN as an earlier one must not get the first one's followers.
func TestRemovedRowOfAnMRNThatIsTaken(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	made, err := env.assets.Create(t.Context(), asset.CreateInput{Name: was.Name, MRN: was.MRN, Type: "Table", Providers: was.Providers, CreatedBy: "ana"})
	require.NoError(t, err)
	moved := tableAt("mrn://asset/table/postgresql/wh.sales.old")
	moved.PreviousMRNs = []string{oldTable}
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), moved, tableAt(newTable)}, nil)
	now := env.find(t, *moved.MRN)
	require.NotNil(t, now)
	assert.NotNil(t, env.find(t, oldTable))
	assert.Equal(t, made.ID, env.find(t, oldTable).ID)
	assert.NotEqual(t, was.ID, now.ID, "another asset got the identity of the removed one")
	assert.Zero(t, rowsOf(t, db, now.ID).followers)
}

// Two rows claim an MRN: one had it before, one had it last.
func TestRemovedTwoRowsOneMRN(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable), tableAt(thirdTable)}, nil)
	x, y := env.find(t, oldTable), env.find(t, newTable)
	env.run(t, "p", []CreateAssetInput{tableAt(thirdTable)}, nil)
	mustExec(t, db, `UPDATE removed_assets SET old_mrns = ARRAY[$1::text] WHERE asset_id = $2`, oldTable, y.ID)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, nil)
	assert.Equal(t, x.ID, env.find(t, oldTable).ID, "the last one goes first")
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable), tableAt(thirdTable)}, nil)
	assert.Equal(t, y.ID, env.find(t, newTable).ID)
	assert.Equal(t, 0, countOf(t, db, `SELECT count(*) FROM mrn_aliases WHERE alias = $1`, oldTable))
}

// An alias of the removed one has gone to another asset meanwhile.
func TestRemovedAliasTakenMeanwhile(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	const alias = "mrn://asset/table/postgresql/wh.raw.older"
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	require.NoError(t, env.assets.AddAlias(t.Context(), was.ID, alias, "x"))
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	t.Logf("aliases left behind by a removal: %d", countOf(t, db, `SELECT count(*) FROM mrn_aliases WHERE entity_id = $1`, was.ID))
	other := env.find(t, newTable)
	require.NoError(t, env.assets.AddAlias(t.Context(), other.ID, alias, "x"))
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.Equal(t, was.ID, env.find(t, oldTable).ID)
	got, err := env.assets.GetByMRN(t.Context(), alias)
	require.NoError(t, err)
	assert.Equal(t, other.ID, got.ID)
}

// Counts and search after a removal and a return are what a fresh count gives.
func TestRemovedCountsAndSearch(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	sent := tableAt(oldTable)
	sent.Tags = []string{"daily", "raw"}
	both := []CreateAssetInput{sent, tableAt(newTable)}
	env.run(t, "p", both, nil)
	snap := func() (out string) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT jsonb_build_object('tags', (SELECT jsonb_agg(to_jsonb(x) ORDER BY x::text) FROM (SELECT tag, count(*) FROM asset_tags GROUP BY tag) x),
			'search', (SELECT jsonb_agg(to_jsonb(s) - 'updated_at' - 'created_at' ORDER BY entity_id) FROM search_index s WHERE type = 'asset'),
			'counts', (SELECT jsonb_agg(to_jsonb(c) ORDER BY to_jsonb(c)::text) FROM summary_counts c WHERE count > 0))::text`).Scan(&out))
		return out
	}
	before := snap()
	for range 3 {
		env.run(t, "p", both[1:], nil)
		assert.NotEqual(t, before, snap())
		env.run(t, "p", both, nil)
		assert.JSONEq(t, before, snap())
	}
}

// One end is saved a moment after the other end has looked for it: the edge must be drawn or wait, not vanish.
func TestRemovedEdgeWhileTheOtherEndIsBeingSaved(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	w := tableAt("mrn://asset/table/postgresql/wh.raw.w")
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, nil)
	env.run(t, "q", []CreateAssetInput{tableAt(newTable), w}, nil)
	_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "", nil)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(thirdTable)}, nil)
	env.run(t, "q", []CreateAssetInput{w}, nil)
	mustExec(t, db, `CREATE FUNCTION t_late() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.mrn = '`+newTable+`' THEN PERFORM pg_sleep(4); END IF; RETURN NULL; END $$;
		CREATE CONSTRAINT TRIGGER t_late AFTER INSERT ON assets DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION t_late()`)
	var wg sync.WaitGroup
	wg.Go(func() { env.run(t, "q", []CreateAssetInput{tableAt(newTable), w}, nil) })
	for countOf(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	wg.Go(func() { env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, nil) })
	wg.Wait()
	assert.Equal(t, 1, countOf(t, db, `SELECT count(*) FROM lineage_edges`)+countOf(t, db, `SELECT count(*) FROM removed_lineage`))
}

// Two runs bring back the two ends of a drawn edge at the same moment. Every insert into assets waits for the count rows, so one run can hold those and want the other's row while the other holds its row and wants the counts.
func removedPairAtOnce(t *testing.T, rounds int, slow bool) (newID, lostFollowers, lostEdges int) {
	env, db := newWrittenEnv(t)
	mustExec(t, db, writtenFixture)
	w := tableAt("mrn://asset/table/postgresql/wh.raw.w")
	withA, withB := []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}, []CreateAssetInput{tableAt(newTable), w}
	env.run(t, "p", withA, nil)
	env.run(t, "q", withB, nil)
	for i := range rounds {
		x, y := env.find(t, oldTable).ID, env.find(t, newTable).ID
		mustExec(t, db, `DELETE FROM lineage_edges; DELETE FROM asset_subscriptions`)
		_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "", nil)
		require.NoError(t, err)
		mustExec(t, db, `INSERT INTO asset_subscriptions (asset_id, user_id, notification_types) SELECT id, '00000000-0000-0000-0000-000000000001', '["schema_change"]' FROM assets WHERE id IN ($1, $2)`, x, y)
		env.run(t, "q", withB[1:], nil) // so that the row of q's table has the edge
		env.run(t, "p", withA[1:], nil)
		if slow && i == 0 {
			mustExec(t, db, `CREATE FUNCTION t_slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(3); RETURN NEW; END $$`)
			mustExec(t, db, `CREATE TRIGGER t_slow BEFORE INSERT ON asset_subscriptions FOR EACH ROW WHEN (NEW.asset_id = '`+y+`') EXECUTE FUNCTION t_slow()`)
		}
		var wg sync.WaitGroup
		wg.Go(func() { env.run(t, "q", withB, nil) })
		if slow {
			for countOf(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
		wg.Go(func() { env.run(t, "p", withA, nil) })
		wg.Wait()
		for m, id := range map[string]string{oldTable: x, newTable: y} {
			if env.find(t, m).ID != id {
				newID++
			}
		}
		lostFollowers += 2 - countOf(t, db, `SELECT count(*) FROM asset_subscriptions`)
		lostEdges += 1 - countOf(t, db, `SELECT count(*) FROM lineage_edges`)
	}
	return newID, lostFollowers, lostEdges
}

func TestRemovedPairAtOnceForced(t *testing.T) {
	t.Parallel()
	ids, followers, edges := removedPairAtOnce(t, 1, true)
	assert.Equal(t, []int{0, 0, 0}, []int{ids, followers, edges}, "ids, followers, edges lost")
}

func TestRemovedPairAtOnceByChance(t *testing.T) {
	t.Parallel()
	ids, followers, edges := removedPairAtOnce(t, 60, false)
	t.Logf("60 rounds: %d new ids, %d followers, %d edges lost", ids, followers, edges)
	assert.Equal(t, []int{0, 0, 0}, []int{ids, followers, edges}, "ids, followers, edges lost")
}

// A person deletes the asset in the moment a run removes it: whoever is first, if the person's deletion succeeded nothing may come back.
func TestRemovedPersonAndRunDeleteAtOnce(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	both := []CreateAssetInput{tableAt(oldTable), tableAt(thirdTable)}
	env.run(t, "p", both, nil)
	person, leftover, came := 0, 0, 0
	for range 40 {
		id := env.find(t, oldTable).ID
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { env.run(t, "p", both[1:], nil) })
		wg.Go(func() {
			for range 3 {
				time.Sleep(4 * time.Millisecond)
				if err = env.assets.Delete(context.Background(), id); err == nil {
					return
				}
			}
		})
		wg.Wait()
		if err == nil {
			person++
			leftover += countOf(t, db, `SELECT count(*) FROM removed_assets`)
		}
		env.run(t, "p", both, nil)
		if err == nil && env.find(t, oldTable).ID == id {
			came++
		}
	}
	t.Logf("the person's deletion won %d of 40; rows left behind %d, came back %d", person, leftover, came)
	assert.Zero(t, leftover)
	assert.Zero(t, came)
}

// Whatever fails while an asset comes back, the run succeeds, the asset keeps its id and the next run gives it the rest.
func TestRemovedErrorsInside(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]string{
		"followers": "asset_subscriptions", "products": "data_product_memberships", "contributions": "asset_contributions", "aliases": "mrn_aliases", "edges": "lineage_edges", "the row": "removed_assets", "tasks": "tasks",
	} {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			mustExec(t, db, writtenFixture+removedFixture)
			sent := tableAt(oldTable)
			sent.Tags = []string{"daily", "raw"}
			env.run(t, "p", []CreateAssetInput{sent, tableAt(newTable)}, nil)
			was := env.find(t, oldTable)
			for _, add := range peopleAdded {
				mustExec(t, db, add, was.ID)
			}
			require.NoError(t, env.assets.AddAlias(t.Context(), was.ID, "mrn://asset/table/postgresql/wh.raw.older", "x"))
			_, err := env.assets.RemoveTag(t.Context(), was.ID, "raw")
			require.NoError(t, err)
			_, err = env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "", nil)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			require.Nil(t, env.find(t, oldTable))
			// only within a transaction that has touched the old id
			mustExec(t, db, `CREATE FUNCTION t_raise() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
				IF to_jsonb(COALESCE(NEW, OLD))::text LIKE '%`+was.ID+`%' OR TG_TABLE_NAME = 'lineage_edges' THEN RAISE EXCEPTION 'forced'; END IF; RETURN COALESCE(NEW, OLD); END $$;
				CREATE TRIGGER t_raise BEFORE INSERT OR UPDATE OR DELETE ON `+on+` FOR EACH ROW EXECUTE FUNCTION t_raise()`)
			back, _ := env.run(t, "p", []CreateAssetInput{sent, tableAt(newTable)}, nil)
			assert.Equal(t, StatusCreated, back.Assets[0].Status)
			now := env.find(t, oldTable)
			require.NotNil(t, now)
			assert.Equal(t, was.ID, now.ID, "a lost id would be lost for good")
			assert.Equal(t, "from the source", *now.Description)
			if on != "asset_contributions" {
				assert.Equal(t, []string{"daily"}, now.Tags)
			}
			mustExec(t, db, `DROP FUNCTION t_raise CASCADE`)
			env.run(t, "p", []CreateAssetInput{sent, tableAt(newTable)}, nil)
			n := rowsOf(t, db, was.ID)
			assert.Equal(t, []int{2, 2, 1, 0}, []int{n.followers, n.products, n.tasks, n.rows}, "the next run gives back what this one could not")
			assert.Equal(t, 1, countOf(t, db, `SELECT count(*) FROM lineage_edges`))
			assert.Zero(t, countOf(t, db, `SELECT count(*) FROM removed_lineage`))
			old, err := env.assets.GetByMRN(t.Context(), "mrn://asset/table/postgresql/wh.raw.older")
			require.NoError(t, err)
			assert.Equal(t, was.ID, old.ID)
		})
	}
}

// A statement that hangs inside is cut by the database's own limit.
func TestRemovedTimeoutInside(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	mustExec(t, db, `CREATE FUNCTION t_hang() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(20); RETURN NEW; END $$; CREATE TRIGGER t_hang BEFORE INSERT ON asset_subscriptions FOR EACH ROW EXECUTE FUNCTION t_hang()`)
	cfg := db.Config().Copy()
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "1500"
	short, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer short.Close()
	assets := asset.NewService(asset.NewPostgresRepository(short, recorderStub{}))
	e2 := &attachEnv{service: NewService(NewPostgresRepository(short), assets, lineage.NewService(lineage.NewPostgresRepository(short), assets), nil, nil, recorderStub{}), assets: assets}
	back, _ := e2.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.Equal(t, StatusCreated, back.Assets[0].Status)
	assert.Equal(t, was.ID, env.find(t, oldTable).ID)
	assert.Len(t, env.writers(t, env.find(t, oldTable)), 1)
	assert.Equal(t, 1, rowsOf(t, db, was.ID).rows, "kept for the next run")
}

// Another run brings the asset back after the removal is saved and before the server has tidied up after it, under the same id now.
func TestRemovedTidyingAfterTheAssetIsBack(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	mustExec(t, db, writtenFixture+removedFixture)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	was := env.find(t, oldTable)
	for _, add := range peopleAdded {
		mustExec(t, db, add, was.ID)
	}
	env.assets.SetMembershipObserver(&tidiesLate{store: dataproduct.NewPostgresMembershipRepository(db, recorderStub{}), gap: func() { env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil) }})
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	assert.Equal(t, was.ID, env.find(t, oldTable).ID)
	assert.Equal(t, 2, rowsOf(t, db, was.ID).products, "hand-added data products")
}

type tidiesLate struct {
	store *dataproduct.PostgresMembershipRepository
	once  sync.Once
	gap   func()
}

func (o *tidiesLate) OnAssetCreated(context.Context, *asset.Asset) {}

// OnAssetDeleted does what the data products' own observer does, after another run got in between.
func (o *tidiesLate) OnAssetDeleted(ctx context.Context, id string) error {
	o.once.Do(o.gap)
	return o.store.DeleteMembershipsByAsset(ctx, id)
}

// An external search index is told of an asset that comes back as often as of one that is new.
func TestRemovedIsListedForTheSearchLikeANewOne(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	mustExec(t, db, `INSERT INTO instance_settings (key, value) VALUES ('search.external_index', '"x"'); DELETE FROM search_unsent`)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable), tableAt(thirdTable)}, nil)
	listed := func(m string) int {
		return countOf(t, db, `SELECT count(*) FROM search_unsent WHERE type = 'asset' AND entity_id = $1`, env.find(t, m).ID)
	}
	require.Equal(t, was.ID, env.find(t, oldTable).ID)
	assert.NotZero(t, listed(oldTable))
	assert.Equal(t, listed(thirdTable), listed(oldTable))
	assert.Zero(t, listed(newTable))
}
