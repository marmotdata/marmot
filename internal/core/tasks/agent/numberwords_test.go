package agent

import (
	"slices"
	"strings"
	"testing"
)

func TestNumbersWrittenInWords(t *testing.T) {
	for text, want := range map[string][]int{
		"List faults open for more than ten days":            {10},
		"Keep it to the top twenty-five, or twenty five":     {25},
		"Warn me below a hundred and twenty rows":            {120},
		"Anything over two thousand five hundred kilos":      {2500},
		"one million two hundred thousand and six rows":      {1200006},
		"Compare the last three weeks with the three before": {3},
		"a dozen vans, two dozen drivers":                    {12, 24},
		"after one week, but not one of them":                {1},
		"between five and seven":                             {5, 7},
		"at most four or five":                               {4, 5},
		"a thousand pickups":                                 {1000},
		"ninety nine percent":                                {99},
		"ten twenty":                                         nil,
		"two thirds of them":                                 nil,
		"one point five days":                                nil,
		"three and a half hours":                             nil,
		"half a dozen":                                       nil,
		"the twenty first of May":                            nil,
		"How busy was Seven Dials":                           nil,
		"someone attended, often, and weight matters; hundreds came, no tens": nil,
		"": nil,
	} {
		if got := spelledNumbers(text); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestTheAuthorsNumberInWordsAllowsItsDigitsAlone(t *testing.T) {
	for _, c := range []struct {
		goal, summary string
		ok            bool
	}{
		{"List the machines with a fault older than ten days", "{{n}} machines have had a fault for more than 10 days.", true},
		{"Which five clients owe the most?", "The top 5 clients owe {{n}}.", true},
		{"Say when stock drops under two thousand five hundred", "Stock is {{n}}, under the 2,500 you set.", true},
		{"Tell me who has not ordered in ninety days", "{{n}} have not ordered in 90 days.", true},
		{"Flag a van after twenty-one days off the road", "{{n}} vans are past 21 days.", true},
		{"Check the last two weeks", "Over the last 2 weeks there were {{n}}.", true},

		{"List the machines with a fault older than ten days", "{{n}} machines, 19 of them old.", false},
		{"List the machines with a fault older than ten days", "{{n}} machines, 100 days.", false},
		{"List the machines with a fault older than ten days", "{{n}} machines, 1.0 days each.", false},
		{"List the machines with a fault older than ten days", "{{n}} machines, 1,0 days each.", false},
		{"List the machines, one by one", "{{n}} machines and 1 more.", false},
		{"Which twenty five clients owe the most?", "The top 20 owe {{n}}, the next 5 less.", false},
		{"Compare two thirds of the rows", "{{n}} rows in 2 groups.", false},
		{"Check the machines", "{{n}} machines in ten days, 10 in all.", false},
	} {
		_, rej := submit(t, map[string]any{"summary": c.summary, "figures": []map[string]any{{"id": "n", "query": "q1", "row": 1, "column": "orders"}}}, c.goal)
		if (rej == nil) != c.ok {
			t.Errorf("%q for %q: %v", c.summary, c.goal, rej)
		}
		if rej != nil && !strings.Contains(rej.Error(), "not figures") {
			t.Errorf("refused for its number: %v", rej)
		}
	}
}
