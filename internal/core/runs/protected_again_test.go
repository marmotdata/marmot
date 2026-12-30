package runs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/plugin"
)

const eventTable = "mrn://asset/table/bigquery/wh.raw.old"

func columnsAt(m string) CreateAssetInput {
	in := tableAt(m)
	in.Schema = map[string]any{"public": `[{"name":"total","type":"int"},{"name":"note","type":"text"}]`}
	return in
}

// mention has an OpenLineage event read the table eventTable names.
func (e *attachEnv) mention(t *testing.T) {
	t.Helper()
	require.NoError(t, e.lineage.ProcessOpenLineageEvent(t.Context(), &lineage.RunEvent{
		EventType: "COMPLETE", EventTime: time.Now(), Producer: "https://example.com/producer",
		Run: lineage.Run{RunID: "3f5e83fa-3480-44ff-99c5-ff943904e5e8"}, Job: lineage.Job{Namespace: "shop", Name: "load"},
		Inputs: []lineage.Dataset{{Namespace: "bigquery", Name: "wh.raw.old"}},
	}, "openlineage"))
}

// Each way an item gets the MRN it had, by somebody who may not have its words. Whatever kept it from a model does so at once.
func TestWhatProtectedAnItemDoesSoHoweverItComesBack(t *testing.T) {
	t.Parallel()
	const secret = "00000000-0000-0000-0000-00000000000a"
	kinds := map[string]struct{ write, column string }{
		"a tag":                       {`INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:user:u1', 'manual', '{"tags": ["confidential"]}')`, ""},
		"a term":                      {`INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '` + secret + `', 'user')`, ""},
		"a term of a service account": {`INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '` + secret + `', 'service_account')`, ""},
		"a description":               {`UPDATE assets SET user_description = 'Confidential, zebra' WHERE id = $1`, ""},
		"a mark on a column":          {`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, 'public', 'note', true)`, "note"},
		"a note on a column":          {`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, description) VALUES ($1, 'public', 'note', 'Holds the passport number, zebra')`, "note"},
	}
	all := []CreateAssetInput{columnsAt(eventTable), columnsAt(newTable)}
	roads := map[string]func(t *testing.T, e *attachEnv) string{
		"another pipeline": func(t *testing.T, e *attachEnv) string {
			e.run(t, "q", all[:1], nil)
			return eventTable
		},
		"a pipeline that says it was this one": func(t *testing.T, e *attachEnv) string {
			says := columnsAt("mrn://asset/table/postgresql/wh.raw.77")
			says.PreviousMRNs = []string{eventTable}
			e.run(t, "q", []CreateAssetInput{says}, nil)
			return *says.MRN
		},
		"an event": func(t *testing.T, e *attachEnv) string {
			e.mention(t)
			return eventTable
		},
		"another asset that is renamed": func(t *testing.T, e *attachEnv) string {
			require.NoError(t, e.assets.MoveMRN(t.Context(), e.find(t, newTable).ID, eventTable, "renamed"))
			return eventTable
		},
		"a person": func(t *testing.T, e *attachEnv) string {
			name, m := "old", eventTable
			_, err := e.assets.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &m, Type: "Table", Providers: []string{"BigQuery"}, CreatedBy: "ana"})
			require.NoError(t, err)
			return eventTable
		},
	}
	for kind, k := range kinds {
		for road, comes := range roads {
			t.Run(kind+", "+road, func(t *testing.T) {
				t.Parallel()
				env, db := newWrittenEnv(t)
				_, err := db.Exec(t.Context(), `INSERT INTO glossary_terms (id, name, definition) VALUES ('`+secret+`', 'Personal data', 'About people')`)
				require.NoError(t, err)
				env.run(t, "p", all, nil)
				id := env.find(t, eventTable).ID
				_, err = db.Exec(t.Context(), k.write, id)
				require.NoError(t, err)
				env.run(t, "p", all[1:], nil)
				require.Nil(t, env.find(t, eventTable))

				at := comes(t, env)
				held := func(when string) {
					found := env.find(t, at)
					require.NotNil(t, found)
					terms, err := env.assets.GetTerms(t.Context(), found.ID)
					require.NoError(t, err)
					marks, err := assetdetail.NewStore(db).ListFieldAnnotations(t.Context(), found.ID)
					require.NoError(t, err)
					a := sensitivity.Describe(found, terms, marks)
					if k.column == "" {
						assert.True(t, a.TextHeld(), when)
					}
					assert.True(t, a.ColumnMarked("note"), when)
				}
				held("at once")
				assert.Subset(t, []string{"removed_rows"}, markersIn(t, db, "zebra"), "the words wait")
				if road == "another pipeline" {
					env.run(t, "q", all[:1], nil)
					held("with its next run")
					env.run(t, "p", all, nil)
					held("when its own pipeline sends it")
					assert.Empty(t, wordsAway(t, db))
				}
			})
		}
	}
}

func TestAMarkMadeWhileAnotherPipelineHadTheItemIsThereForTheFirst(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	all := []CreateAssetInput{columnsAt(oldTable), columnsAt(newTable)}
	env.run(t, "p", all, nil)
	id := env.find(t, oldTable).ID
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'about old' WHERE id = $1`, id)
	require.NoError(t, err)
	env.run(t, "p", all[1:], nil)
	env.run(t, "q", all, nil)
	other := env.find(t, oldTable).ID
	require.NotEqual(t, id, other)
	_, err = db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, 'public', 'note', true)`, other)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `UPDATE assets SET user_description = 'Confidential, zebra' WHERE id = $1`, other)
	require.NoError(t, err)
	env.run(t, "q", all[1:], nil)
	env.run(t, "p", all, nil)
	now := env.find(t, oldTable)
	assert.Equal(t, id, now.ID)
	assert.Equal(t, "about old", *now.UserDescription)
	assert.Contains(t, now.Tags, "sensitive")
	assert.Equal(t, []string{"note"}, stringsOf(t, db, `SELECT field_path FROM asset_field_annotations WHERE pii AND asset_id = '`+id+`'`))
}

func TestANewItemUnderTheFormerNameOfOneThatWentGetsItsMarksAlone(t *testing.T) {
	t.Parallel()
	env, db, id := writtenOn(t)
	secret := "mrn://asset/table/postgresql/wh.raw.secret"
	require.NoError(t, env.assets.MoveMRN(t.Context(), id, secret, "renamed"))
	env.run(t, "p", []CreateAssetInput{tableAt(secret), tableAt(newTable)}, nil)
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.Nil(t, env.find(t, secret))
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	env.marksOn(t, db, oldTable)
	assert.NotEqual(t, id, env.find(t, oldTable).ID)
}

// One opens a table's rows and the other hides a line about it, and both are what a person said.
const turnedOff = `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES
	($1, '', 'refused', '{"name": "old", "signs": ["email"], "by": "Ana"}', 'not about people'), ($1, 'total', 'refused', '{"by": "Ana", "types": [["int"]]}', 'line-1'), ($1, 'total', 'empty', '{}', 'p')`

func TestWhatPeopleTurnedOffComesBackWithItsOwnPipelineAlone(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	all := []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}
	env.run(t, "p", all, nil)
	id := env.find(t, oldTable).ID
	_, err := db.Exec(t.Context(), turnedOff, id)
	require.NoError(t, err)
	said := `SELECT to_jsonb(f)::text FROM asset_facts f WHERE kind = 'refused' ORDER BY source`
	before := stringsOf(t, db, said)
	gone := env.goes(t)
	assert.Len(t, gone.Warnings, 1)
	assert.Equal(t, []string{"asset_facts", "asset_facts"}, wordsAway(t, db))
	for name, comes := range map[string]func(){
		"another pipeline": func() { env.run(t, "q", all[:1], nil) },
		"a rename": func() {
			env.run(t, "q", all[1:], nil)
			env.run(t, "r", []CreateAssetInput{tableAt("mrn://asset/table/postgresql/wh.raw.77")}, nil)
			require.NoError(t, env.assets.MoveMRN(t.Context(), env.find(t, "mrn://asset/table/postgresql/wh.raw.77").ID, oldTable, "renamed"))
		},
	} {
		comes()
		require.NotNil(t, env.find(t, oldTable), name)
		assert.Empty(t, stringsOf(t, db, said), name)
		require.NoError(t, env.assets.Delete(t.Context(), env.find(t, oldTable).ID))
	}
	env.run(t, "p", all, nil)
	assert.Equal(t, id, env.find(t, oldTable).ID)
	assert.Equal(t, before, stringsOf(t, db, said))
	assert.Empty(t, stringsOf(t, db, `SELECT kind FROM asset_facts WHERE kind = 'empty'`), "what was measured is measured again")
}

func TestARenamedPipelineIsTheSameSourceAndNobodyCanPassForIt(t *testing.T) {
	t.Parallel()
	forged := map[string]struct{ owner, name, source string }{
		"a run named after its key":            {"user:u9", "p/postgresql#schedule:" + gonePipeline, "csv"},
		"a run without an owner, named so":     {"", "p/postgresql#schedule:" + gonePipeline, "csv"},
		"a zone that looks like its owner":     {"user:u9/postgresql#schedule:" + gonePipeline, "p", "postgresql"},
		"a schedule of another plugin":         {"schedule:" + gonePipeline, "p", "csv"},
		"another schedule under another name":  {"schedule:" + keptPipeline, "other", "postgresql"},
		"a person's run under its name":        {"user:u9", "p", "postgresql"},
		"an owner that ends as the schedule's": {"user:schedule:" + gonePipeline, "p", "postgresql"},
	}
	for name, c := range forged {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.sends(t, "schedule:"+gonePipeline, "p", tableAt(warehouseOrders))
			wordsOnEverything(t, db)
			env.sendsNothingOf(t, "schedule:"+gonePipeline, "p")
			require.Nil(t, env.find(t, warehouseOrders))
			sent := func(owner, name, source string) {
				run, err := env.service.StartRunAs(t.Context(), name, source, "tester", owner, plugin.RawPluginConfig{})
				require.NoError(t, err)
				_, err = env.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{tableAt(warehouseOrders)}, nil, nil, nil, nil, name, source)
				require.NoError(t, err)
				require.NoError(t, env.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
			}
			sent(c.owner, c.name, c.source)
			env.marksOn(t, db, warehouseOrders)
			sent("schedule:"+gonePipeline, "renamed", "postgresql")
			assert.Equal(t, "about orders", *env.find(t, warehouseOrders).UserDescription)
			assert.Empty(t, wordsAway(t, db))
		})
	}
	env, _ := newWrittenEnv(t)
	_, err := env.service.StartRunAs(t.Context(), "p", "postgresql#schedule:"+gonePipeline, "tester", "user:u9", plugin.RawPluginConfig{})
	require.ErrorIs(t, err, ErrInvalidInput)
}

func TestAnEventDoesNotBringBackWhatAnAdministratorLetRunsHave(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	all := []CreateAssetInput{tableAt(eventTable), tableAt(newTable)}
	env.run(t, "p", all, nil)
	id := env.find(t, eventTable).ID
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'about old' WHERE id = $1`, id)
	require.NoError(t, err)
	env.run(t, "p", all[1:], nil)
	_, err = asset.NewPostgresRepository(db, recorderStub{}).Free(t.Context(), []string{id})
	require.NoError(t, err)
	env.mention(t)
	require.Empty(t, env.find(t, eventTable).UserDescription)
	env.run(t, "q", all[:1], nil)
	assert.Equal(t, "about old", *env.find(t, eventTable).UserDescription)
}

func TestADocumentSentAgainWhileTheItemWasAwayStandsAboveTheOldOne(t *testing.T) {
	t.Parallel()
	env, db, _ := writtenOn(t)
	old := stringsOf(t, db, `SELECT content FROM documentation WHERE mrn = '`+oldTable+`' AND source = 'handbook'`)
	require.Len(t, old, 1)
	env.goes(t)
	env.run(t, "q", []CreateAssetInput{tableAt(oldTable)}, nil)
	_, err := db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content) VALUES ($1, 'handbook', 'Second edition')`, oldTable)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	assert.Equal(t, []string{"Second edition\n\n" + old[0]}, stringsOf(t, db, `SELECT content FROM documentation WHERE mrn = '`+oldTable+`' AND source = 'handbook'`))
	assert.Empty(t, wordsAway(t, db))
}
