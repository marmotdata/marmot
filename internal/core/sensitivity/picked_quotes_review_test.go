package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Not of the change under review: it was so before. A string with two quotes at its start or end makes PickedBy read nothing at all and say that nothing is picked, while the count is clean.
func TestReviewAQuoteInAStringHidesNoFilter(t *testing.T) {
	const at = "mrn://asset/table/postgresql/depots.public.parcels"
	a := Asset{MRN: at, Name: "parcels", Tags: []string{"pii"}, Columns: []Column{{Name: "receiver", Labels: []string{"pii"}}, {Name: "town"}}}
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{at: a}})
	for _, s := range []string{
		`SELECT count(*) FROM parcels WHERE receiver = 'Ana Ruiz'`,
		`SELECT count(*) FROM parcels WHERE receiver = 'Ana Ruiz' AND town <> ''''`,
		`SELECT count(*) FROM parcels WHERE receiver = 'Ana ''Annie'''`,
	} {
		if c.Classify(t.Context(), rows(s, []string{"count"}, at)).Class == Clean {
			assert.NotEmpty(t, PickedBy(s, []Asset{a}), s)
		}
	}
}
