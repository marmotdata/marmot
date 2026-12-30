package assistant

import (
	"slices"
	"strings"
	"testing"
)

// What each rule lets stand, beside a figure close to it that it does not.
func TestAFigureWorkedOutFromWhatWasReadStands(t *testing.T) {
	tiers := [][]string{{"basic", "attended", "176"}, {"silver", "attended", "108"}, {"silver", "called_off", "8"}, {"silver", "no_show", "13"}}
	quarters := [][]string{{"1", "delivered", "100715.88"}, {"1", "withdrawn", "7777.74"}, {"2", "delivered", "98062.23"}, {"2", "withdrawn", "6860.95"}}
	months := [][]string{{"2026-01", "120"}, {"2026-02", "131"}, {"2026-03", "144"}, {"2026-04", "150"}}
	for name, tc := range map[string]struct {
		results [][][]string
		refused []string
		answer  string
		want    []string
	}{
		"a figure read":                      {[][][]string{{{"908"}}}, nil, "**908** showings.", nil},
		"a figure nothing holds":             {[][][]string{{{"908", "1900"}}}, nil, "**1,255** of 1,900 showings.", []string{"1,255"}},
		"a figure a little off":              {[][][]string{{{"3570.44"}}}, nil, "It fell by 3,750.44.", []string{"3,750.44"}},
		"a figure off by ten times":          {[][][]string{{{"-3570.44"}}}, nil, "It fell by **35,470.44**.", []string{"35,470.44"}},
		"a fall told as less":                {[][][]string{{{"-3570.44"}}}, nil, "We billed **3,570.44 less**.", nil},
		"the difference of two queries":      {[][][]string{{{"12857.4"}}, {{"12420.99"}}}, nil, "Kiosks took **436.41** more.", nil},
		"three rows that share a value":      {[][][]string{tiers}, nil, "Silver members made **129** bookings.", nil},
		"rows that share nothing":            {[][][]string{tiers}, nil, "Silver members made **189** bookings.", []string{"189"}},
		"a quarter over its stages":          {[][][]string{quarters}, nil, "Q1 came to 108,493.62 and Q2 to 104,923.18, which is 3,570.44 less.", nil},
		"three months in a row":              {[][][]string{months}, nil, "The first quarter had **395** pickups.", nil},
		"months that are not in a row":       {[][][]string{months}, nil, "The first quarter had **264** pickups.", []string{"264"}},
		"all rows but one":                   {[][][]string{{{"attended", "401"}, {"called_off", "40"}, {"no_show", "36"}}}, nil, "Without called-off ones there were **437**.", nil},
		"an average over groups":             {[][][]string{{{"a", "10", "20"}, {"b", "30", "24"}}}, nil, "On average **23** a booking.", nil},
		"a part of a remainder":              {[][][]string{{{"1900", "908", "737"}}}, nil, "Of the 1,163 with a value, **78.1%** were not.", nil},
		"a share cut short, not rounded":     {[][][]string{{{"88", "1997"}}}, nil, "**4.40%** of 1,997 were ruined, 88 in all.", []string{"4.40%"}},
		"a share of nothing read":            {[][][]string{{{"908", "1900"}}}, nil, "**47.89%** of showings, 908 of 1,900.", []string{"47.89%"}},
		"this year and last":                 {[][][]string{{{"12"}}}, nil, "There were 12 in 2026, counting 2025 quarters apart.", nil},
		"another year's number of a thing":   {[][][]string{{{"12"}}}, nil, "We sold 2019 boards.", []string{"2019"}},
		"how many tables":                    {[][][]string{{{"12"}}}, nil, "None of the 15 tables holds a score, nor do the fifteen catalogued tables beside them.", nil},
		"part of a name":                     {[][][]string{{{"12"}}}, nil, "The column holds 15A, which is no score.", nil},
		"a time in a unit is no name":        {[][][]string{{{"12"}}}, nil, "It took 47h.", []string{"47"}},
		"a run of days":                      {[][][]string{{{"12"}}}, nil, "That week, Monday 14 to Sunday 20 December, had 12.", nil},
		"an earlier figure taken back":       {[][][]string{{{"908", "1163"}}}, []string{"1,255"}, "I was wrong to give 1,255. It is **1,163**.", nil},
		"an earlier figure after not":        {[][][]string{{{"335"}}}, []string{"295"}, "There are **335**, not 295.", nil},
		"an earlier figure told again":       {[][][]string{{{"908", "1163"}}}, []string{"1,255"}, "**1,255** showings do not lack a value.", []string{"1,255"}},
		"a figure first told as taken back":  {[][][]string{{{"908", "1163"}}}, nil, "It is wrong to say 1,163, as there are 1,255.", []string{"1,255"}},
		"a thin space between thousands":     {[][][]string{{{"-3570.44"}}}, nil, "It billed **3\u202f570.44** less.", nil},
		"a total rounded to its noughts":     {[][][]string{{{"94287"}}}, nil, "It came to **94,300**.", nil},
		"one rounded too far":                {[][][]string{{{"94287"}}}, nil, "It came to **94,600**.", []string{"94,600"}},
		"noughts and a currency code":        {[][][]string{{{"12619.89"}}}, nil, "It came to 12,600 EUR.", nil},
		"too few digits before a code":       {[][][]string{{{"12619.89"}}}, nil, "It came to 13,000 GBP, or 10,000 EUR.", []string{"13,000 GBP", "10,000 EUR"}},
		"too few digits before a sign":       {[][][]string{{{"12619.89"}}}, nil, "It came to 13,000 € or 13,000€.", []string{"13,000 €", "13,000€"}},
		"too few digits with spaces":         {[][][]string{{{"12619.89"}}}, nil, "It came to 13 000, or 13\u202f000 EUR.", []string{"13 000", "13\u202f000 EUR"}},
		"too few digits below zero":          {[][][]string{{{"-12619.89"}}}, nil, "It came to -13,000.", []string{"-13,000"}},
		"a year's money with a code":         {[][][]string{{{"12"}}}, nil, "In May it came to 2026 GBP.", []string{"2026 GBP"}},
		"a row that lacks a cell":            {[][][]string{{{"a", "10"}, {"b"}}}, nil, "It was **11**.", []string{"11"}},
		"a difference between large results": {[][][]string{append(slices.Clone(months), tiers...), append(slices.Clone(months), quarters...)}, nil, "It was **7,601.74** more.", []string{"7,601.74"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := &evidence{year: 2026, refused: tc.refused}
			for _, rows := range tc.results {
				for _, row := range rows {
					e.said(strings.Join(row, " | "))
				}
				e.tabled(make([]string, len(rows[0])), rows, true)
			}
			if got := e.invented(tc.answer, true, nil); !slices.Equal(got, tc.want) {
				t.Errorf("invented = %q, want %q", got, tc.want)
			}
		})
	}
}

// A conversation of many queries does not make every difference between their results one that was read.
func TestOnlyTheLastFewFiguresOfOneRowAreComparedAcrossResults(t *testing.T) {
	e := &evidence{}
	for _, v := range []string{"10007", "101", "203", "407", "809", "1601", "3203", "6421", "12853"} {
		e.tabled([]string{"n"}, [][]string{{v}}, true)
	}
	if got := e.invented("It is 2,846 more.", true, nil); len(got) != 1 {
		t.Errorf("invented = %q, though the first result is too old to compare", got)
	}
	if got := e.invented("It is 6,432 more.", true, nil); got != nil {
		t.Errorf("invented = %q, the difference of the last two", got)
	}
}
