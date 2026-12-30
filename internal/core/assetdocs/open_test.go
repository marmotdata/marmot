package assetdocs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestADocumentIsOpenInTheDatabaseAsInTheCode(t *testing.T) {
	db := pgtest.TempDB(t)
	const mrn = "mrn://asset/page/x/a"
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) VALUES ('a', 'a', $1, 'Page', '{X}', '{}', '{}', '{}', 't')`, mrn)
	require.NoError(t, err)
	store := NewPostgresRepository(db)
	for source, want := range map[string]struct {
		plugin, name         string
		unmarked, whenMarked bool
	}{
		"run:nightly/atlassian|confluence": {"atlassian", "confluence", false, true},
		"run:team/nightly/GitHub|github":   {"github", "github", false, true},
		"run:nightly/alice:github|github":  {"alice:github", "github", false, false},
		"run:x/github|y/notion|notion":     {"?", "notion", false, false},
		"run:nightly":                      {"?", "run:nightly", false, false},
		"run:nightly/github|":              {"github", "", false, true},
		"run:a\nb/github|github":           {"github", "github", false, true},
		"dbt":                              {"", "dbt", true, true},
		"team wiki | draft":                {"", "team wiki | draft", true, true},
		"RUN:nightly/notion|notion":        {"", "RUN:nightly/notion|notion", true, true},
	} {
		assert.Equal(t, want.plugin, Plugin(source), source)
		assert.Equal(t, want.name, Name(source), source)
		for _, marked := range []bool{false, true} {
			open := want.unmarked
			if marked {
				open = want.whenMarked
			}
			for how, write := range map[string]func() error{
				"created": func() error {
					return store.CreateDocumentation(t.Context(), Documentation{MRN: mrn, Source: source, Content: "words", MarkedOpen: marked})
				},
				"confirmed": func() error { return store.ConfirmDocumentation(t.Context(), mrn, source, "words", marked) },
			} {
				require.NoError(t, write())
				docs, err := store.GetDocumentation(t.Context(), mrn)
				require.NoError(t, err)
				require.Len(t, docs, 1)
				var plugin string
				var inDB bool
				require.NoError(t, db.QueryRow(t.Context(), `SELECT plugins[1], `+OpenSQL("w")+` FROM document_words w WHERE of_id = 'a'`).Scan(&plugin, &inDB))
				assert.Equal(t, want.plugin, plugin, source)
				assert.Equal(t, open, docs[0].Open(), "%q %s, marked %v", source, how, marked)
				assert.Equal(t, open, inDB, "%q %s, marked %v", source, how, marked)
			}
		}
		_, err := store.DeleteDocumentation(t.Context(), mrn, source)
		require.NoError(t, err)
	}

	// Two of an asset, and what was stored before the column came
	open := func() (is bool) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT `+OpenSQL("w")+` FROM document_words w WHERE of_id = 'a'`).Scan(&is))
		return is
	}
	before := func() {
		_, err := db.Exec(t.Context(), `UPDATE document_words SET open = NULL`)
		require.NoError(t, err)
	}
	require.NoError(t, store.CreateDocumentation(t.Context(), Documentation{MRN: mrn, Source: "mine", Content: "words"}))
	assert.True(t, open())
	before()
	assert.True(t, open(), "people wrote it")
	require.NoError(t, store.CreateDocumentation(t.Context(), Documentation{MRN: mrn, Source: "run:n/github|github", Content: "words"}))
	assert.False(t, open(), "one of the two is closed")
	before()
	assert.False(t, open())
	require.NoError(t, store.ConfirmDocumentation(t.Context(), mrn, "run:n/github|github", "words", true))
	assert.True(t, open())
}
