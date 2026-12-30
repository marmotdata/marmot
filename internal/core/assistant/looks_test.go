package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// looksCatalog holds assets by MRN.
type looksCatalog map[string]*sensitivity.Asset

func (c looksCatalog) Asset(_ context.Context, mrn string) (*sensitivity.Asset, error) {
	return c[mrn], nil
}

func classRank(c sensitivity.Class) int {
	return map[sensitivity.Class]int{sensitivity.Clean: 0, sensitivity.UntracedText: 1, sensitivity.Unknown: 2, sensitivity.Sensitive: 3}[c]
}

// Whatever is put beside whatever, stored, read back and put together with more, the whole is never less than any part of it, also once someone has marked a column.
func TestATextAndWhatIsBesideItAreNeverLessThanEither(t *testing.T) {
	const open, bills, entry, secret = "mrn://asset/table/postgresql/shop.public.open", "mrn://asset/table/postgresql/shop.public.bills", "mrn://asset/decision/marmot/a", "mrn://asset/decision/marmot/b"
	catalog := looksCatalog{
		open:   {MRN: open, Name: "open", Columns: []sensitivity.Column{{Name: "v"}, {Name: "w"}}},
		bills:  {MRN: bills, Name: "bills", Tags: []string{"pii"}, Columns: []sensitivity.Column{{Name: "v"}}},
		entry:  {MRN: entry, Name: "a"},
		secret: {MRN: secret, Name: "b", Tags: []string{"confidential"}},
	}
	of := func(statement string, columns []string, mrns ...string) sensitivity.Origin {
		return sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: statement, Columns: columns, MRNs: mrns}
	}
	parts := map[string]sensitivity.Origin{
		"marmot": byMarmot, "catalog": ofCatalog, "untraced": untracedOrigin,
		"derived sensitive": derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: "x"}),
		"derived unknown":   derived(sensitivity.Held{Class: sensitivity.Unknown}),
		"address":           leavable(hasAddress), "unplanned": leavable(unplanned),
		"clean rows": of("SELECT v FROM open", []string{"v"}, open), "count": of("SELECT count(*) FROM open", []string{"count"}, open),
		"marked later": of("SELECT w FROM open", []string{"w"}, open), "tagged rows": of("SELECT v FROM bills", []string{"v"}, bills),
		"count of tagged": of("SELECT count(*) FROM bills", []string{"count"}, bills), "no plan": of("SELECT v FROM open", []string{"v"}),
		"entry": {Kind: sensitivity.Knowledge, MRNs: []string{entry}}, "secret entry": {Kind: sensitivity.Knowledge, MRNs: []string{secret}},
	}
	judge := sensitivity.NewClassifier(catalog)
	check := func(t *testing.T) {
		class := func(o sensitivity.Origin) int { return classRank(judge.Classify(t.Context(), o).Class) }
		for an, a := range parts {
			for bn, b := range parts {
				least := max(class(a), class(b))
				pair := withLooks(a, b)
				raw, err := json.Marshal(label(pair))
				require.NoError(t, err)
				var back label
				require.NoError(t, json.Unmarshal(raw, &back))
				stored := sensitivity.Origin(back)
				assert.Equal(t, least, class(pair), "%s with %s beside it", an, bn)
				assert.Equal(t, least, class(stored), "%s with %s beside it, stored", an, bn)
				if clean(t.Context(), stored) {
					assert.Zero(t, least, "%s with %s beside it goes without a look at the catalogue", an, bn)
				}
				for cn, c := range parts {
					assert.GreaterOrEqual(t, class(together(t.Context(), stored, c)), max(least, class(c)), "%s with %s beside it, and then %s", an, bn, cn)
					assert.GreaterOrEqual(t, class(together(t.Context(), c, stored)), max(least, class(c)), "%s, and then %s with %s beside it", cn, an, bn)
				}
			}
		}
	}
	check(t)
	catalog[open].Marked = []sensitivity.Column{{Name: "w", Labels: []string{"pii"}}}
	check(t)
}

// Leaving the addresses out of a text leaves what stands beside it as it was. Nothing in Marmot makes such an origin today, since a look stands beside a query's rows alone.
func TestLeavingAddressesOutKeepsWhatIsBeside(t *testing.T) {
	entry := sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{"mrn://decision/marmot/a"}}
	look := sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{"mrn://table/postgresql/a"}, Statement: "SELECT v FROM a"}
	for name, from := range map[string]sensitivity.Origin{
		"an entry":            withAddresses(t.Context(), withLooks(entry, look), "sam@example.com"),
		"a text to leave out": withLooks(leavable(hasAddress), look),
	} {
		_, rest, ok := without("sam@example.com", from)
		if !ok {
			// Nothing was left out, so the whole must still count as sensitive
			assert.Equal(t, sensitivity.Sensitive, classOf(t, from), name)
			continue
		}
		assert.Equal(t, []sensitivity.Origin{look}, rest.Beside, name)
	}
}
