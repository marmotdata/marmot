package assistant

import (
	"slices"
	"strings"
	"testing"
)

// Odd cells come through to the card and the model as the source gave them, and each column of days is put right in its own column.
func TestOddCellsReadTheSameOnTheCardAndInTheText(t *testing.T) {
	const text = "# Query result: 3 row(s)\n\n| filled_at | week | note | note |\n| --- | --- | --- | --- |\n" +
		"| 2026-06-01T01:00:00+01:00 | 2026-06-01T01:00:00+01:00 | Lime \\| Clover |  |\n" +
		"| 2026-06-08T13:30:00+01:00 | 2026-06-08T01:00:00+01:00 | back\\slash\\ | **n**: 5 |\n" +
		"| 2026-06-09T09:00:00+01:00 |  | \\| --- \\| | 12 more rows not shown to keep this answer readable |\n" +
		"\nColumns with NULL, shown as an empty cell: `week`, `note`\n"
	q, ok := readResult(text)
	if !ok || !q.whole {
		t.Fatalf("read %v, whole %v", ok, q.whole)
	}
	q.wholeDays()
	want := [][]string{
		{"2026-06-01T01:00:00+01:00", "2026-06-01", "Lime | Clover", ""},
		{"2026-06-08T13:30:00+01:00", "2026-06-08", "back\\slash\\", "**n**: 5"},
		{"2026-06-09T09:00:00+01:00", "", "| --- |", "12 more rows not shown to keep this answer readable"},
	}
	if got := q.card("tools", "").Rows; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("rows = %q", got)
	}
	shown := strings.NewReplacer("| 2026-06-01T01:00:00+01:00 | Lime", "| 2026-06-01 | Lime", "2026-06-08T01:00:00+01:00", "2026-06-08").Replace(text)
	if got := q.text(cardDisplay{}); got != shown {
		t.Errorf("text =\n%s\nwant\n%s", got, shown)
	}
	if null, blank := q.empty("week"); !null || blank {
		t.Errorf("week: null %v, blank %v", null, blank)
	}
}

// The line above the table and the table give a single value alike, whatever its column is called.
func TestASingleValueReadsTheSameTwice(t *testing.T) {
	for _, name := range []string{"n", "", "sum(price) \\| total", "**b**"} {
		q, _ := readResult("# Query result: 1 row(s)\n\n**" + name + "**: 894.3611111\n\n| " + name + " |\n| --- |\n| 894.3611111 |\n")
		card := q.card("tools", "")
		card.Format = "number"
		if got := q.text(card.display()); strings.Count(got, "894.361\n")+strings.Count(got, "894.361 |") != 2 {
			t.Errorf("%q: %s", name, got)
		}
	}
	// No columns and no rows
	q, ok := readResult("# Query result: 0 row(s)\n\n\n_Recorded._")
	if card := q.card("tools", ""); !ok || card.Columns == nil || card.Rows == nil || q.text(cardDisplay{}) != "# Query result: 0 row(s)\n\n\n_Recorded._" {
		t.Errorf("empty = %+v", card)
	}
}
