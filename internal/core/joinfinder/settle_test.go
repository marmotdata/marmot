package joinfinder

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettle(t *testing.T) {
	orders, customers, clients := &Table{ID: "o", Name: "orders"}, &Table{ID: "c", Name: "customers"}, &Table{ID: "k", Name: "clients"}
	guess := func(to *Table, standing Standing, doubts ...Doubt) Verdict {
		return Verdict{Join: Join{From: orders, To: to, FromColumns: []string{"customer_id"}, ToColumns: []string{"id"}}, Standing: standing, Doubts: doubts}
	}
	seen := func(to string) Seen {
		return Seen{A: Side{to, []string{"id"}}, B: Side{"o", []string{"customer_id"}}, Where: "the dbt model sales"}
	}
	with := func(s Seen, change func(*Seen)) Seen { change(&s); return s }
	text := guess(customers, Guess, OtherType)
	text.Compare = AsText
	two := guess(customers, Guess, ByChance)
	two.FromColumns, two.ToColumns = []string{"shop_id", "customer_no"}, []string{"shop", "no"}

	for name, c := range map[string]struct {
		given []Verdict
		seen  []Seen
		want  []Standing
	}{
		"named once":                          {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("c")}, []Standing{Fact}},
		"named by nobody":                     {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("k")}, []Standing{Guess}},
		"values missing":                      {[]Verdict{guess(customers, Guess, ByChance, SomeMissing)}, []Seen{seen("c")}, []Standing{Guess}},
		"the rival is named":                  {[]Verdict{guess(customers, Guess, SeveralFit), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k"), seen("k")}, []Standing{Dropped, Fact}},
		"both are named":                      {[]Verdict{guess(customers, Guess, SeveralFit), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k"), seen("c")}, []Standing{Guess, Dropped}},
		"dropped for what the count said":     {[]Verdict{guess(customers, Dropped)}, []Seen{seen("c")}, []Standing{Dropped}},
		"a rival the count left out is named": {[]Verdict{guess(customers, Guess, ByChance), guess(clients, Dropped)}, []Seen{seen("k"), seen("c")}, []Standing{Guess, Dropped}},
		"each row says its table":             {[]Verdict{guess(customers, Guess, TypeBeside, ByChance)}, []Seen{seen("c")}, []Standing{Guess}},
		"a fact stands":                       {[]Verdict{guess(customers, Fact), guess(clients, Dropped, SeveralFit)}, []Seen{seen("k")}, []Standing{Fact, Dropped}},
		"another type and no conversion seen": {[]Verdict{text}, []Seen{seen("c")}, []Standing{Guess}},
		"another type and a conversion seen":  {[]Verdict{text}, []Seen{with(seen("c"), func(s *Seen) { s.Converted = true })}, []Standing{Fact}},
		"directed the other way":              {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{with(seen("c"), func(s *Seen) { s.Directed = true })}, []Standing{Guess}},
		"directed the same way":               {[]Verdict{guess(customers, Guess, ByChance)}, []Seen{with(seen("c"), func(s *Seen) { s.Directed, s.A, s.B = true, s.B, s.A })}, []Standing{Fact}},
		"one column of a key of two":          {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no"}}, B: Side{"c", []string{"no"}}}}, []Standing{Guess}},
		"two columns in another order":        {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no", "shop_id"}}, B: Side{"c", []string{"no", "shop"}}}}, []Standing{Fact}},
		"two columns paired otherwise":        {[]Verdict{two}, []Seen{{A: Side{"o", []string{"customer_no", "shop_id"}}, B: Side{"c", []string{"shop", "no"}}}}, []Standing{Guess}},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.given[0]
			var got []Standing
			for _, v := range Settle(c.given, c.seen) {
				got = append(got, v.Standing)
				require.Equal(t, v.Standing == Fact && len(v.Doubts) > 0, v.Witness != nil)
			}
			require.Equal(t, c.want, got)
			require.Equal(t, before, c.given[0])
		})
	}
	settled := Settle([]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("c")})
	require.Equal(t, settled, Settle(settled, []Seen{seen("c")}))
	require.Equal(t, "also joined this way in the dbt model sales", Settle([]Verdict{guess(customers, Guess, ByChance)}, []Seen{seen("c")})[0].Reason)
}
