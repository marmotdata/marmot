package runs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/webaddresses"
	"github.com/marmotdata/marmot/internal/plugin"
)

// writtenOn is one table that a pipeline sent and that people wrote everything on, beside another.
func writtenOn(t *testing.T) (*attachEnv, *pgxpool.Pool, string) {
	t.Helper()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	wordsOnEverything(t, db)
	return env, db, env.find(t, oldTable).ID
}

func (e *attachEnv) goes(t *testing.T) *ProcessAssetsResponse {
	t.Helper()
	r, _ := e.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.Nil(t, e.find(t, oldTable))
	return r
}

func wordsAway(t *testing.T, db *pgxpool.Pool) []string {
	t.Helper()
	return stringsOf(t, db, `SELECT table_name FROM removed_rows WHERE table_name NOT IN ('removed_assets', 'writer', 'give_back') ORDER BY 1`)
}

// Each thing somebody can write is tried alone, as what is overlooked stays in sight or is lost.
func TestEachKindOfWritingAloneIsPutAwayAndComesBack(t *testing.T) {
	t.Parallel()
	kinds := map[string]string{
		"a document sent through the API": `INSERT INTO documentation (mrn, source, content) SELECT mrn, 'handbook', 'Refunds are left out' FROM assets WHERE id = $1`,
		"a tag":                           `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:user:00000000-0000-0000-0000-000000000001', 'manual', '{"tags": ["month-end"]}')`,
		"a tag of a service account":      `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:service_account:00000000-0000-0000-0000-000000000003', 'manual', '{"tags": ["month-end"]}')`,
		"personal data in a column":       `INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'total', true)`,
		"a term of a service account":     `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-000000000002', 'service_account')`,
		"a line turned off":               `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, 'total', 'refused', '{"by": "Ana"}', 'line-1')`,
		"that it is not about people":     `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, '', 'refused', '{"name": "old", "by": "Ana"}', 'not about people')`,
		"a certified column":              `INSERT INTO asset_field_annotations (asset_id, field_path, certified) VALUES ($1, 'total', true)`,
	}
	for name, write := range peoplesWords {
		kinds[name] = write
	}
	for name, write := range kinds {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			_, err = db.Exec(t.Context(), write, env.find(t, oldTable).ID)
			require.NoError(t, err)
			before := aboutAssets(t, db)

			gone := env.goes(t)
			assert.Equal(t, []string{oldTable}, gone.StaleEntitiesRemoved)
			assert.Len(t, gone.Warnings, 1)
			assert.Len(t, wordsAway(t, db), 1)
			after := aboutAssets(t, db)
			for table, rows := range after {
				assert.NotContains(t, strings.Join(rows, "\n"), "Refunds are left out", table)
				assert.NotContains(t, strings.Join(rows, "\n"), oldTable, table)
			}
			again, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			assert.Empty(t, again.Warnings, "it is said once")

			back, _ := env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			assert.Empty(t, back.Warnings)
			now := aboutAssets(t, db)
			if strings.Contains(name, "tag") {
				// The run's next word on the asset has it put on the asset itself, which these writes did not do.
				delete(before, "assets")
				assert.Contains(t, env.find(t, oldTable).Tags, "month-end")
			}
			requireSameWords(t, before, now)
		})
	}
}

func TestWhatADeletedAuthorWroteComesBackWithoutTheirName(t *testing.T) {
	t.Parallel()
	env, db, id := writtenOn(t)
	env.goes(t)
	_, err := db.Exec(t.Context(), `DELETE FROM users WHERE username = 'ana'`)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.Equal(t, []string{"How it is made, By hand"}, stringsOf(t, db, `SELECT title || ', ' || content FROM doc_pages WHERE entity_id = '`+oldTable+`' AND created_by IS NULL`))
	assert.Equal(t, []string{id}, stringsOf(t, db, `SELECT asset_id FROM asset_terms WHERE asset_id = '`+id+`' AND created_by IS NULL`))
	assert.Empty(t, stringsOf(t, db, `SELECT asset_id FROM asset_owners WHERE asset_id = '`+id+`'`))
	assert.Empty(t, wordsAway(t, db))
}

func TestWhatIsBeingSavedWhileTheItemGoesIsNotLost(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ save, read string }{
		"a page":        {`UPDATE doc_pages SET content = 'By two hands' WHERE entity_id = '` + oldTable + `'`, `SELECT content FROM doc_pages WHERE entity_id = '` + oldTable + `'`},
		"a document":    {`UPDATE documentation SET content = 'By two hands' WHERE mrn = '` + oldTable + `'`, `SELECT content FROM documentation WHERE mrn = '` + oldTable + `'`},
		"a description": {`UPDATE assets SET user_description = 'By two hands' WHERE mrn = '` + oldTable + `'`, `SELECT user_description FROM assets WHERE mrn = '` + oldTable + `'`},
	} {
		t.Run(name, func(t *testing.T) {
			env, db, _ := writtenOn(t)
			tx, err := db.Begin(t.Context())
			require.NoError(t, err)
			_, err = tx.Exec(t.Context(), c.save)
			require.NoError(t, err)
			done := make(chan struct{})
			go func() {
				defer close(done)
				run, err := env.service.StartRun(context.WithoutCancel(t.Context()), "p", "postgresql", "tester", plugin.RawPluginConfig{})
				if assert.NoError(t, err) {
					_, err = env.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{tableAt(newTable)}, nil, nil, nil, nil, "p", "postgresql")
					assert.NoError(t, err)
					assert.NoError(t, env.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
				}
			}()
			require.Eventually(t, func() bool {
				return len(stringsOf(t, db, `SELECT 'waits' FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`)) > 0
			}, 10*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit(t.Context()))
			<-done
			require.Nil(t, env.find(t, oldTable))
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			assert.Equal(t, []string{"By two hands"}, stringsOf(t, db, c.read))
		})
	}
}

// markersIn searches every column of every table, and says in which tables the marker is.
func markersIn(t *testing.T, db *pgxpool.Pool, marker string) []string {
	t.Helper()
	var out []string
	for _, table := range stringsOf(t, db, `SELECT c.oid::regclass::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'm') AND n.nspname = 'public' ORDER BY 1`) {
		var has bool
		require.NoError(t, db.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM `+table+` t WHERE to_jsonb(t)::text ILIKE '%' || $1 || '%')`, marker).Scan(&has))
		if has {
			out = append(out, table)
		}
	}
	return out
}

func TestNothingTellsOfAnItemWhileItIsAway(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, writtenFixture)
	require.NoError(t, err)
	about := "zebrasource"
	secret := tableAt("mrn://asset/table/postgresql/wh.raw.zebraname")
	secret.Description = &about
	env.run(t, "p", []CreateAssetInput{secret, tableAt(newTable)}, []LineageInput{{Source: *secret.MRN, Target: newTable, Type: "DEPENDS_ON"}})
	id := env.find(t, *secret.MRN).ID
	for _, q := range []string{
		`UPDATE assets SET user_description = 'zebrawords' WHERE id = $1`,
		`INSERT INTO doc_pages (entity_type, entity_id, title, content) SELECT 'asset', mrn, 'zebrawords', 'zebrawords' FROM assets WHERE id = $1`,
		`INSERT INTO documentation (mrn, source, content) SELECT mrn, 'handbook', 'zebrawords' FROM assets WHERE id = $1`,
		`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ($1, 'total', 'zebrawords')`,
		`INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'fact', 'Refunds', 'mrn://asset/fact/marmot/fact', 'Fact', '{Marmot}', '{}', 'test' WHERE $1 <> ''`,
		`INSERT INTO knowledge_entries (asset_id, kind, status, review_reason) SELECT 'fact', 'fact', 'active', 'zebraname has changed' WHERE $1 <> ''`,
		`INSERT INTO knowledge_links (entry_id, relation, target_id, kind) VALUES ('fact', 'about', $1, 'fact')`,
	} {
		_, err := db.Exec(ctx, q, id)
		require.NoError(t, err, q)
	}
	env.goesWithout(t, secret)
	// What waits to be read again names it until the next minute's reading
	addresses, err := webaddresses.NewReader(db, []byte("a secret of the server"))
	require.NoError(t, err)
	require.NoError(t, addresses.Run(ctx))
	assert.Subset(t, []string{"removed_assets", "removed_rows"}, markersIn(t, db, "zebrawords"))
	assert.Subset(t, []string{"removed_assets", "removed_rows"}, markersIn(t, db, "zebrasource"))
	// What a run did names it to those who run pipelines alone, which HideRemoved sees to. Lineage events are a log of what was sent, left out on purpose.
	assert.Subset(t, []string{"removed_assets", "removed_rows", "run_entities", "run_checkpoints", "lineage_events"}, markersIn(t, db, "zebraname"))
	assert.Regexp(t, `^Something this is about was removed on \d+ \w+ \d+\.$`, stringsOf(t, db, `SELECT review_reason FROM knowledge_entries WHERE asset_id = 'fact'`)[0])

	env.run(t, "p", []CreateAssetInput{secret, tableAt(newTable)}, nil)
	assert.Equal(t, []string{""}, stringsOf(t, db, `SELECT review_reason FROM knowledge_entries WHERE asset_id = 'fact'`), "it is there again")
}

func (e *attachEnv) goesWithout(t *testing.T, one CreateAssetInput) {
	t.Helper()
	e.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.Nil(t, e.find(t, *one.MRN))
}

func TestARunShowsNoNameOfWhatIsAway(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	docs := []DocumentationInput{{AssetMRN: oldTable, Content: "from the source", Type: "readme"}}
	run, err := env.service.StartRun(t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = env.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, []LineageInput{{Source: oldTable, Target: newTable, Type: "DEPENDS_ON"}}, docs, nil, nil, "p", "postgresql")
	require.NoError(t, err)
	require.NoError(t, env.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	_, later := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	for _, id := range []string{run.ID, later} {
		all, total, err := env.service.ListRunEntities(t.Context(), id, "", "", 100, 0)
		require.NoError(t, err)
		require.Len(t, all, total)
		seen := fmt.Sprintf("%+v", valuesOf(all))
		assert.Contains(t, seen, oldTable, "whoever runs pipelines sees it")
		require.NoError(t, env.service.HideRemoved(t.Context(), all))
		assert.Len(t, all, total)
		seen = fmt.Sprintf("%+v", valuesOf(all))
		assert.NotContains(t, seen, "old")
		assert.Contains(t, seen, newTable)
	}
}

func valuesOf(all []*RunEntity) []RunEntity {
	out := make([]RunEntity, len(all))
	for i, e := range all {
		out[i] = *e
	}
	return out
}

// marksOn is what of people's words another source gets.
func (e *attachEnv) marksOn(t *testing.T, db *pgxpool.Pool, m string) {
	t.Helper()
	a := e.find(t, m)
	require.NotNil(t, a)
	assert.Contains(t, a.Tags, "month-end")
	assert.Len(t, stringsOf(t, db, `SELECT asset_id FROM asset_terms WHERE asset_id = '`+a.ID+`'`), 1)
	assert.Equal(t, []string{"true"}, stringsOf(t, db, `SELECT pii::text FROM asset_field_annotations WHERE asset_id = '`+a.ID+`' AND description IS NULL`))
	assert.Len(t, stringsOf(t, db, `SELECT asset_id FROM asset_field_terms WHERE asset_id = '`+a.ID+`'`), 1)
	assert.Empty(t, a.UserDescription)
	for _, q := range []string{
		`SELECT title FROM doc_pages WHERE entity_id = '` + m + `'`, `SELECT content FROM documentation WHERE mrn = '` + m + `'`,
		`SELECT asset_id FROM asset_owners WHERE asset_id = '` + a.ID + `'`, `SELECT entry_id FROM knowledge_links WHERE target_id = '` + a.ID + `'`,
	} {
		assert.Empty(t, stringsOf(t, db, q), q)
	}
}

func TestAnotherPipelineGetsTheMarksAndTheSourceItselfTheRest(t *testing.T) {
	t.Parallel()
	env, db, id := writtenOn(t)
	before := aboutAssets(t, db)
	env.goes(t)
	other, _ := env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil)
	env.marksOn(t, db, oldTable)
	require.Len(t, other.Warnings, 1)
	assert.Contains(t, other.Warnings[0], "put away")
	assert.NotContains(t, other.Warnings[0], oldTable)
	again, _ := env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil)
	assert.Empty(t, again.Warnings, "it is said once")
	env.marksOn(t, db, oldTable)
	assert.NotEqual(t, id, env.find(t, oldTable).ID, "links to the one that went do not lead here")

	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	now := env.find(t, oldTable)
	assert.Equal(t, "about old", *now.UserDescription)
	assert.Empty(t, wordsAway(t, db))
	after := aboutAssets(t, db)
	for _, table := range []string{"doc_pages", "documentation", "asset_terms", "asset_owners", "knowledge_links", "asset_field_annotations", "asset_field_terms"} {
		assert.Len(t, after[table], len(before[table]), table)
	}
}

func TestAnAdministratorLetsAnotherPipelineHaveTheRest(t *testing.T) {
	t.Parallel()
	env, db, id := writtenOn(t)
	env.goes(t)
	repo := asset.NewPostgresRepository(db, recorderStub{})
	freed, err := repo.Free(t.Context(), []string{id, "unheard of"})
	require.NoError(t, err)
	assert.Equal(t, 1, freed)
	env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil)
	assert.Equal(t, id, env.find(t, oldTable).ID)
	assert.Equal(t, "about old", *env.find(t, oldTable).UserDescription)
	assert.Empty(t, wordsAway(t, db))
}

func TestNobodyElseBringsBackWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	t.Run("an open item whose title is the closed one's name", func(t *testing.T) {
		env, db, _ := writtenOn(t)
		env.goes(t)
		titled := tableAt("mrn://asset/table/postgresql/wh.raw.77")
		titled.Name = "wh.raw.old"
		env.run(t, "p", []CreateAssetInput{titled, tableAt(newTable)}, nil)
		assert.Empty(t, env.find(t, *titled.MRN).UserDescription)
		assert.Empty(t, env.find(t, *titled.MRN).Tags)
		assert.NotEmpty(t, wordsAway(t, db))
	})
	t.Run("a run that says the item was this one before", func(t *testing.T) {
		env, db, _ := writtenOn(t)
		env.goes(t)
		says := tableAt("mrn://asset/table/postgresql/wh.raw.77")
		says.PreviousMRNs = []string{oldTable}
		env.run(t, "q", []CreateAssetInput{says}, nil)
		env.marksOn(t, db, *says.MRN)
	})
	t.Run("a person's own run of a pipeline of the same name", func(t *testing.T) {
		env, db := newWrittenEnv(t)
		_, err := db.Exec(t.Context(), writtenFixture)
		require.NoError(t, err)
		env.sends(t, "schedule:"+gonePipeline, "p", tableAt(warehouseOrders))
		wordsOnEverything(t, db)
		env.sendsNothingOf(t, "schedule:"+gonePipeline, "p")
		require.Nil(t, env.find(t, warehouseOrders))
		env.sends(t, "user:00000000-0000-0000-0000-000000000009", "p", tableAt(warehouseOrders))
		env.marksOn(t, db, warehouseOrders)
	})
	t.Run("a run of another pipeline's name", func(t *testing.T) {
		env, _, _ := writtenOn(t)
		run, err := env.service.StartRun(t.Context(), "q", "postgresql", "tester", plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = env.service.ProcessEntities(t.Context(), run.RunID, []CreateAssetInput{tableAt(oldTable)}, nil, nil, nil, nil, "p", "postgresql")
		require.ErrorIs(t, err, ErrInvalidInput)
	})
}

func (e *attachEnv) sendsNothingOf(t *testing.T, owner, name string) {
	t.Helper()
	require.NoError(t, e.send(t.Context(), owner, name, tableAt(newTable)))
}

// A pipeline that is set up again gets another ID.
func TestAScheduledPipelineOfTheSameNameAndPluginIsTheSameSource(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	env.sends(t, "schedule:"+gonePipeline, "p", tableAt(warehouseOrders))
	wordsOnEverything(t, db)
	id := env.find(t, warehouseOrders).ID
	env.sendsNothingOf(t, "schedule:"+gonePipeline, "p")
	require.Nil(t, env.find(t, warehouseOrders))
	env.sends(t, "schedule:"+keptPipeline, "p", tableAt(warehouseOrders))
	assert.Equal(t, id, env.find(t, warehouseOrders).ID)
	assert.Empty(t, wordsAway(t, db))
}

func TestDeletingAPipelinePutsAwayWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	env, db, id := writtenOn(t)
	plain := tableAt("mrn://asset/table/postgresql/wh.raw.plain")
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable), plain}, nil)
	r, err := env.service.DestroyPipeline(t.Context(), "p")
	require.NoError(t, err)
	assert.Equal(t, 3, r.AssetsDeleted)
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], "2 items")
	for _, m := range []string{oldTable, newTable, *plain.MRN} {
		assert.Nil(t, env.find(t, m))
	}
	assert.NotContains(t, stringsOf(t, db, `SELECT mrn FROM removed_assets`), *plain.MRN, "nothing is kept of what nobody wrote on")
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.Equal(t, id, env.find(t, oldTable).ID)
	assert.Equal(t, "about old", *env.find(t, oldTable).UserDescription)
}

// In the run that no longer sends a closed item, an open one whose title is its ID took it over with its words.
func TestAnItemTitledAsAnothersIDDoesNotTakeItOver(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	board := func(id, title string) CreateAssetInput {
		m := "mrn://asset/board/monday/" + id
		return CreateAssetInput{Name: title, MRN: &m, Type: "Board", Providers: []string{"Monday"}}
	}
	closed, open := board("2003", "Layoffs"), board("2004", "2003")
	env.run(t, "p", []CreateAssetInput{closed, tableAt(newTable)}, nil)
	wordsOnEverything(t, db)
	env.run(t, "p", []CreateAssetInput{open, tableAt(newTable)}, nil)
	assert.Nil(t, env.find(t, *closed.MRN))
	now := env.find(t, *open.MRN)
	require.NotNil(t, now)
	assert.Empty(t, now.UserDescription)
	assert.Empty(t, now.Tags)
}

func TestMarksAreBackAtOnceOrTheItemIsNotThere(t *testing.T) {
	t.Parallel()
	refuse := func(table string) string {
		return `CREATE FUNCTION refuses() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$;
			CREATE TRIGGER refuses BEFORE INSERT ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION refuses()`
	}
	for _, pipeline := range []string{"p", "q"} {
		for name, c := range map[string]struct{ breaks, mends string }{
			"terms cannot be written":            {refuse("asset_terms"), `DROP FUNCTION refuses CASCADE`},
			"column marks cannot be written":     {refuse("asset_field_annotations"), `DROP FUNCTION refuses CASCADE`},
			"tags cannot be written":             {refuse("asset_contributions"), `DROP FUNCTION refuses CASCADE`},
			"what is put away cannot be read":    {`ALTER TABLE removed_rows RENAME TO elsewhere`, `ALTER TABLE elsewhere RENAME TO removed_rows`},
			"the older record cannot be written": {`ALTER TABLE removed_assets RENAME TO elsewhere`, `ALTER TABLE elsewhere RENAME TO removed_assets`},
		} {
			t.Run(pipeline+", "+name, func(t *testing.T) {
				env, db, _ := writtenOn(t)
				env.goes(t)
				_, err := db.Exec(t.Context(), c.breaks)
				require.NoError(t, err)
				env.run(t, pipeline, []CreateAssetInput{tableAt(oldTable)}, nil)
				if a := env.find(t, oldTable); a != nil {
					assert.Contains(t, a.Tags, "month-end")
					assert.Len(t, stringsOf(t, db, `SELECT 'x' FROM asset_terms WHERE asset_id = '`+a.ID+`'`), 1)
					assert.Len(t, stringsOf(t, db, `SELECT 'x' FROM asset_field_annotations WHERE pii AND asset_id = '`+a.ID+`'`), 1)
				}
				_, err = db.Exec(t.Context(), c.mends)
				require.NoError(t, err)
				env.run(t, pipeline, []CreateAssetInput{tableAt(oldTable)}, nil)
				if pipeline == "q" {
					env.marksOn(t, db, oldTable)
					return
				}
				assert.Equal(t, "about old", *env.find(t, oldTable).UserDescription)
				assert.Contains(t, env.find(t, oldTable).Tags, "month-end")
				assert.Empty(t, stringsOf(t, db, `SELECT table_name FROM removed_rows WHERE kept->>'mrn' = '`+oldTable+`'`))
			})
		}
	}
}

func TestTheRecordOfWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	all := []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}
	t.Run("has no clock", func(t *testing.T) {
		env, db, _ := writtenOn(t)
		env.goes(t)
		_, err := db.Exec(t.Context(), `UPDATE removed_rows SET removed_at = NOW() - INTERVAL '3 years'; UPDATE removed_assets SET removed_at = NOW() - INTERVAL '3 years'`)
		require.NoError(t, err)
		require.NoError(t, NewSchedulePostgresRepository(db).ForgetRemovedAssets(t.Context()))
		assert.Len(t, stringsOf(t, db, `SELECT asset_id FROM removed_assets`), 1)
		env.run(t, "p", all, nil)
		assert.Equal(t, "about old", *env.find(t, oldTable).UserDescription)
	})
	t.Run("outlives the release before, which clears the older record", func(t *testing.T) {
		env, db, id := writtenOn(t)
		env.goes(t)
		_, err := db.Exec(t.Context(), `DELETE FROM removed_assets`)
		require.NoError(t, err)
		env.run(t, "p", all, nil)
		assert.Equal(t, id, env.find(t, oldTable).ID)
		assert.Empty(t, stringsOf(t, db, `SELECT table_name FROM removed_rows`))
		assert.Empty(t, stringsOf(t, db, `SELECT asset_id FROM removed_assets`))
	})
	t.Run("goes with an asset a person deletes", func(t *testing.T) {
		env, db, id := writtenOn(t)
		env.goes(t)
		env.run(t, "p", all, nil)
		require.NoError(t, env.assets.Delete(t.Context(), id))
		assert.Empty(t, stringsOf(t, db, `SELECT table_name FROM removed_rows WHERE asset_id = '`+id+`'`))
		env.run(t, "p", all, nil)
		assert.Empty(t, env.find(t, oldTable).UserDescription)
	})
	t.Run("stays when an asset is made and deleted under the MRN", func(t *testing.T) {
		env, db, _ := writtenOn(t)
		env.goes(t)
		away := wordsAway(t, db)
		made := oldTable
		name := "old"
		a, err := env.assets.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &made, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "ana"})
		require.NoError(t, err)
		require.NoError(t, env.assets.Delete(t.Context(), a.ID))
		assert.Equal(t, away, wordsAway(t, db))
		env.run(t, "p", all, nil)
		assert.Equal(t, "about old", *env.find(t, oldTable).UserDescription)
	})
	t.Run("is forgotten for good", func(t *testing.T) {
		env, db, id := writtenOn(t)
		env.goes(t)
		repo := asset.NewPostgresRepository(db, recorderStub{})
		require.NoError(t, repo.ForgetPutAway(t.Context(), id))
		require.ErrorIs(t, repo.ForgetPutAway(t.Context(), id), asset.ErrNotPutAway)
		for _, table := range []string{"removed_rows", "removed_assets", "removed_lineage"} {
			assert.Empty(t, stringsOf(t, db, `SELECT to_jsonb(t)::text FROM `+table+` t WHERE to_jsonb(t)::text LIKE '%`+id+`%'`), table)
		}
		env.run(t, "p", all, nil)
		assert.Empty(t, env.find(t, oldTable).UserDescription)
	})
	t.Run("puts nothing older over newer", func(t *testing.T) {
		env, db, id := writtenOn(t)
		env.goes(t)
		env.run(t, "p", all, nil)
		_, err := db.Exec(t.Context(), `UPDATE doc_pages SET content = 'newer' WHERE entity_id = $1`, oldTable)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `UPDATE assets SET user_description = 'newer' WHERE id = $1`, id)
		require.NoError(t, err)
		env.goes(t)
		env.run(t, "p", all, nil)
		assert.Equal(t, "newer", *env.find(t, oldTable).UserDescription)
		assert.Equal(t, []string{"newer"}, stringsOf(t, db, `SELECT content FROM doc_pages WHERE entity_id = '`+oldTable+`'`))
	})
}

func TestWhatIsPutAwayGoesToAnotherAsset(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
	id := env.find(t, oldTable).ID
	wordsOnEverything(t, db)
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	to := env.find(t, newTable).ID
	require.ErrorIs(t, env.assets.GiveTo(t.Context(), "unheard of", to), asset.ErrNotPutAway)
	require.ErrorIs(t, env.assets.GiveTo(t.Context(), id, "unheard of"), asset.ErrAssetNotFound)
	require.NoError(t, env.assets.GiveTo(t.Context(), id, to))
	now := env.find(t, newTable)
	assert.Equal(t, "about old", *now.UserDescription)
	assert.Contains(t, now.Tags, "month-end")
	assert.Equal(t, []string{newTable}, stringsOf(t, db, `SELECT entity_id FROM doc_pages`))
	assert.Equal(t, []string{to}, stringsOf(t, db, `SELECT target_id FROM knowledge_links`))
	assert.Equal(t, []string{to}, stringsOf(t, db, `SELECT entity_id FROM mrn_aliases WHERE alias = '`+oldTable+`'`), "it is known by the old MRN too, as after a merge")
	assert.Empty(t, wordsAway(t, db))
}
