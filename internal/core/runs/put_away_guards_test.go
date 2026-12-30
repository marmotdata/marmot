package runs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Whatever a source stops sending leaves everyone's sight whether or not people wrote on it, unless a guard says that the source could not be read or somebody else still describes it. These tests are the guards, with words on every asset.

// everyWord writes on every asset that is no knowledge entry whatever a person can write.
const everyWord = `
	UPDATE assets SET user_description = 'about ' || name WHERE type <> 'Note';
	INSERT INTO asset_owners (asset_id, user_id) SELECT id, '00000000-0000-0000-0000-000000000001' FROM assets WHERE type <> 'Note';
	INSERT INTO asset_terms (asset_id, glossary_term_id, source, created_by) SELECT id, '00000000-0000-0000-0000-000000000002', 'user', '00000000-0000-0000-0000-000000000001' FROM assets WHERE type <> 'Note';
	INSERT INTO asset_field_annotations (asset_id, field_path, description, pii) SELECT id, 'total', 'In pence', true FROM assets WHERE type <> 'Note';
	INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id) SELECT id, '', 'total', '00000000-0000-0000-0000-000000000002' FROM assets WHERE type <> 'Note';
	INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT id, 'api:user:00000000-0000-0000-0000-000000000001', 'manual', '{"tags": ["month-end"]}' FROM assets WHERE type <> 'Note';
	UPDATE assets SET tags = tags || '{month-end}' WHERE type <> 'Note';
	INSERT INTO doc_pages (entity_type, entity_id, title, content, created_by) SELECT 'asset', mrn, 'How it is made', 'By hand', '00000000-0000-0000-0000-000000000001' FROM assets WHERE type <> 'Note';
	INSERT INTO documentation (mrn, source, content) SELECT mrn, 'handbook', 'From the handbook' FROM assets WHERE type <> 'Note';
	INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank, name_key) SELECT 'note', 'about', a.id, k.kind, k.state_rank, 'note' FROM assets a, knowledge_entries k WHERE a.type <> 'Note' AND k.asset_id = 'note';`

// aboutAssets lists every row that holds an asset's id or MRN, but for what a run's own send sets, from the database's own list of keys and the tables that have none.
func aboutAssets(t *testing.T, db *pgxpool.Pool) map[string][]string {
	t.Helper()
	keys, err := db.Query(t.Context(), `
		SELECT c.conrelid::regclass::text, a.attname::text FROM pg_constraint c JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
		WHERE c.contype = 'f' AND c.confrelid = 'assets'::regclass ORDER BY 1, 2`)
	require.NoError(t, err)
	type key struct{ Table, Column string }
	list, err := pgx.CollectRows(keys, pgx.RowToStructByPos[key])
	require.NoError(t, err)
	require.NotEmpty(t, list)
	queries := map[string]string{
		"assets":            `SELECT concat_ws('|', id, mrn, name, description, user_description, created_at, (SELECT array_agg(t ORDER BY t) FROM unnest(tags) t)) FROM assets`,
		"doc_pages":         `SELECT (to_jsonb(t) - 'updated_at')::text FROM doc_pages t`,
		"doc_images":        `SELECT to_jsonb(t)::text FROM doc_images t`,
		"documentation":     `SELECT to_jsonb(t)::text FROM documentation t`,
		"mrn_aliases":       `SELECT concat_ws('|', alias, entity_id) FROM mrn_aliases`,
		"asset_field_terms": `SELECT to_jsonb(t)::text FROM asset_field_terms t`,
	}
	for _, k := range list {
		switch k.Table {
		case "asset_contributions":
			// The writer's own words are sent anew, with the time of the send.
			queries[k.Table] = `SELECT CASE WHEN writer LIKE 'run:%' THEN concat_ws('|', asset_id, writer, role, fields) ELSE to_jsonb(t)::text END FROM asset_contributions t`
		case "knowledge_entries":
			queries[k.Table] = `SELECT concat_ws('|', asset_id, kind, status, fields, review_reason) FROM knowledge_entries`
		case "knowledge_checks":
			queries[k.Table] = `SELECT concat_ws('|', id, asset_id, statement, selector_value) FROM knowledge_checks`
		default:
			queries[k.Table] = `SELECT to_jsonb(t)::text FROM ` + k.Table + ` t`
		}
	}
	out := map[string][]string{}
	for table, q := range queries {
		out[table] = stringsOf(t, db, q+` ORDER BY 1`)
	}
	return out
}

func requireSameWords(t *testing.T, want, got map[string][]string) {
	t.Helper()
	for table, rows := range want {
		assert.Equal(t, rows, got[table], table)
	}
}

func wordsOnEverything(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := db.Exec(t.Context(), everyWord)
	require.NoError(t, err)
}

func shelf(n int) []CreateAssetInput {
	out := make([]CreateAssetInput, n)
	for i := range out {
		out[i] = tableAt(fmt.Sprintf("mrn://asset/table/postgresql/wh.raw.t%03d", i))
	}
	return out
}

func TestWordsStayInSightWhenARunFindsNothing(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	env.run(t, "p", shelf(5), nil)
	wordsOnEverything(t, db)
	before := aboutAssets(t, db)
	found, _ := env.run(t, "p", nil, nil)
	assert.Empty(t, found.StaleEntitiesRemoved)
	requireSameWords(t, before, aboutAssets(t, db))
}

func TestWordsStayInSightWhileAPartIsUnread(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	_, err := e.pool.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	e.harvest(t, homelab())
	wordsOnEverything(t, e.pool)
	before := aboutAssets(t, e.pool)
	r := e.harvest(t, pve1Only(), off)
	assert.Empty(t, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, vm101))
	requireSameWords(t, before, aboutAssets(t, e.pool))
}

func TestWordsStayInSightWhileAContainerIsFoundEmpty(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	_, err := e.pool.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	e.emptyRun(t, server())
	wordsOnEverything(t, e.pool)
	r := e.emptyRun(t, only(shop, crm, public, stock, orders, items))
	assert.Empty(t, r.StaleEntitiesRemoved)
	assert.Equal(t, everythingRead, e.present(t), "the login may no longer list what crm holds")
}

// A login that lost its rights sees only the name of something closed.
func TestWordsStayInSightWhenTheLoginLostItsRights(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	all := shelf(5)
	env.run(t, "p", all, nil)
	wordsOnEverything(t, db)
	r, _ := env.run(t, "p", []CreateAssetInput{{MRN: all[0].MRN, Type: "Table", Providers: []string{"PostgreSQL"}, AttachOnly: true}}, nil)
	assert.Equal(t, []string{*all[0].MRN}, r.StaleEntitiesRemoved, "what is named as closed goes")
	for _, a := range all[1:] {
		assert.NotNil(t, env.find(t, *a.MRN))
	}
}

func TestWordsStayInSightWhileSomebodyElseDescribesTheAsset(t *testing.T) {
	t.Parallel()
	for name, describe := range map[string]func(t *testing.T, env *attachEnv, id string){
		"another pipeline": func(t *testing.T, env *attachEnv, _ string) {
			env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil)
		},
		"a person who upserted it by its MRN, stating its type": func(t *testing.T, env *attachEnv, id string) {
			_, err := env.assets.Contribute(t.Context(), id, "api:user:00000000-0000-0000-0000-000000000009", asset.RoleManual, asset.ContributionFields{Type: "Table", Providers: []string{"PostgreSQL"}}, true)
			require.NoError(t, err)
		},
		"a deleted pipeline whose assets were kept": func(t *testing.T, env *attachEnv, id string) {
			_, err := env.assets.Contribute(t.Context(), id, "run:gone/postgresql#schedule:"+gonePipeline, asset.RoleNative, contributionFields(tableAt(oldTable)), true)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			id := env.find(t, oldTable).ID
			describe(t, env, id)
			wordsOnEverything(t, db)
			r, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			assert.Empty(t, r.StaleEntitiesRemoved)
			assert.Equal(t, []string{oldTable}, r.StaleContributionsWithdrawn)
			now := env.find(t, oldTable)
			require.NotNil(t, now)
			assert.Equal(t, id, now.ID)
			assert.Equal(t, "about old", *now.UserDescription)
		})
	}
}

// failingSource finds what it is told to, or fails.
type failingSource struct {
	result *plugin.DiscoveryResult
	err    error
}

func (s *failingSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s *failingSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return s.result, s.err
}

func TestWordsStayInSightWhenARunFails(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	ctx := t.Context()
	_, err := e.pool.Exec(ctx, writtenFixture)
	require.NoError(t, err)
	name, described := "orders", "from the source"
	m := *tableAt(oldTable).MRN
	source := &failingSource{result: &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &described}}}}
	id := "test-fails-" + uuid.NewString()
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: id, Name: id}, source)
	plugin.GetLoadState().MarkReady()
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, &SchedulerConfig{DB: e.pool, SchedulerInterval: 50 * time.Millisecond})
	require.NoError(t, s.Start(context.WithoutCancel(ctx)))
	defer s.Stop()
	p, err := svc.CreateSchedule(ctx, "fails", id, map[string]any{}, "0 2 * * *", true, false, false, nil)
	require.NoError(t, err)
	run := func(n int, status string) {
		require.NoError(t, svc.UpdateScheduleNextRun(ctx, p.ID, time.Now().Add(-time.Second)))
		require.Eventually(t, func() bool {
			all, _, err := svc.ListJobRuns(ctx, &p.ID, nil, 10, 0)
			done := 0
			for _, r := range all {
				if r.Status == JobStatusSucceeded || r.Status == JobStatusFailed {
					done++
				}
			}
			return err == nil && done == n && string(all[0].Status) == status
		}, 20*time.Second, 20*time.Millisecond)
	}
	run(1, string(JobStatusSucceeded))
	wordsOnEverything(t, e.pool)
	before := aboutAssets(t, e.pool)
	source.result, source.err = nil, errors.New("the source did not answer")
	run(2, string(JobStatusFailed))
	requireSameWords(t, before, aboutAssets(t, e.pool))
}

func TestAFilterPutsWordsAwayAndMendingItBringsThemBack(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	all := append(shelf(100), tableAt(newTable))
	env.run(t, "p", all, nil)
	wordsOnEverything(t, db)
	before := aboutAssets(t, db)

	left, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	assert.Len(t, left.StaleEntitiesRemoved, 100)
	for _, a := range all[:100] {
		require.Nil(t, env.find(t, *a.MRN))
	}
	require.Len(t, left.Warnings, 1)
	assert.Contains(t, left.Warnings[0], "100")
	assert.NotContains(t, left.Warnings[0], "mrn://", "it names none of them")
	for table, rows := range aboutAssets(t, db) {
		if len(before[table]) >= 100 {
			assert.LessOrEqual(t, len(rows), 2, "%s still holds what people wrote", table)
		}
	}

	back, _ := env.run(t, "p", all, nil)
	assert.Empty(t, back.Warnings)
	requireSameWords(t, before, aboutAssets(t, db))
	assert.Empty(t, stringsOf(t, db, `SELECT table_name FROM removed_rows`), "nothing stays behind")
}
