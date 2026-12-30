package joinfinder

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFewGuessesAreWorthAPersonsTime(t *testing.T) {
	t.Parallel()
	id := Column{"id", "integer"}
	lines := &Table{Name: "order_lines", Columns: []Column{id, {"order_id", "integer"}, {"billing_order_id", "integer"}, {"parent", "integer"}}, Key: []string{"id"}}
	orders := &Table{Name: "orders", Columns: []Column{id, {"note", "text"}}, Key: []string{"id"}}
	all := Match{Rows: 6000, RowsFound: 6000, Values: 6000, ValuesFound: 6000, Run: 6000}
	guess := func(column string, m Match, doubts ...Doubt) Verdict {
		return Verdict{Join: Join{From: lines, To: orders, FromColumns: []string{column}, ToColumns: []string{"id"}}, Standing: Guess, Doubts: doubts, Match: m}
	}
	some := all
	some.RowsFound = 5900
	for name, c := range map[string]struct {
		verdict Verdict
		worth   bool
	}{
		"numbers that count up":    {guess("order_id", all, ByChance), true},
		"a name that fits partly":  {guess("billing_order_id", all, ByChance), false},
		"a name that says nothing": {guess("parent", all, ByChance), false},
		"values are missing":       {guess("order_id", some, ByChance), false},
		"another table fits":       {guess("order_id", all, ByChance, SeveralFit), false},
		"another was not counted":  {guess("order_id", all, ByChance, RivalNotChecked), false},
		"people join elsewhere":    {guess("order_id", all, JoinedElsewhere), false},
		"a type beside it":         {guess("order_id", all, TypeBeside, ByChance), false},
	} {
		assert.Equal(t, c.worth, c.verdict.WorthAsking(), name)
	}
	fact := guess("order_id", all)
	fact.Standing = Fact
	assert.False(t, fact.WorthAsking(), "nothing to ask")
}
