package joinfinder

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettle(t *testing.T) {
	orders, customers, clients := &Table{ID: "o", Name: "orders"}, &Table{ID: "c", Name: "customers"}, &Table{ID: "k", Name: "clients"}
	guess := func(to *Table, standing Standing, doubts ...Doubt) Verdict {
		return Verdict{Join: Join{From: orders, To: to, FromColumns: []string{"customer_id"}, ToColumns: []string{"id"}}, Standing: standing, Doubts: doubts, Match: Match{ValuesFound: few}}
	}
	join := func(from, to *Table, standing Standing, doubts ...Doubt) Verdict {
		return Verdict{Join: Join{From: from, To: to, FromColumns: []string{"id"}, ToColumns: []string{"id"}}, Standing: standing, Doubts: doubts, Match: Match{ValuesFound: few}}
	}
	seen := func(to string) Seen {
		return Seen{A: Side{to, []string{"id"}}, B: Side{"o", []string{"customer_id"}}, Where: "the dbt model sales"}
	}
	with := func(s Seen, change func(*Seen)) Seen { change(&s); return s }
	text := guess(customers, Guess, OtherType)
	text.Compare = AsText
	two := guess(customers, Guess, ByChance)
	two.FromColumns, two.ToColumns = []string{"shop_id", "customer_no"}, []string{"shop", "no"}

	short := guess(customers, Guess, ByChance)
	short.Match.ValuesFound = few - 1

	for name, c := range map[string]struct {
		given []Verdict
		seen  []Seen
		want  []Standing
	}{
		"named once":                           {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("c")}, []Standing{Fact}},
		"very few values in one place":         {[]Verdict{short}, []Seen{seen("c"), with(seen("c"), func(s *Seen) { s.Converted = true })}, []Standing{Guess}},
		"very few values in two places":        {[]Verdict{short}, []Seen{seen("c"), with(seen("c"), func(s *Seen) { s.Where = "the view sales" })}, []Standing{Fact}},
		"named by nobody":                      {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("k")}, []Standing{Guess}},
		"values missing":                       {[]Verdict{guess(customers, Guess, ByChance, SomeMissing)}, []Seen{seen("c")}, []Standing{Guess}},
		"the rival is named":                   {[]Verdict{guess(customers, Guess, SeveralFit), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k"), seen("k")}, []Standing{Dropped, Fact}},
		"both are named":                       {[]Verdict{guess(customers, Guess, SeveralFit), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k"), seen("c")}, []Standing{Guess, Dropped}},
		"dropped for what the count said":      {[]Verdict{guess(customers, Dropped)}, []Seen{seen("c")}, []Standing{Dropped}},
		"a rival the count left out is named":  {[]Verdict{guess(customers, Guess, ByChance), guess(clients, Dropped)}, []Seen{seen("k"), seen("c")}, []Standing{Guess, Dropped}},
		"each row says its table":              {[]Verdict{guess(customers, Guess, TypeBeside, ByChance)}, []Seen{seen("c")}, []Standing{Guess}},
		"a fact nobody names stands":           {[]Verdict{guess(customers, Fact), guess(clients, Dropped, SeveralFit)}, nil, []Standing{Fact, Dropped}},
		"a fact and another table are named":   {[]Verdict{guess(customers, Fact), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k"), seen("c")}, []Standing{Fact, Dropped}},
		"only the rival of a fact is named":    {[]Verdict{guess(customers, Fact), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k")}, []Standing{Guess, Dropped}},
		"only a table nobody counted is named": {[]Verdict{guess(customers, Fact)}, []Seen{seen("z")}, []Standing{Guess}},
		"a fact's other column is named":       {[]Verdict{guess(customers, Fact)}, []Seen{{A: Side{"o", []string{"shop_id"}}, B: Side{"k", []string{"id"}}}}, []Standing{Fact}},
		"a fact's table is joined to itself":   {[]Verdict{guess(customers, Fact)}, []Seen{{A: Side{"o", []string{"customer_id"}}, B: Side{"o", []string{"customer_id"}}}}, []Standing{Fact}},
		"another table of the same customers":  {[]Verdict{guess(customers, Fact), join(clients, customers, Fact)}, []Seen{seen("k")}, []Standing{Fact, Fact}},
		"another that may be of the same":      {[]Verdict{guess(customers, Fact), join(clients, customers, Guess, ByChance)}, []Seen{seen("k")}, []Standing{Fact, Guess}},
		"another that is not of the same":      {[]Verdict{guess(customers, Fact), join(clients, customers, Dropped)}, []Seen{seen("k")}, []Standing{Guess, Dropped}},
		"another table refers to the column":   {[]Verdict{join(customers, clients, Fact), guess(customers, Guess, ByChance)}, []Seen{seen("c")}, []Standing{Fact, Fact}},
		"another type and no conversion seen":  {[]Verdict{text}, []Seen{seen("c")}, []Standing{Guess}},
		"another type and a conversion seen":   {[]Verdict{text}, []Seen{with(seen("c"), func(s *Seen) { s.Converted = true })}, []Standing{Fact}},
		"directed the other way":               {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{with(seen("c"), func(s *Seen) { s.Directed = true })}, []Standing{Guess}},
		"directed the same way":                {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{with(seen("c"), func(s *Seen) { s.Directed, s.A, s.B = true, s.B, s.A })}, []Standing{Fact}},
		"one column of a key of two":           {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no"}}, B: Side{"c", []string{"no"}}}}, []Standing{Guess}},
		"two columns in another order":         {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no", "shop_id"}}, B: Side{"c", []string{"no", "shop"}}}}, []Standing{Fact}},
		"two columns paired otherwise":         {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no", "shop_id"}}, B: Side{"c", []string{"shop", "no"}}}}, []Standing{Guess}},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.given[0]
			var got []Standing
			settled := Settle(c.given, c.seen)
			require.Equal(t, settled, Settle(settled, c.seen))
			for _, v := range settled {
				got = append(got, v.Standing)
				require.Equal(t, v.Standing == Fact && len(v.Doubts) > 0, v.Witness != nil)
			}
			require.Equal(t, c.want, got)
			require.Equal(t, before, c.given[0])
		})
	}
	require.Equal(t, "also joined this way in the dbt model sales", Settle([]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("c")})[0].Reason)

	// A fact that is disputed still speaks for another that rests on it
	named := []Seen{seen("k"), {A: Side{"k", []string{"id"}}, B: Side{"z", []string{"id"}}}}
	chain := Settle([]Verdict{guess(customers, Fact), join(clients, customers, Fact)}, named)
	require.Equal(t, []Standing{Fact, Guess}, []Standing{chain[0].Standing, chain[1].Standing})
	require.Equal(t, []Doubt{JoinedElsewhere}, chain[1].Doubts)
	require.Equal(t, chain, Settle(chain, named))
}

func TestCode(t *testing.T) {
	sparse, running := Match{Rows: 50, RowsFound: 50, Values: 50, ValuesFound: 50}, Match{Rows: 50, RowsFound: 50, Values: 50, ValuesFound: 50, Run: 50}
	for want, v := range map[string]Verdict{
		"counted":         {Standing: Fact, Match: sparse},
		"running numbers": {Standing: Fact, Match: running},
		"seen":            {Standing: Fact, Match: running, Doubts: []Doubt{ByChance}, Witness: &Seen{}},
		string(ByChance):  {Standing: Guess, Match: running, Doubts: []Doubt{ByChance, SeveralFit}},
		"not checked":     {Standing: NotChecked},
	} {
		require.Equal(t, want, v.Code())
	}
}

func TestAGuessSaysThatPeopleJoinElsewhere(t *testing.T) {
	orders, customers := &Table{ID: "o", Name: "orders"}, &Table{ID: "c", Name: "customers"}
	guess := Verdict{Join: Join{From: orders, To: customers, FromColumns: []string{"customer_id"}, ToColumns: []string{"id"}}, Standing: Guess, Doubts: []Doubt{ByChance}}
	to := func(table, column string) []Seen {
		return []Seen{{A: Side{"o", []string{"customer_id"}}, B: Side{table, []string{column}}}}
	}
	require.Equal(t, []Doubt{ByChance, JoinedElsewhere}, Settle([]Verdict{guess}, to("z", "id"))[0].Doubts)
	require.Equal(t, []Doubt{ByChance}, Settle([]Verdict{guess}, to("c", "number"))[0].Doubts, "the same table by another column")
	require.Equal(t, []Doubt{ByChance}, guess.Doubts)
}
