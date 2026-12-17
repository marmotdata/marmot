package glossary

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A community plugin's "<owner>/<name>" source keeps its two parts apart in a term's MRN. Replacing the slash with a hyphen gave "alice/foo" and "alice-foo", and "alice/foo-bar" and "alice-foo/bar", the same MRN, so the second term could not be stored.
func TestCommunitySourcesGetDistinctGlossaryMRNs(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	mrnOf := map[string]string{}
	for _, source := range []string{"alice/foo", "alice-foo", "alice/foo-bar", "alice-foo/bar", "marmot"} {
		var mrn string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO glossary_terms (name, definition, source) VALUES ('Customer', 'd', $1) RETURNING id`, source).Scan(new(string)), source)
		require.NoError(t, db.QueryRow(ctx, `SELECT mrn FROM glossary_terms WHERE source = $1`, source).Scan(&mrn))
		mrnOf[source] = mrn
	}
	assert.Equal(t, map[string]string{
		"alice/foo":     "mrn://glossary-term/alice:foo/customer",
		"alice-foo":     "mrn://glossary-term/alice-foo/customer",
		"alice/foo-bar": "mrn://glossary-term/alice:foo-bar/customer",
		"alice-foo/bar": "mrn://glossary-term/alice-foo:bar/customer",
		"marmot":        "mrn://glossary-term/marmot/customer",
	}, mrnOf)
}
