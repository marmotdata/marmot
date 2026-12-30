package runs

import (
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const removedFixture = `
	INSERT INTO users (id, username, name) VALUES ('00000000-0000-0000-0000-0000000000b0', 'bo', 'Bo');
	INSERT INTO data_products (id, name) VALUES ('00000000-0000-0000-0000-0000000000d1', 'Sales'), ('00000000-0000-0000-0000-0000000000d2', 'Finance');
	INSERT INTO tasks (id, name, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds)
		VALUES ('00000000-0000-0000-0000-0000000000a5', 'Check it', 'Check', 'manual', 'user', 'ana', 1, 1, 1, 1, 1);`

// peopleAdded is what people do to $1, an asset's id, that does not keep it.
var peopleAdded = []string{
	`INSERT INTO asset_subscriptions (asset_id, user_id, notification_types) SELECT $1, id, '["schema_change"]' FROM users WHERE username IN ('ana', 'bo')`,
	`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT id, $1, 'manual' FROM data_products`,
	`UPDATE tasks SET asset_id = $1`,
}

// rowsOf counts what is there of an asset.
func rowsOf(t *testing.T, db *pgxpool.Pool, id string) (n struct{ followers, products, tasks, rows int }) {
	t.Helper()
	require.NoError(t, db.QueryRow(t.Context(), `SELECT (SELECT COUNT(*) FROM asset_subscriptions WHERE asset_id = $1 AND notification_types = '["schema_change"]'),
		(SELECT COUNT(*) FROM data_product_memberships WHERE asset_id = $1 AND source = 'manual'), (SELECT COUNT(*) FROM tasks WHERE asset_id = $1), (SELECT COUNT(*) FROM removed_assets)`, id).
		Scan(&n.followers, &n.products, &n.tasks, &n.rows))
	return n
}

// leaves makes a table people added things to and a run that no longer finds it.
func leaves(t *testing.T) (*attachEnv, *pgxpool.Pool, *asset.Asset) {
	t.Helper()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture+removedFixture)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	was := env.find(t, oldTable)
	for _, add := range peopleAdded {
		_, err := db.Exec(t.Context(), add, was.ID)
		require.NoError(t, err)
	}
	gone, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.Equal(t, []string{oldTable}, gone.StaleEntitiesRemoved)
	require.Nil(t, env.find(t, oldTable), "the catalog shows what the login sees")
	return env, db, was
}

func TestAnAssetARunFindsAgainIsTheSameOne(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	env.run(t, "another", []CreateAssetInput{tableAt(oldTable)}, nil)
	now := env.find(t, oldTable)
	require.NotNil(t, now)
	assert.Equal(t, was.ID, now.ID)
	assert.True(t, was.CreatedAt.Equal(now.CreatedAt))
	n := rowsOf(t, db, was.ID)
	assert.Equal(t, 2, n.followers)
	assert.Equal(t, 2, n.products)
	assert.Equal(t, 1, n.tasks)
	assert.Zero(t, n.rows, "nothing stays behind")
}

func TestWhatIsGoneMeanwhileDoesNotComeBack(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	_, err := db.Exec(t.Context(), `DELETE FROM users WHERE username = 'bo'; DELETE FROM data_products WHERE name = 'Sales'; DELETE FROM tasks`)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	require.NotNil(t, env.find(t, oldTable))
	n := rowsOf(t, db, was.ID)
	assert.Equal(t, 1, n.followers)
	assert.Equal(t, 1, n.products)
	assert.Zero(t, n.tasks)
}

func TestAnAssetRemovedLongAgoIsNew(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	_, err := db.Exec(t.Context(), `UPDATE removed_assets SET removed_at = NOW() - INTERVAL '91 days'`)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.NotEqual(t, was.ID, env.find(t, oldTable).ID)
	require.NoError(t, NewSchedulePostgresRepository(db).ForgetRemovedAssets(t.Context()))
	assert.Zero(t, rowsOf(t, db, was.ID).rows)
}

func TestAnAssetSomebodyDeletedDoesNotComeBack(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	made, err := env.assets.Create(t.Context(), asset.CreateInput{Name: was.Name, MRN: was.MRN, Type: "Table", Providers: was.Providers, CreatedBy: "ana"})
	require.NoError(t, err)
	assert.NotEqual(t, was.ID, made.ID, "a person makes a new one")
	require.NoError(t, env.assets.Delete(t.Context(), made.ID))
	assert.Zero(t, rowsOf(t, db, was.ID).rows)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.NotEqual(t, was.ID, env.find(t, oldTable).ID)
}

func TestARunIsNotStoppedByWhatCannotComeBack(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]string{
		"the id is taken":        `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT asset_id, 'x', 'mrn://asset/table/postgresql/x', 'Table', '{PostgreSQL}', '{}', 'test' FROM removed_assets`,
		"the table is not there": `DROP TABLE removed_assets`,
	} {
		t.Run(name, func(t *testing.T) {
			env, db, was := leaves(t)
			_, err := db.Exec(t.Context(), spoil)
			require.NoError(t, err)
			back, _ := env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			require.Equal(t, StatusCreated, back.Assets[0].Status)
			require.NotNil(t, env.find(t, oldTable))
			assert.NotEqual(t, was.ID, env.find(t, oldTable).ID)
		})
	}
}

// A note that is no use costs neither the run nor the asset's id, and holds up no other asset.
func TestANoteThatIsNoUseHoldsUpNothing(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture+removedFixture)
	require.NoError(t, err)
	all := []CreateAssetInput{tableAt(oldTable), tableAt(newTable), tableAt("mrn://asset/table/postgresql/wh.raw.third")}
	env.run(t, "p", all, nil)
	bad, good := env.find(t, oldTable).ID, env.find(t, newTable).ID
	_, err = db.Exec(t.Context(), `INSERT INTO asset_subscriptions (asset_id, user_id, notification_types) SELECT a, id, '["schema_change"]' FROM users, unnest(ARRAY[$1, $2]) a WHERE username IN ('ana', 'bo')`, bad, good)
	require.NoError(t, err)
	env.run(t, "p", all[2:], nil)
	_, err = db.Exec(t.Context(), `UPDATE removed_assets SET kept = '{"followers": [{"user_id": "nobody"}]}' WHERE asset_id = $1`, bad)
	require.NoError(t, err)
	env.run(t, "p", all, nil)
	assert.Equal(t, bad, env.find(t, oldTable).ID)
	assert.Equal(t, good, env.find(t, newTable).ID)
	assert.Equal(t, 2, rowsOf(t, db, good).followers)
}

func TestWhatPeopleTookOffStaysOffWhenTheAssetComesBack(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	sent := tableAt(oldTable)
	sent.Tags = []string{"daily", "raw"}
	sent.ExternalLinks = []map[string]string{{"name": "Runbook", "url": "https://example.com/runbook"}, {"name": "Board", "url": "https://example.com/board"}}
	both := []CreateAssetInput{sent, tableAt(newTable)}
	env.run(t, "p", both, nil)
	id := env.find(t, oldTable).ID
	_, err := env.assets.RemoveTag(t.Context(), id, "raw")
	require.NoError(t, err)
	require.NoError(t, env.assets.TakeLinksOff(t.Context(), id, "https://example.com/board"))
	env.run(t, "p", both[1:], nil)
	require.Nil(t, env.find(t, oldTable))
	for range 2 {
		env.run(t, "p", both, nil)
		now := env.find(t, oldTable)
		require.Equal(t, id, now.ID)
		assert.Equal(t, []string{"daily"}, now.Tags)
		require.Len(t, now.ExternalLinks, 1)
		assert.Equal(t, "https://example.com/runbook", now.ExternalLinks[0].URL)
	}
	assert.Zero(t, rowsOf(t, db, id).rows)
}

// Both ends of an edge somebody drew go in one run and come back in one or in two, in either order.
func TestLineagePeopleDrewComesBackWithBothEnds(t *testing.T) {
	t.Parallel()
	const third = "mrn://asset/table/postgresql/wh.raw.third"
	for _, order := range [][]string{{oldTable, newTable}, {newTable, oldTable}} {
		for _, together := range []bool{true, false} {
			t.Run(fmt.Sprint(order[0], together), func(t *testing.T) {
				env, db := newWrittenEnv(t)
				env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable), tableAt(third)}, nil)
				_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "ana", nil)
				require.NoError(t, err)
				env.run(t, "p", []CreateAssetInput{tableAt(third)}, nil)
				require.Nil(t, env.find(t, oldTable))
				back := []CreateAssetInput{tableAt(third), tableAt(order[0])}
				if !together {
					env.run(t, "p", back, nil)
				}
				env.run(t, "p", append(back, tableAt(order[1])), nil)
				var drawn int
				require.NoError(t, db.QueryRow(t.Context(), `SELECT COUNT(*) FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 AND declared_by = 'ana'`, oldTable, newTable).Scan(&drawn))
				assert.Equal(t, 1, drawn)
			})
		}
	}
}

// What could not be drawn again at once may have been declared by a pipeline when the next run tries.
func TestLineageDeclaredMeanwhileIsNotDrawnTwice(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	both := []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}
	env.run(t, "p", both, nil)
	_, err := env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "ana", nil)
	require.NoError(t, err)
	env.run(t, "p", both[1:], nil)
	_, err = db.Exec(t.Context(), `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$; CREATE TRIGGER refuse BEFORE DELETE ON removed_lineage FOR EACH ROW EXECUTE FUNCTION refuse()`)
	require.NoError(t, err)
	env.run(t, "p", both, nil)
	_, err = env.lineage.CreateDeclaredLineage(t.Context(), oldTable, newTable, "DIRECT", "", "p", nil)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `DROP FUNCTION refuse CASCADE`)
	require.NoError(t, err)
	env.run(t, "p", both, nil)
	var edges, kept int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT (SELECT COUNT(*) FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2), (SELECT COUNT(*) FROM removed_lineage)`, oldTable, newTable).Scan(&edges, &kept))
	assert.Equal(t, 1, edges)
	assert.Zero(t, kept)
}

func TestAMergeHoldsWhenTheAssetComesBack(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
	env.run(t, "q", []CreateAssetInput{tableAt(newTable)}, nil)
	into := env.find(t, newTable).ID
	_, err := env.assets.Merge(t.Context(), env.find(t, oldTable).ID, into)
	require.NoError(t, err)
	other := "mrn://asset/table/postgresql/wh.raw.other"
	env.run(t, "p", []CreateAssetInput{tableAt(other)}, nil)
	env.run(t, "q", []CreateAssetInput{tableAt(other)}, nil)
	require.Nil(t, env.find(t, newTable))
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(other)}, nil)
	env.run(t, "q", []CreateAssetInput{tableAt(newTable), tableAt(other)}, nil)
	for _, m := range []string{oldTable, newTable} {
		now, err := env.assets.GetByMRN(t.Context(), m)
		require.NoError(t, err)
		assert.Equal(t, into, now.ID, m)
	}
}

func TestAnAssetComesBackUnderTheMRNANewPluginGivesIt(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	moved := tableAt("mrn://asset/table/postgresql/wh.sales.old")
	moved.PreviousMRNs = []string{oldTable}
	env.run(t, "p", []CreateAssetInput{moved, tableAt(newTable)}, nil)
	now := env.find(t, *moved.MRN)
	require.NotNil(t, now)
	assert.Equal(t, was.ID, now.ID)
	assert.Equal(t, 2, rowsOf(t, db, was.ID).followers)
	found, err := env.assets.GetByMRN(t.Context(), oldTable)
	require.NoError(t, err)
	assert.Equal(t, was.ID, found.ID)
}

func TestTwoRunsThatBringAnAssetBackAtOnceBothWriteToIt(t *testing.T) {
	t.Parallel()
	env, db, was := leaves(t)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() { env.run(t, fmt.Sprintf("p%d", i), []CreateAssetInput{tableAt(oldTable)}, nil) })
	}
	wg.Wait()
	now := env.find(t, oldTable)
	require.NotNil(t, now)
	assert.Equal(t, was.ID, now.ID)
	assert.Len(t, env.writers(t, now), 6)
	assert.Equal(t, 2, rowsOf(t, db, was.ID).followers)
}

// A mark that holds data back, or a fact somebody confirmed, comes back in the same step as the asset: a table that came back without it would be open.
func TestWhatPeopleSaidOfAColumnOrConfirmedComesBackWithTheAsset(t *testing.T) {
	t.Parallel()
	for name, say := range map[string]string{
		"personal":         `INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'email', true)`,
		"certified":        `INSERT INTO asset_field_annotations (asset_id, field_path, certified) VALUES ($1, 'email', true)`,
		"a term":           `WITH f AS (INSERT INTO asset_field_annotations (asset_id, field_path) VALUES ($1, 'email') RETURNING *) INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id) SELECT asset_id, schema_name, field_path, '00000000-0000-0000-0000-000000000002' FROM f`,
		"a confirmed fact": `WITH k AS (UPDATE knowledge_entries SET origin = '{"said_by": "ana"}', confirm_by = NULL) INSERT INTO knowledge_links (entry_id, relation, target_id, kind) VALUES ('note', 'about', $1, 'note')`,
	} {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			id := env.find(t, oldTable).ID
			_, err = db.Exec(t.Context(), say, id)
			require.NoError(t, err)
			said := func() []string {
				return stringsOf(t, db, `SELECT concat_ws(' ', field_path, pii, certified, (SELECT count(*) FROM asset_field_terms t WHERE t.asset_id = f.asset_id)) FROM asset_field_annotations f WHERE asset_id = '`+id+`'
					UNION ALL SELECT entry_id || ' ' || relation FROM knowledge_links WHERE target_id = '`+id+`'`)
			}
			before := said()
			require.Len(t, before, 1)
			env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			require.Nil(t, env.find(t, oldTable))
			assert.Empty(t, said())
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			require.Equal(t, id, env.find(t, oldTable).ID)
			assert.Equal(t, before, said())
			assert.Zero(t, rowsOf(t, db, id).rows)
		})
	}
}

// What people added to another system's asset must not end up on one a community plugin makes in its place.
func TestACommunityPluginBringsBackOnlyItsOwnAssets(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": {}})
	orders, widgets, other := pgTable("orders"), pgTable("widgets"), pgTable("other")
	f.mustRun(t, "shop", "postgresql", batch{assets: []CreateAssetInput{orders, other}})
	f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{widgets, pgTable("mine")}})
	foreign, own := f.get(t, *orders.MRN).ID, f.get(t, *widgets.MRN).ID
	f.mustRun(t, "shop", "postgresql", batch{assets: []CreateAssetInput{other}})
	f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{pgTable("mine")}})
	require.Nil(t, f.get(t, *orders.MRN))
	require.Nil(t, f.get(t, *widgets.MRN))
	f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{pgTable("mine"), widgets, orders}})
	assert.NotEqual(t, foreign, f.get(t, *orders.MRN).ID)
	assert.Equal(t, own, f.get(t, *widgets.MRN).ID)
}
