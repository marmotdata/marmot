package assistant

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// queryResult is a query_data result as rows. Every MCP client reads the result as text, and that text is all a past turn keeps of it, so it is read into rows here and nowhere else.
type queryResult struct {
	lines []string
	// single is the line that gives a result's only value before its table, and first the table's first row, or 0 for none
	single, first int
	count         int
	truncated     bool
	columns       []string
	rows          [][]string
	// whole is set when rows is every row the query returned
	whole bool
	// nulls and blanks name the columns whose empty cells are NULL and an empty text
	nulls, blanks string
}

// readResult reads a query_data result: a heading with the row count and a markdown table. ok is false for anything else, such as a refusal.
func readResult(text string) (q *queryResult, ok bool) {
	q = &queryResult{lines: strings.Split(text, "\n")}
	head, ok := strings.CutPrefix(strings.TrimSpace(q.lines[0]), "# Query result: ")
	if !ok {
		return q, false
	}
	count, rest, _ := strings.Cut(head, " ")
	n, err := strconv.Atoi(count)
	if err != nil {
		return q, false
	}
	q.count, q.truncated = n, strings.Contains(rest, "truncated")
	row := func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "|") }
	start := slices.IndexFunc(q.lines, row)
	if start < 0 {
		start = len(q.lines)
	}
	q.single = max(0, slices.IndexFunc(q.lines[:start], singleFigure.MatchString))
	table := q.lines[start:]
	if end := slices.IndexFunc(table, func(line string) bool { return !row(line) }); end >= 0 {
		table = table[:end]
	}
	for i, line := range table {
		switch cells := splitCells(strings.TrimSpace(line)); i {
		case 0:
			q.columns = cells
		case 1: // the line under the header
		default:
			q.rows = append(q.rows, cells)
		}
	}
	q.first = start + 2
	more := false
	for _, line := range q.lines[start+len(table):] {
		if columns, ok := strings.CutPrefix(line, "Columns with NULL, shown as an empty cell: "); ok {
			q.nulls = columns
		} else if columns, ok := strings.CutPrefix(line, "Columns with empty text, shown as an empty cell: "); ok {
			q.blanks = columns
		}
		more = more || strings.Contains(line, "more rows not shown to keep this answer readable")
	}
	q.whole = !q.truncated && !more && len(q.rows) == n
	return q, true
}

// nothingIn reports whether a query_data result has no figure in it, see tablefacts.Nothing.
func nothingIn(text string) bool {
	q, ok := readResult(text)
	if !ok || !q.whole {
		return false
	}
	rows := make([][]any, len(q.rows))
	for i, row := range q.rows {
		for _, cell := range row {
			rows[i] = append(rows[i], cell)
		}
	}
	return tablefacts.Nothing(rows)
}

// splitCells splits one markdown table row on the pipes that are not escaped, and unescapes and trims what is left.
func splitCells(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(line[i])
		}
	}
	return append(cells, strings.TrimSpace(cell.String()))
}

// column is the name of a row's cell, or empty when the table names none.
func (q *queryResult) column(c int) string {
	if c < len(q.columns) {
		return q.columns[c]
	}
	return ""
}

// empty is what the result says the empty cells of a column are, NULL or an empty text. Both are set for a column with some of each, and neither when it does not say.
func (q *queryResult) empty(column string) (null, text bool) {
	name := "`" + strings.ReplaceAll(column, "`", "'") + "`"
	return strings.Contains(q.nulls, name), strings.Contains(q.blanks, name)
}

// wholeDays writes columns of days as days. A source gives DATE_TRUNC('week', ...) as midnight UTC, and a server in another time zone writes that as 01:00+01:00 for the summer half of the year, which reads as a time on the card and to the model.
func (q *queryResult) wholeDays() {
	for c := range q.columns {
		days, shifted := map[int]string{}, false
		for i, row := range q.rows {
			if c >= len(row) || row[c] == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, row[c])
			if err != nil || !at.UTC().Equal(at.UTC().Truncate(24*time.Hour)) {
				shifted = false
				break
			}
			_, offset := at.Zone()
			shifted = shifted || offset != 0
			days[i] = at.UTC().Format(time.DateOnly)
		}
		if shifted {
			for i, day := range days {
				q.rows[i][c] = day
			}
		}
	}
}

// text is the result as the model reads it, with each figure shown as the card shows it: money to the cent, 929.3999999999999 as 929.4, 1.5e+06 as 1500000 and noise as 0. gpt-oss repeated the noise to the person as the answer, and told $141.35 where the card showed $141.34.
func (q *queryResult) text(d cardDisplay) string {
	lines := slices.Clone(q.lines)
	scales := map[int]float64{}
	for _, row := range q.rows {
		for c, cell := range row {
			if v, ok := cellNumber(cell); ok {
				scales[c] = max(scales[c], math.Abs(v))
			}
		}
	}
	for r, row := range q.rows {
		cells := make([]string, len(row))
		for c, cell := range row {
			shown := figureAs(cell, scales[c], d.money(q.column(c), cell))
			if _, ok := cellNumber(cell); ok && q.single > 0 {
				lines[q.single] = singleFigure.ReplaceAllString(lines[q.single], "${1}") + shown
			}
			cells[c] = strings.ReplaceAll(shown, "|", "\\|")
		}
		lines[q.first+r] = "| " + strings.Join(cells, " | ") + " |"
	}
	return strings.Join(lines, "\n")
}
