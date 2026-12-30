package agent

import (
	"strings"
	"testing"
)

func TestATableTheTextNeverPlacesIsPlacedAtItsEnd(t *testing.T) {
	regions := map[string]any{"id": "regions", "query": "q2"}
	for _, summary := range []string{
		"The regions are in the table below.",
		"Orders came from {{table:regions}}",
		"Two regions ordered.\n\n- both are listed\n",
		"See {{ table:regions }} for the split.",
		"{{n}} orders, split by region.",
	} {
		res, rej := submit(t, map[string]any{"summary": summary, "tables": []any{regions}, "figures": []map[string]any{{"id": "n", "query": "q1", "row": 1, "column": "orders"}}}, "")
		if rej != nil {
			t.Fatalf("%q: %v", summary, rej)
		}
		if n := strings.Count(placeholders(res.Template), "{{table:regions}}"); n != 1 || strings.Count(res.Summary, "| emea | 700 |") != 1 {
			t.Errorf("%q shows its table once: %d\n%s", summary, n, res.Summary)
		}
	}
	// One value of a query is a figure's to show
	res, rej := submit(t, map[string]any{"summary": "All is well.", "tables": []any{map[string]any{"id": "t", "query": "q3"}}}, "")
	if rej == nil {
		t.Fatalf("a query nobody made: %+v", res)
	}
	if got := placeTables("All is well.", []Table{{ID: "none", Columns: []string{"a", "b"}}, {ID: "one", Columns: []string{"n"}, Rows: [][]any{{1}}}}); got != "All is well." {
		t.Errorf("nothing to add: %q", got)
	}
}

func TestAnExcerptLeavesATypedTableOut(t *testing.T) {
	for template, want := range map[string]string{
		"Bills side by side:\n\n| Kind | Oct |\n|---|---|\n| Dryers | {{n}} |\n\nUp a lot.": "Bills side by side: Up a lot.",
		"Depot | Bags\n--- | ---\nQuay | 7\n\nQuay leads.":                                  "Quay leads.",
		"| Depot | Bags |\n|:--|--:|\n| Quay | {{n}} |":                                     "Depot, Bags, Quay, 9",
		"Pick a | b as you like.":                                                           "Pick a | b as you like.",
		"| Route |\n| North |\nNorth only.":                                                 "North only.",
	} {
		res := &Result{Template: template, Figures: []Figure{{ID: "n", Display: "9"}}}
		if got := PlainText(res, 0); got != want {
			t.Errorf("%q: %q, want %q", template, got, want)
		}
		if res.Template != template {
			t.Errorf("the result itself is left as it is")
		}
	}
}

// The page draws a table typed as Markdown, and a chat message shows it as it shows any other table.
func TestAChatMessageShowsATypedTableAsATable(t *testing.T) {
	const fence = "```"
	for template, want := range map[string]string{
		"Side by side:\n\n| Kind | Oct |\n|---|---|\n| **Dryers** | {{n}} |\n| a \\| b | `snake\\_case` |\n\nUp a lot.": "Side by side:\n\n" + fence + "\nKind | Oct\nDryers | 9|'x'\na | b | snake_case\n" + fence + "\n\nUp a lot.",
		"Depot | Bags\n--- | ---\nQuay | 7": fence + "\nDepot | Bags\nQuay | 7\n" + fence,
		"Pick a | b as you like.":           "Pick a | b as you like.",
		"{{n}} orders.":                     "`9|'x'` orders.",
	} {
		res := &Result{Template: template, Figures: []Figure{{ID: "n", Display: "9|`x`"}}}
		if got := ChatText(res, 0); got != want {
			t.Errorf("%q:\n%s\nwant\n%s", template, got, want)
		}
	}
	long := "| Route |\n| --- |\n" + strings.Repeat("| North |\n", maxChatTableRows+2)
	if got := ChatText(&Result{Template: long}, 0); strings.Count(got, "North") != maxChatTableRows || !strings.Contains(got, "The run in Marmot has the rest") {
		t.Errorf("a long table: %s", got)
	}
}
