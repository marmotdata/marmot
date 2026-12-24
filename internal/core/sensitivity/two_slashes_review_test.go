package sensitivity

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sqlguard"
)

// Not of either change: two slashes begin a comment in Snowflake and ClickHouse, which hides quotes from the reader, and what stands between them runs.
func TestReviewTwoSlashesHideNothing(t *testing.T) {
	a := parcelsIn("snowflake", func(a *Asset) {
		a.Tags = []string{"pii"}
		a.Columns = append(slices.Clone(a.Columns), Column{Name: "salary"})
	})
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
	hidden := "SELECT count(*) FROM parcels WHERE 0 = 0 // '\nUNION ALL SELECT salary FROM parcels // '"
	assert.NoError(t, sqlguard.CheckReadOnly(hidden))
	assert.NotEmpty(t, PickedBy(hidden, []Asset{a}), "picked by nothing")
	for _, s := range []string{
		hidden,
		"SELECT count(*) FROM parcels WHERE id > 0 // '\nUNION ALL SELECT salary FROM parcels WHERE town LIKE '%1%' // '",
		"SELECT count(*) FROM parcels WHERE id > 0 // '\nUNION ALL SELECT salary FROM parcels // '",
	} {
		assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(s, []string{"count"}, a.MRN)).Class, s)
	}
	b := parcelsIn("snowflake", markings["a column"])
	s := "SELECT count(*) FROM parcels WHERE id > 0 // '\nAND receiver LIKE '%4711%' // '"
	if NewClassifier(fakeCatalog{assets: map[string]Asset{b.MRN: b}}).Classify(t.Context(), rows(s, []string{"count"}, b.MRN)).Class == Clean {
		assert.NotEmpty(t, PickedBy(s, []Asset{b}), s)
	}
}
