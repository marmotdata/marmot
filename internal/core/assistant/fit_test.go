package assistant

import "testing"

func TestFit(t *testing.T) {
	cases := []struct {
		text  string
		tools []string
		want  bool
	}{
		{"What feeds the orders_daily table upstream?", []string{"get_lineage"}, true},
		{"Which pipelines failed this week?", []string{"getRuns", "getIngestionRuns", "get_my_attention"}, true},
		{"How many orders were placed last month?", []string{"query_data", "list_queryable_sources"}, true},
		{"What does our refund policy say?", []string{"search_knowledge", "read_knowledge", "getKnowledgeEntries"}, true},
		{"Thanks!", []string{"search", "fetch"}, false},
		{"Hello Marmot", []string{"search"}, false},
		{"Which pipelines failed this week?", []string{"get_lineage"}, false},
	}
	for _, c := range cases {
		if got := Fit(c.text, c.tools); got != c.want {
			t.Errorf("Fit(%q, %v) = %v, want %v", c.text, c.tools, got, c.want)
		}
	}
}
