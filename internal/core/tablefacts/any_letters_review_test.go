package tablefacts

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// What Marmot asks a source by itself of columns with other letters, and what is kept and told of them.
func TestReviewOtherLettersAreCountedAndNothingElse(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	other := []string{"état", "имя", "телефон", "salário", "状态", "ÉTAPE", "étape", "nom\u0308bre", "e\u0301tape", "statuṡ", "日 付"}
	a := b.named("jobs", append([]string{"status"}, other...)...)
	b.exec(`UPDATE shop.jobs SET status = 'open', "état" = 'canary', "имя" = 'canary', "телефон" = 'canary', "状态" = 'canary' WHERE ctid IN (SELECT ctid FROM shop.jobs LIMIT 15)`)
	require.NoError(t, b.marks.SetFieldAnnotation(context.Background(), a.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: "имя", PII: new(true)}, "alice"))
	b.check()
	for _, s := range b.source.asked {
		t.Log(s)
		if strings.Contains(s, "GROUP BY") {
			assert.False(t, strings.ContainsFunc(s, func(r rune) bool { return r > 127 }), "lists values: %s", s)
		}
		assert.NotContains(t, s, "имя", "it is marked")
		assert.NotContains(t, s, "salário", "it is pay")
	}
	got := b.facts(a)
	for name, m := range got {
		t.Logf("%s: %d of %d empty, values %v", name, m.Empty, m.Rows, m.Values)
		if name != "status" {
			assert.Empty(t, m.Values, name)
		}
		assert.NotContains(t, m.line(), "canary")
	}
	assert.Equal(t, int64(5), got["état"].Empty)
	assert.Equal(t, int64(5), got["телефон"].Empty)
	assert.Equal(t, int64(5), got["状态"].Empty)
	assert.NotContains(t, got, "имя")
	assert.NotContains(t, got, "salário")
	assert.NotContains(t, got, "étape", "another differs in capitals alone")

	// Marked since, it is told no longer
	require.NoError(t, b.marks.SetFieldAnnotation(context.Background(), a.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: "телефон", PII: new(true)}, "alice"))
	assert.NotContains(t, b.facts(a), "телефон")

	// Of a table about people none is counted
	people := b.named("customers", "état", "status")
	b.check()
	for _, s := range b.source.asked {
		if strings.Contains(s, "customers") {
			assert.NotContains(t, s, "état")
		}
	}
	assert.NotContains(t, b.facts(people), "état")
}

// A name that Names no longer finds takes only things to tell with it: nothing of a column is told without it, and what is told is judged.
func TestReviewWhatIsToldOfOtherLettersIsJudged(t *testing.T) {
	t.Parallel()
	const mrn = "mrn://asset/table/postgresql/db.shop.jobs"
	judge := func(marked bool) func(sensitivity.Origin) sensitivity.Held {
		a := sensitivity.Asset{MRN: mrn, Name: "jobs", Columns: []sensitivity.Column{{Name: "état"}, {Name: "status"}}}
		if marked {
			a.Marked = []sensitivity.Column{{Name: "état", Labels: []string{"pii"}}}
		}
		return func(o sensitivity.Origin) sensitivity.Held {
			return sensitivity.NewClassifier(oneAsset{&a}).Classify(context.Background(), o)
		}
	}
	table := Table{
		Declared: []Declared{{Column: "état", Values: []string{"canary"}}},
		Words:    []Word{{Path: "état", Description: "canary"}},
		Measured: []Measured{{Column: "état", Rows: 100, Empty: 3, Values: []Value{{Value: "canary", Rows: 90}}, Source: "shop", Statement: `SELECT "état", count(*) FROM shop.jobs GROUP BY "état" LIMIT 52`}},
	}
	for _, statement := range []string{`SELECT count("état") FROM shop.jobs`, `SELECT count("états"), count("état") FROM shop.jobs`, `SELECT count(*) FROM shop.jobs`} {
		for _, marked := range []bool{false, true} {
			from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, Columns: []string{"count"}, MRNs: []string{mrn}}
			told, both := table.Told(statement, mrn, from, judge(marked))
			said := strings.Join(told.Lines(statement, Room), "\n")
			t.Logf("%s marked %v, clean %v: %q", statement, marked, judge(marked)(from).Class, said)
			assert.Equal(t, judge(marked)(from).Class, judge(marked)(both).Class)
			if judge(marked)(from).Class == sensitivity.Clean {
				assert.NotContains(t, said, "canary", statement)
			}
		}
	}
}

type oneAsset struct{ a *sensitivity.Asset }

func (o oneAsset) Asset(context.Context, string) (*sensitivity.Asset, error) { return o.a, nil }
