package postgres_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestDocumentWordsFollowWhatIsStored(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	do := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	// found is what a word finds, each with the plugins that wrote its documents
	found := func(word string) []string {
		t.Helper()
		rows, err := db.Query(t.Context(), `SELECT of_id || ' ' || array_to_string(plugins, ',') FROM document_words WHERE words @@ to_tsquery('english', $1) ORDER BY 1`, word)
		require.NoError(t, err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return ids
	}
	const mrn = "mrn://asset/issue/github/shop/7"
	const run = "run:nightly/github|github"

	do(`INSERT INTO documentation (mrn, source, content) VALUES ($1, $2, 'Vouchers expire after a year')`, mrn, run)
	assert.Empty(t, found("voucher"), "nothing is kept for what is not in the catalog")
	do(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('i7', 'Checkout fails', $1, 'Issue', '{GitHub}', 'test')`, mrn)
	assert.Equal(t, []string{"i7 github"}, found("voucher & checkout"), "a document stored before its asset")

	do(`UPDATE documentation SET content = 'Coupons expire' WHERE mrn = $1`, mrn)
	assert.Empty(t, found("voucher"))
	do(`UPDATE assets SET name = 'Payment fails' WHERE id = 'i7'`)
	assert.Equal(t, []string{"i7 github"}, found("payment & coupon"))

	do(`UPDATE assets SET description = 'Card charged twice' WHERE id = 'i7'`)
	assert.Equal(t, []string{"i7 github"}, found("charged & payment & coupon"))
	do(`UPDATE assets SET name = 'shop/checkout_api#412' WHERE id = 'i7'`)
	assert.Equal(t, []string{"i7 github"}, found("checkout & 412 & coupon"), "a name is there in its parts")
	do(`UPDATE assets SET description = NULL WHERE id = 'i7'`)
	assert.Empty(t, found("charged"))

	do(`INSERT INTO documentation (mrn, source, content) VALUES ($1, 'by hand', 'Ask finance first')`, mrn)
	assert.Equal(t, []string{"i7 ,github"}, found("finance & coupon"))
	do(`DELETE FROM documentation WHERE source = 'by hand'`)
	assert.Empty(t, found("finance"))

	const moved = "mrn://asset/issue/github/store/7"
	do(`UPDATE assets SET mrn = $1 WHERE id = 'i7'`, moved)
	assert.Empty(t, found("coupon"), "its document still stands under the old MRN")
	do(`UPDATE documentation SET mrn = $1`, moved)
	assert.Equal(t, []string{"i7 github"}, found("coupon"))

	long := strings.Repeat("ünïqueß ", 10) + strings.Repeat("a1b2 ", 200000)
	do(`UPDATE documentation SET content = $1`, long)
	assert.Equal(t, []string{"i7 github"}, found("ünïqueß"))

	do(`DELETE FROM assets WHERE id = 'i7'`)
	var left int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM document_words`).Scan(&left))
	assert.Zero(t, left)
}

func TestTheWriterOfADocumentIsItsPlugin(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	for source, want := range map[string]string{
		"run:nightly/github|github":              "github",
		"run:team/a/GitHub|readme":               "github",
		"run:nightly/alice:github|github":        "alice:github",
		"run:nightly/alice:wiki|x/github|github": "?",
		"run:wiki/github|x/confluence|page":      "?",
		"run:nightly/confluence|a/github|page":   "?",
		"run:wiki/github/confluence|page":        "confluence",
		"run:nightly/confluence|a/github":        "confluence",
		"github":                                 "",
		"by hand/github|github":                  "",
		"run:nightly|github":                     "?",
	} {
		var got string
		require.NoError(t, db.QueryRow(t.Context(), `SELECT document_plugin($1)`, source).Scan(&got))
		assert.Equal(t, want, got, source)
	}
}
