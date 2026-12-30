package runs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newWrittenEnv(t *testing.T) (*attachEnv, *pgxpool.Pool) {
	t.Helper()
	db := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(db, recorderStub{}, asset.WithProtects(asset.Protects{Label: sensitivity.Protects, ColumnNote: sensitivity.NoteProtects})))
	edges := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	return &attachEnv{service: NewService(NewPostgresRepository(db), assets, edges, nil, nil, recorderStub{}), assets: assets, lineage: edges}, db
}

const oldTable, newTable = "mrn://asset/table/postgresql/wh.raw.old", "mrn://asset/table/postgresql/wh.raw.new"

func tableAt(mrn string) CreateAssetInput {
	about := "from the source"
	return CreateAssetInput{Name: mrn[strings.LastIndex(mrn, ".")+1:], MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &about, Metadata: map[string]any{"rows": "7"}}
}

const writtenFixture = `
	INSERT INTO users (id, username, name) VALUES ('00000000-0000-0000-0000-000000000001', 'ana', 'Ana');
	INSERT INTO glossary_terms (id, name, definition) VALUES ('00000000-0000-0000-0000-000000000002', 'Order', 'An order');
	INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) VALUES ('note', 'Note', 'mrn://asset/note/marmot/note', 'Note', '{Marmot}', '{}', 'test');
	INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('note', 'note', 'active');`

// peoplesWords each say something of $1, an asset's id.
var peoplesWords = map[string]string{
	"a description": `UPDATE assets SET user_description = 'Refunds are left out' WHERE id = $1`,
	"an owner":      `INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, '00000000-0000-0000-0000-000000000001')`,
	"a term":        `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-000000000002', 'user')`,
	"a column":      `INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ($1, 'total', 'In pence')`,
	"a page":        `INSERT INTO doc_pages (entity_type, entity_id, title) SELECT 'asset', mrn, 'How it is made' FROM assets WHERE id = $1`,
	"a note":        `INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank, name_key) SELECT asset_id, 'about', $1, kind, state_rank, 'note' FROM knowledge_entries WHERE asset_id = 'note'`,
}

// keptByWordsAlone takes the pipelines off an asset as earlier releases did: it stays for what people wrote on it, and no run looks at it again.
func keptByWordsAlone(t *testing.T, db *pgxpool.Pool, assets asset.Service, mrns ...string) {
	t.Helper()
	for _, m := range mrns {
		a, err := assets.GetByMRN(t.Context(), m)
		require.NoError(t, err)
		contribs, err := assets.Contributions(t.Context(), a.ID)
		require.NoError(t, err)
		for _, c := range contribs {
			if strings.HasPrefix(c.Writer, "run:") {
				_, err := assets.Withdraw(t.Context(), a.ID, c.Writer)
				require.NoError(t, err)
			}
		}
		_, err = db.Exec(t.Context(), `UPDATE run_checkpoints SET operation = 'deleted' WHERE entity_mrn = $1`, m)
		require.NoError(t, err)
	}
}

func TestWhatPeopleWroteOnAnAssetGoesAndComesBackWithIt(t *testing.T) {
	t.Parallel()
	for name, write := range peoplesWords {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
			id := env.find(t, oldTable).ID
			_, err = db.Exec(t.Context(), write, id)
			require.NoError(t, err)

			gone, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			assert.Nil(t, env.find(t, oldTable))
			assert.Equal(t, []string{oldTable}, gone.StaleEntitiesRemoved)
			require.Len(t, gone.Warnings, 1)
			assert.Contains(t, gone.Warnings[0], "1 item people had written on")

			again, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			assert.Empty(t, again.Warnings, "it is said once")

			back, _ := env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
			assert.Empty(t, back.Warnings)
			assert.Equal(t, id, env.find(t, oldTable).ID)
			assert.Len(t, env.writers(t, env.find(t, oldTable)), 1)

			_, err = env.service.DestroyPipeline(t.Context(), "p")
			require.NoError(t, err)
			assert.Nil(t, env.find(t, oldTable))
			assert.NotEmpty(t, wordsAway(t, db))
			assert.Nil(t, env.find(t, newTable))
			var warnings string
			require.NoError(t, db.QueryRow(t.Context(), `SELECT summary->>'warnings' FROM runs WHERE source_name = 'destroy'`).Scan(&warnings))
			assert.Contains(t, warnings, "People had written on 1 item of this pipeline")

			env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
			require.NoError(t, env.assets.Delete(t.Context(), id))
			assert.Nil(t, env.find(t, oldTable), "a person may still delete it")
		})
	}
}

func TestAnAssetOnlyMachinesWroteOnGoes(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]string{
		"nothing":                       `SELECT $1::text`,
		"a blank description":           `UPDATE assets SET user_description = '  ' WHERE id = $1`,
		"the source's own description":  `UPDATE assets SET user_description = description WHERE id = $1`,
		"a rule's term":                 `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-000000000002', 'rule:1')`,
		"a pipeline's term":             `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-000000000002', 'dbt')`,
		"a star":                        `INSERT INTO asset_subscriptions (asset_id, user_id, notification_types) VALUES ($1, '00000000-0000-0000-0000-000000000001', '["asset_change"]')`,
		"a suggestion nobody confirmed": `WITH e AS (UPDATE knowledge_entries SET confirm_by = CURRENT_DATE) INSERT INTO knowledge_links (entry_id, relation, target_id, kind) VALUES ('note', 'about', $1, 'note')`,
	} {
		t.Run(name, func(t *testing.T) {
			env, db := newWrittenEnv(t)
			_, err := db.Exec(t.Context(), writtenFixture)
			require.NoError(t, err)
			env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
			_, err = db.Exec(t.Context(), write, env.find(t, oldTable).ID)
			require.NoError(t, err)
			gone, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
			assert.Nil(t, env.find(t, oldTable))
			assert.Empty(t, gone.Warnings)
		})
	}
}

func TestAnAssetStaysWhileItCannotBeToldWhetherPeopleWroteOnIt(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
	_, err := db.Exec(t.Context(), `ALTER TABLE asset_field_annotations RENAME COLUMN asset_id TO hidden`)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.NotNil(t, env.find(t, oldTable))

	_, err = db.Exec(t.Context(), `ALTER TABLE asset_field_annotations RENAME COLUMN hidden TO asset_id`)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	assert.Nil(t, env.find(t, oldTable), "the next run tries again")
}

func TestTheWarningCountsAndNamesNone(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	var many []CreateAssetInput
	for i := range 9 {
		many = append(many, tableAt(fmt.Sprintf("mrn://asset/table/postgresql/wh.raw.t%d", i)))
	}
	env.run(t, "p", many, nil)
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'mine'`)
	require.NoError(t, err)
	gone, _ := env.run(t, "p", []CreateAssetInput{tableAt(newTable)}, nil)
	require.Len(t, gone.Warnings, 1)
	assert.Contains(t, gone.Warnings[0], "9 items")
	assert.NotContains(t, gone.Warnings[0], "wh.raw")
}

func TestAMergeCarriesOverWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, writtenFixture)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	from, into := env.find(t, oldTable).ID, env.find(t, newTable).ID
	for name, write := range peoplesWords {
		_, err := db.Exec(ctx, write, from)
		require.NoError(t, err, name)
	}
	for _, q := range []string{
		`INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id) VALUES ($1, '', 'total', '00000000-0000-0000-0000-000000000002')`,
		`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'email', true)`,
	} {
		_, err := db.Exec(ctx, q, from)
		require.NoError(t, err)
	}
	_, err = db.Exec(ctx, `INSERT INTO asset_field_annotations (asset_id, field_path, certified) VALUES ($1, 'total', true)`, into)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE assets SET user_description = 'One row for each order' WHERE id = $1`, into)
	require.NoError(t, err)

	merged, err := env.assets.Merge(ctx, from, into)
	require.NoError(t, err)
	assert.Equal(t, "One row for each order\n\nRefunds are left out", *merged.UserDescription)
	for name, q := range map[string]string{
		"owner":            `SELECT count(*) FROM asset_owners WHERE asset_id = $1`,
		"term":             `SELECT count(*) FROM asset_terms WHERE asset_id = $1`,
		"page":             `SELECT count(*) FROM doc_pages p JOIN assets a ON a.mrn = p.entity_id WHERE a.id = $1`,
		"note":             `SELECT count(*) FROM knowledge_links WHERE target_id = $1`,
		"column":           `SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1 AND field_path = 'total' AND description = 'In pence' AND certified`,
		"another column":   `SELECT count(*) FROM asset_field_annotations WHERE asset_id = $1 AND field_path = 'email' AND pii`,
		"term on a column": `SELECT count(*) FROM asset_field_terms WHERE asset_id = $1`,
	} {
		var n int
		require.NoError(t, db.QueryRow(ctx, q, into).Scan(&n), name)
		assert.Equal(t, 1, n, name)
	}
}

func TestAKeptAssetStaysInSearchWhenOnlyMentioned(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable)}, nil)
	id := env.find(t, oldTable).ID
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'mine' WHERE id = $1`, id)
	require.NoError(t, err)
	keptByWordsAlone(t, db, env.assets, oldTable)
	_, err = env.assets.Contribute(t.Context(), id, "openlineage", asset.RoleReference, contributionFields(tableAt(oldTable)), true)
	require.NoError(t, err)
	assert.False(t, env.find(t, oldTable).IsStub)
}

func TestAPersonsLinkOutlivesTheRulesOwn(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	_, err := db.Exec(t.Context(), writtenFixture)
	require.NoError(t, err)
	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	from, into := env.find(t, oldTable).ID, env.find(t, newTable).ID
	term, ana := []string{"00000000-0000-0000-0000-000000000002"}, "00000000-0000-0000-0000-000000000001"
	source := func(id string) (s string) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT source FROM asset_terms WHERE asset_id = $1`, id).Scan(&s))
		return s
	}
	for _, id := range []string{from, into} {
		require.NoError(t, env.assets.AddTerms(t.Context(), id, term, "rule:1", ""))
	}
	require.NoError(t, env.assets.AddTerms(t.Context(), from, term, "user", ana))
	assert.Equal(t, "user", source(from))
	require.NoError(t, env.assets.AddTerms(t.Context(), from, term, "rule:1", ""))
	assert.Equal(t, "user", source(from))
	_, err = env.assets.Merge(t.Context(), from, into)
	require.NoError(t, err)
	assert.Equal(t, "user", source(into))
}

func TestAKeptAssetStaysAsItWasWhenAPersonWritesMore(t *testing.T) {
	t.Parallel()
	env, db := newWrittenEnv(t)
	tagged := tableAt(oldTable)
	tagged.Tags = []string{"raw"}
	env.run(t, "p", []CreateAssetInput{tagged}, nil)
	id := env.find(t, oldTable).ID
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'mine' WHERE id = $1`, id)
	require.NoError(t, err)
	keptByWordsAlone(t, db, env.assets, oldTable)
	_, err = env.assets.AddTag(t.Context(), id, "month-end")
	require.NoError(t, err)
	kept := env.find(t, oldTable)
	assert.Equal(t, "7", kept.Metadata["rows"])
	assert.Equal(t, "from the source", *kept.Description)
	assert.Equal(t, []string{"PostgreSQL"}, kept.Providers)
	assert.Equal(t, []string{"raw", "month-end"}, kept.Tags)
	_, err = env.assets.RemoveTag(t.Context(), id, "raw")
	require.NoError(t, err)
	assert.Equal(t, []string{"month-end"}, env.find(t, oldTable).Tags)
}
