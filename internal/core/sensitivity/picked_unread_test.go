package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// What cannot be read says nothing of what it picks by, so anything marked in its tables is held, named or not, and a table without a mark is not.
func TestPickedByOfAStatementItCannotRead(t *testing.T) {
	plain := Asset{MRN: "mrn://asset/table/postgresql/parcels", Name: "parcels", Columns: []Column{{Name: "receiver"}, {Name: "town"}}}
	tagged, column, field := plain, plain, plain
	tagged.Tags = []string{"pii"}
	column.Columns = []Column{{Name: "receiver", Labels: []string{"pii"}}, {Name: "town"}}
	field.Marked = []Column{{Name: "receiver", Labels: []string{"pii"}}}
	towns := Asset{MRN: "mrn://asset/table/postgresql/towns", Name: "towns", Columns: []Column{{Name: "town"}}}
	for _, where := range []string{
		`town <> ''''`,
		`parcels::text LIKE '%Leeds%' AND town <> ''''`,
		`town = 'the ''Lane'''`,
		`town = 'a\b'`,
		`town = """Leeds"""`,
		`town = 'Leeds`,
		`town = "Leeds`,
		"town = `Leeds",
		"town = 'Leeds' -- one\vtwo",
		`town = 'Leeds' /* one */`,
		`town = 'Leeds' # one`,
		`town = $$Leeds$$`,
		`town = E'Leeds'`,
		`town[1] = 'Leeds'`,
		`"größe" = 1`,
		`größe = 1`,
	} {
		s := "SELECT count(*) FROM parcels WHERE " + where
		assert.Empty(t, PickedBy(s, []Asset{plain, towns}), s)
		assert.Equal(t, "parcels", PickedBy(s, []Asset{towns, tagged}), s)
		assert.Equal(t, "parcels.receiver", PickedBy(s, []Asset{towns, column}), s)
		assert.Equal(t, "parcels.receiver", PickedBy(s, []Asset{towns, field}), s)
	}
	// Two quotes inside a string can be read
	assert.Empty(t, PickedBy(`SELECT count(*) FROM parcels WHERE town = 'the ''Lane'' in Leeds'`, []Asset{column}))
}
