package assistant

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Once the addresses are left out of a text, everything else in it counts as before, wherever it stood.
func TestWhatIsLeftOfATextCountsAsBefore(t *testing.T) {
	const open, bills, entry, secret = "mrn://asset/table/postgresql/shop.public.open", "mrn://asset/table/postgresql/shop.public.bills", "mrn://asset/decision/marmot/a", "mrn://asset/decision/marmot/b"
	judge := sensitivity.NewClassifier(looksCatalog{
		open:   {MRN: open, Name: "open", Columns: []sensitivity.Column{{Name: "v"}}},
		bills:  {MRN: bills, Name: "bills", Tags: []string{"pii"}, Columns: []sensitivity.Column{{Name: "v"}}},
		entry:  {MRN: entry, Name: "a"},
		secret: {MRN: secret, Name: "b", Tags: []string{"confidential"}},
	})
	class := func(o sensitivity.Origin) int { return classRank(judge.Classify(t.Context(), o).Class) }
	parts := map[string]sensitivity.Origin{
		"catalog": ofCatalog, "untraced": untracedOrigin,
		"rows":         {Kind: sensitivity.Rows, Statement: "SELECT v FROM open", Columns: []string{"v"}, MRNs: []string{open}},
		"tagged rows":  {Kind: sensitivity.Rows, Statement: "SELECT v FROM bills", Columns: []string{"v"}, MRNs: []string{bills}},
		"entry":        {Kind: sensitivity.Knowledge, MRNs: []string{entry}},
		"secret entry": {Kind: sensitivity.Knowledge, MRNs: []string{secret}},
	}
	left := 0
	for an, a := range parts {
		for bn, b := range parts {
			for cn, c := range parts {
				least := max(class(a), class(b), class(c))
				for how, from := range map[string]sensitivity.Origin{
					"last":   together(t.Context(), withLooks(a, b), c, leavable(hasAddress)),
					"first":  together(t.Context(), leavable(hasAddress), c, withLooks(a, b)),
					"beside": together(t.Context(), withLooks(leavable(hasAddress), a, b), c),
					"twice":  withAddresses(t.Context(), withAddresses(t.Context(), together(t.Context(), withLooks(a, b), c), "sam@example.com"), "sam@example.com"),
				} {
					_, rest, ok := without("sam@example.com", from)
					if ok {
						left++
					}
					assert.GreaterOrEqual(t, class(rest), least, "%s with %s beside it and %s, addresses %s", an, bn, cn, how)
				}
			}
		}
	}
	assert.NotZero(t, left, "some of these have an address to leave out")
}
