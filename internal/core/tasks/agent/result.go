package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Bounds on a submitted result.
const (
	maxSummaryRunes = 8000
	// maxSummaryWords keeps a result readable at a glance; the prompt asks for under 80
	maxSummaryWords = 150
	maxLabelRunes   = 160
	maxFigures      = 60
	maxTables       = 6
	maxTableRows    = 50
	maxTableColumns = 20
	maxValueRunes   = 300
	// maxProblems is how many faults a refusal names, more than a result that can be put right has.
	maxProblems = 40
)

// Result is what a run produced. Summary is the text with every value
// substituted; Template is the same text before substitution, so a reader
// can show each value next to where it came from.
type Result struct {
	// Outcome is how the agent says the task went: completed, partial,
	// not_completed, declined or, for one that reports to a channel, nothing_found.
	Outcome  string        `json:"outcome"`
	Summary  string        `json:"summary"`
	Template string        `json:"template"`
	Figures  []Figure      `json:"figures"`
	Tables   []Table       `json:"tables"`
	Queries  []QuerySource `json:"queries"`
	// Knowledge is the knowledge entries the run read in full, so a reader
	// can see which of the organisation's definitions the answer rests on.
	Knowledge []KnowledgeUsed `json:"knowledge,omitempty"`
	// UnknownChanges is the changes the run asked for and was never told the outcome of, because Marmot lost the answer. The page of each says how it stands now.
	UnknownChanges []UnknownChange `json:"unknown_changes,omitempty"`
} // @name TaskResult

// UnknownChange is a change a run asked for without learning what became of it.
type UnknownChange struct {
	// ID is the change's, by which its page and the API find it.
	ID     string `json:"id"`
	Action string `json:"action"`
	Source string `json:"source"`
} // @name TaskUnknownChange

// KnowledgeUsed is a knowledge entry a run read.
type KnowledgeUsed struct {
	// ID is the entry's asset id, which the knowledge pages link by.
	ID    string `json:"id"`
	MRN   string `json:"mrn"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
} // @name TaskKnowledgeUsed

// Figure is one value in a result and the query cell it was read from.
type Figure struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Value   any    `json:"value"`
	Display string `json:"display"`
	QueryID string `json:"query_id"`
	Query   string `json:"query"`
	Row     int    `json:"row"`
	Column  string `json:"column"`
} // @name TaskResultFigure

// Table is a query result shown whole in a result.
type Table struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	QueryID   string   `json:"query_id"`
	Query     string   `json:"query"`
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"`
} // @name TaskResultTable

// QuerySource is a query a result draws on.
type QuerySource struct {
	Query     string `json:"query"`
	QueryID   string `json:"query_id"`
	Source    string `json:"source"`
	Statement string `json:"statement"`
} // @name TaskResultQuery

// Outcomes the agent reports with its result.
const (
	OutcomeCompleted    = "completed"
	OutcomePartial      = "partial"
	OutcomeNotCompleted = "not_completed"
	OutcomeDeclined     = "declined"
	// OutcomeNothingFound is a task done with nothing to tell the channel its agent reports to. Only a run with Config.Quiet may hand it in, and only with nothing but words.
	OutcomeNothingFound = "nothing_found"
)

const badOutcome = "outcome must be completed, partial, not_completed or declined"

// Unwritten is the result of a run that asked for changes and ended before it wrote one. asked is how they stand, in Marmot's own words from the record of them.
func Unwritten(asked string) *Result {
	text := escapeText(asked) + " The agent stopped before it wrote a result."
	return &Result{Outcome: OutcomePartial, Summary: text, Template: text, Figures: []Figure{}, Tables: []Table{}, Queries: []QuerySource{}}
}

// escapeText keeps text that quotes a plugin inert in the result's markdown.
func escapeText(s string) string { return valueEscaper.Replace(s) }

// submission is the input of the submit_result tool.
type submission struct {
	Outcome string            `json:"outcome"`
	Summary string            `json:"summary"`
	Figures []submittedFigure `json:"figures"`
	Tables  []submittedTable  `json:"tables"`
}

type submittedFigure struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Query    string `json:"query"`
	Row      int    `json:"row"`
	Column   string `json:"column"`
	Decimals *int   `json:"decimals"`
}

type submittedTable struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Query   string   `json:"query"`
	Columns []string `json:"columns"`
}

// ranQuery is a query this run made, kept so a result can cite its cells.
type ranQuery struct {
	handle    string
	id        string
	source    string
	statement string
	columns   []string
	rows      [][]any
}

var (
	idPattern          = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	placeholderPattern = regexp.MustCompile(`\{\{\s*(table:)?\s*([A-Za-z0-9_]+)\s*\}\}`)
	anyBracePattern    = regexp.MustCompile(`\{\{[^}]*\}\}`)
)

// rejection is a result the harness refuses, with the reasons phrased for
// the model so it can correct the submission.
type rejection struct {
	problems []string
}

func (r *rejection) add(format string, args ...any) {
	if len(r.problems) < maxProblems {
		r.problems = append(r.problems, fmt.Sprintf(format, args...))
	}
}

func (r *rejection) Error() string {
	return "result refused: " + strings.Join(r.problems, "; ")
}

// buildResult checks a submission against the queries the run made and
// renders it. allowed holds text whose numbers the model may repeat: the
// task itself, the date, and the statements it ran (for identifiers).
// definedIDs says which figure or table ids a submission did define, for a
// refusal that names one it did not.
func definedIDs[T any](what string, defined map[string]*T) string {
	if len(defined) == 0 {
		return "you defined no " + what
	}
	ids := make([]string, 0, len(defined))
	for id := range defined {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return "your " + what + " are: " + strings.Join(ids, ", ")
}

// unescapeBreaks turns the two characters `\n`, which some models write in
// place of a line break, into the break. Only a summary with no real break
// is changed, so a literal backslash-n in laid-out text stays as written.
func unescapeBreaks(s string) string {
	if strings.Contains(s, "\n") {
		return s
	}
	return strings.ReplaceAll(s, `\n`, "\n")
}

// inputProblem says what is wrong with a submission in the terms of the
// tool's own fields, not the decoder's: "figures.column must be text, not a
// number" rather than a Go struct path the model never saw.
func inputProblem(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		field := fieldIndex.ReplaceAllString(typeErr.Field, "[$1]")
		hint := ""
		switch fieldIndex.ReplaceAllString(typeErr.Field, "") {
		case "figures.column":
			hint = ` Use the column's name from the query result, such as "total_sold".`
		case "figures.row":
			hint = " Use the row's number, counting from 1."
		}
		return fmt.Sprintf("%s must be %s, not %s.%s", field, kindOf(typeErr.Type.Kind()), typeErr.Value, hint)
	}
	return fmt.Sprintf("the input is not valid JSON for submit_result: %v", err)
}

// fieldIndex is a list index in a decoder's field path, as in figures.0.column.
var fieldIndex = regexp.MustCompile(`\.(\d+)`)

func kindOf(k reflect.Kind) string {
	switch k {
	case reflect.String:
		return "text"
	case reflect.Int, reflect.Int64, reflect.Int32, reflect.Float64:
		return "a number"
	case reflect.Slice:
		return "a list"
	case reflect.Struct, reflect.Map:
		return "an object"
	}
	return k.String()
}

func buildResult(raw json.RawMessage, queries map[string]*ranQuery, allowed *allowedNumbers) (*Result, *rejection) {
	rej := &rejection{}
	var sub submission
	if err := json.Unmarshal(looseSubmission(raw), &sub); err != nil {
		rej.add("%s", inputProblem(err))
		// One field of the wrong kind leaves the rest to check, so its other faults are named with it
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) || typeErr.Field == "" {
			return nil, rej
		}
	}
	sub.Summary = unescapeBreaks(strings.TrimSpace(sub.Summary))
	if sub.Summary == "" {
		rej.add("summary is empty")
		return nil, rej
	}
	if utf8.RuneCountInString(sub.Summary) > maxSummaryRunes {
		rej.add("summary is longer than %d characters", maxSummaryRunes)
	} else if n := len(strings.Fields(sub.Summary)); n > maxSummaryWords {
		rej.add("summary is %d words, more than %d: keep what the reader needs to act on, under 80 words", n, maxSummaryWords)
	}
	if len(sub.Figures) > maxFigures {
		rej.add("more than %d figures: show rows with a table instead", maxFigures)
		return nil, rej
	}
	if len(sub.Tables) > maxTables {
		rej.add("more than %d tables", maxTables)
		return nil, rej
	}

	switch sub.Outcome {
	case OutcomeCompleted, OutcomePartial, OutcomeNotCompleted, OutcomeDeclined, OutcomeNothingFound:
	default:
		rej.add("%s", badOutcome)
	}

	res := &Result{Outcome: sub.Outcome, Figures: []Figure{}, Tables: []Table{}, Queries: []QuerySource{}}
	figures := make(map[string]*Figure, len(sub.Figures))
	tables := make(map[string]*Table, len(sub.Tables))
	cited := map[string]bool{}
	// Ids of figures refused for a problem of their own: a placeholder naming one is already explained, so it is not reported again as undefined
	refused := map[string]bool{}

	for _, f := range sub.Figures {
		// An entry left empty that the summary does not use is nothing at all
		if strings.TrimSpace(f.Query) == "" && strings.TrimSpace(f.Column) == "" && !uses(sub.Summary, f.ID) {
			continue
		}
		fig, ok := resolveFigure(f, queries, rej)
		if !ok {
			refused[strings.TrimSpace(f.ID)] = true
			continue
		}
		if figures[fig.ID] != nil || tables[fig.ID] != nil {
			rej.add("id %q is used twice", fig.ID)
			continue
		}
		res.Figures = append(res.Figures, *fig)
		figures[fig.ID] = fig
		cited[fig.Query] = true
		checkNumbers(rej, allowed, "the label of figure "+fig.ID, fig.Label)
	}
	for _, t := range sub.Tables {
		if strings.TrimSpace(t.Query) == "" && !uses(sub.Summary, t.ID) {
			continue
		}
		tab, ok := resolveTable(t, queries, rej)
		if !ok {
			continue
		}
		if figures[tab.ID] != nil || tables[tab.ID] != nil {
			rej.add("id %q is used twice", tab.ID)
			continue
		}
		res.Tables = append(res.Tables, *tab)
		tables[tab.ID] = tab
		cited[tab.Query] = true
		checkNumbers(rej, allowed, "the title of table "+tab.ID, tab.Title)
	}

	// The reader would be told that something is "null". Asked for once: a model that has nothing better to say of it may leave it, and the text then says there is no value.
	for _, f := range res.Figures {
		if f.Value == nil && !allowed.noValue && uses(sub.Summary, f.ID) {
			rej.add("figure %s "+emptyCell+" (%s, row %d, column %s), so it has no value: put the query right if it should have one, such as with COALESCE or a wider filter, or take the figure out and say in words what there is no value for", f.ID, f.Query, f.Row, f.Column)
		}
	}

	// Markup and links go first, so the checks below see the text as it
	// will be delivered: removing a tag cannot join two halves of a number
	// or of a placeholder afterwards.
	template := cleanTemplate(sub.Summary)

	// Every placeholder must name something defined; whatever is left once
	// placeholders are taken out is the model's own text. A refusal names
	// the ids that do exist, so a near miss can be fixed in one more try.
	for _, m := range placeholderPattern.FindAllStringSubmatch(template, -1) {
		isTable, id := m[1] != "", m[2]
		switch {
		case isTable && tables[id] == nil:
			rej.add("summary uses {{table:%s}} but no table has that id; %s", id, definedIDs("tables", tables))
		case !isTable && figures[id] == nil && !refused[id]:
			rej.add("summary uses {{%s}} but no figure has that id; %s", id, definedIDs("figures", figures))
		}
	}
	own := placeholderPattern.ReplaceAllString(template, " ")
	if anyBracePattern.MatchString(own) {
		rej.add("summary has a malformed placeholder: write a figure as {{its_id}} and a table as {{table:its_id}}")
	}
	checkNumbers(rej, allowed, "summary", own)

	if len(rej.problems) > 0 {
		return nil, rej
	}

	template = placeTables(plainTimes(template), res.Tables)
	asMoney(template, figures)
	asLess(template, figures)
	for i := range res.Figures {
		res.Figures[i].Display = figures[res.Figures[i].ID].Display
	}
	res.Template = template
	res.deliver()

	for _, q := range sortedQueries(queries) {
		if cited[q.handle] {
			res.Queries = append(res.Queries, QuerySource{Query: q.handle, QueryID: q.id, Source: q.source, Statement: q.statement})
		}
	}
	return res, nil
}

// placeTables adds the tables a text defines and never places at its end. It often says "in the table below", and the reader would find none. An empty one, or a single value, adds nothing.
func placeTables(template string, tables []Table) string {
	for _, t := range tables {
		if !strings.Contains(placeholders(template), "{{table:"+t.ID+"}}") && (len(t.Rows) > 1 || len(t.Rows) == 1 && len(t.Columns) > 1) {
			template = strings.TrimRight(template, " \n") + "\n\n{{table:" + t.ID + "}}"
		}
	}
	return template
}

// placeholders are those of a text, written one way.
func placeholders(text string) string {
	var b strings.Builder
	for _, m := range placeholderPattern.FindAllStringSubmatch(text, -1) {
		b.WriteString("{{" + m[1] + m[2] + "}}")
	}
	return b.String()
}

// uses reports whether a summary shows the figure or table with an id.
func uses(summary, id string) bool {
	for _, m := range placeholderPattern.FindAllStringSubmatch(summary, -1) {
		if m[2] == id {
			return true
		}
	}
	return false
}

// whereNamed is the last query with a column that a figure is named after, when the figure leaves out its query or column. It is only told to the model, which has to send it: the place of a figure is never filled in.
func whereNamed(f submittedFigure, queries map[string]*ranQuery) *ranQuery {
	query, column := strings.TrimSpace(f.Query), strings.TrimSpace(f.Column)
	if query != "" && column != "" {
		return nil
	}
	made := sortedQueries(queries)
	for i := len(made) - 1; i >= 0; i-- {
		if q := made[i]; (query == "" || q.handle == query) && columnIndex(q.columns, cmp.Or(column, f.ID)) >= 0 {
			return q
		}
	}
	return nil
}

// resolveFigure reads the cell a figure points at. Every fault it has is named at once.
func resolveFigure(f submittedFigure, queries map[string]*ranQuery, rej *rejection) (*Figure, bool) {
	before := len(rej.problems)
	if !idPattern.MatchString(f.ID) {
		rej.add("figure id %q is not valid: use lower case letters, digits and underscores, starting with a letter", f.ID)
	}
	label := fit(strings.TrimSpace(f.Label))
	if label == "" && f.ID != "" {
		label = labelFrom(f.ID)
	}
	q, col := queries[strings.TrimSpace(f.Query)], -1
	if at := whereNamed(f, queries); at != nil {
		row := "the row number, counted from 1"
		if len(at.rows) == 1 {
			row = "1"
		}
		rej.add("figure %s leaves out where it stands. %s has a column of that name: if that is the one, send the figure as {\"id\": %q, \"query\": %q, \"row\": %s, \"column\": %q}", f.ID, at.handle, f.ID, at.handle, row, at.columns[columnIndex(at.columns, cmp.Or(strings.TrimSpace(f.Column), f.ID))])
	} else if q == nil {
		rej.add("figure %s cites query %q, which this run did not make", f.ID, f.Query)
	} else {
		if f.Row < 1 || f.Row > len(q.rows) {
			rej.add("figure %s cites row %d of %s, which returned %d rows (rows count from 1)", f.ID, f.Row, q.handle, len(q.rows))
		}
		if col = columnIndex(q.columns, f.Column); col < 0 {
			rej.add("figure %s cites column %q, which %s does not have (columns: %s)", f.ID, f.Column, q.handle, strings.Join(q.columns, ", "))
		}
	}
	if f.Decimals != nil && (*f.Decimals < 0 || *f.Decimals > 6) {
		f.Decimals = nil
	}
	if len(rej.problems) > before {
		return nil, false
	}
	value := q.rows[f.Row-1][col]
	display := displayValue(value, f.Decimals)
	if value == nil {
		display = "no value"
	}
	return &Figure{
		ID:      f.ID,
		Label:   cleanProse(label),
		Value:   value,
		Display: display,
		QueryID: q.id,
		Query:   q.handle,
		Row:     f.Row,
		Column:  q.columns[col],
	}, true
}

func resolveTable(t submittedTable, queries map[string]*ranQuery, rej *rejection) (*Table, bool) {
	before := len(rej.problems)
	if !idPattern.MatchString(t.ID) {
		rej.add("table id %q is not valid: use lower case letters, digits and underscores, starting with a letter", t.ID)
	}
	title := fit(strings.TrimSpace(t.Title))
	q := queries[strings.TrimSpace(t.Query)]
	if made := sortedQueries(queries); q == nil && strings.TrimSpace(t.Query) == "" && len(made) > 0 {
		// The query with the most rows stands in the example, as the one a table is most likely for
		example := slices.MaxFunc(made, func(a, b *ranQuery) int { return len(a.rows) - len(b.rows) })
		rej.add("table %s leaves out which query's rows it shows: if it is %s, with %d row(s), send the table as {\"id\": %q, \"query\": %q}", t.ID, example.handle, len(example.rows), t.ID, example.handle)
		return nil, false
	}
	if q == nil {
		rej.add("table %s cites query %q, which this run did not make", t.ID, t.Query)
		return nil, false
	}
	indexes := make([]int, 0, len(q.columns))
	if len(t.Columns) == 0 {
		for i := range q.columns {
			indexes = append(indexes, i)
		}
	}
	for _, name := range t.Columns {
		i := columnIndex(q.columns, name)
		if i < 0 {
			rej.add("table %s names column %q, which %s does not have (columns: %s)", t.ID, name, q.handle, strings.Join(q.columns, ", "))
			continue
		}
		indexes = append(indexes, i)
	}
	if len(indexes) > maxTableColumns {
		rej.add("table %s has more than %d columns: name the ones to show in columns", t.ID, maxTableColumns)
	}
	if len(rej.problems) > before {
		return nil, false
	}
	tab := &Table{ID: t.ID, Title: cleanProse(title), QueryID: q.id, Query: q.handle, Rows: [][]any{}}
	for _, i := range indexes {
		tab.Columns = append(tab.Columns, q.columns[i])
	}
	for n, row := range q.rows {
		if n == maxTableRows {
			tab.Truncated = true
			break
		}
		out := make([]any, 0, len(indexes))
		for _, i := range indexes {
			out = append(out, row[i])
		}
		tab.Rows = append(tab.Rows, out)
	}
	return tab, true
}

// columnIndex finds a column by exact name, then by a case-insensitive
// match when exactly one column matches that way.
func columnIndex(columns []string, name string) int {
	name = strings.TrimSpace(name)
	found := -1
	for i, c := range columns {
		if c == name {
			return i
		}
		if strings.EqualFold(c, name) {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}

func sortedQueries(queries map[string]*ranQuery) []*ranQuery {
	out := make([]*ranQuery, 0, len(queries))
	for i := 1; i <= len(queries); i++ {
		if q := queries["q"+strconv.Itoa(i)]; q != nil {
			out = append(out, q)
		}
	}
	return out
}

// displayValue formats a cell for the result text. decimals, when set,
// rounds a numeric value; nothing else about a value is ever changed.
func displayValue(v any, decimals *int) string {
	var s string
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		if at, ok := parseTime(x); ok {
			return displayTime(at)
		}
		s = x
	case []byte:
		s = string(x)
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return formatFloat(x, decimals)
	case float32:
		return formatFloat(float64(x), decimals)
	case json.Number:
		s = x.String()
	case time.Time:
		return displayTime(x)
	case fmt.Stringer:
		s = x.String()
	default:
		s = fmt.Sprint(x)
	}
	if decimals != nil {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return formatFloat(f, decimals)
		}
	} else if longFraction.MatchString(s) {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return formatFloat(f, nil)
		}
	}
	return truncateRunes(s, maxValueRunes)
}

// parseTime reads a cell that is a whole RFC 3339 time, as drivers hand over dates and timestamps.
func parseTime(s string) (time.Time, bool) {
	if len(s) < len("2006-01-02T15:04:05Z") || len(s) > len(time.RFC3339Nano)+5 || s[10] != 'T' {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, s)
	return at, err == nil
}

func isTime(s string) bool { _, ok := parseTime(s); return ok }

// displayTime writes a time the way a person reads it: midnight UTC as its date alone, which is how a date column arrives, and any other to the minute.
func displayTime(at time.Time) string {
	at = at.UTC()
	switch {
	case at.Equal(at.Truncate(24 * time.Hour)):
		return at.Format(time.DateOnly)
	case at.Second() == 0 && at.Nanosecond() == 0:
		return at.Format("2006-01-02 15:04 UTC")
	}
	return at.Format("2006-01-02 15:04:05 UTC")
}

// writtenTime finds an RFC 3339 time in UTC in prose, also with the hyphens and spaces that some models put in one.
var writtenTime = regexp.MustCompile(`\b(\d{4})[-\x{2010}\x{2011}](\d\d)[-\x{2010}\x{2011}](\d\d)(?:[ \x{A0}\x{2009}\x{202F}]?T|[ \x{A0}\x{2009}\x{202F}])(\d\d:\d\d:\d\d(?:\.\d+)?)[ \x{A0}\x{2009}\x{202F}]?Z\b`)

// plainTimes writes the times the model copied into its text the way displayTime does.
func plainTimes(text string) string {
	return writtenTime.ReplaceAllStringFunc(text, func(s string) string {
		m := writtenTime.FindStringSubmatch(s)
		at, ok := parseTime(m[1] + "-" + m[2] + "-" + m[3] + "T" + m[4] + "Z")
		if !ok {
			return s
		}
		return displayTime(at)
	})
}

// moneyFigure finds a figure with a currency sign in front of it.
var moneyFigure = regexp.MustCompile(`[$£€]\s?\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)

// asMoney writes an amount with a currency sign in front of it to two decimals, unless it is whole or the model asked for none.
func asMoney(template string, figures map[string]*Figure) {
	for _, m := range moneyFigure.FindAllStringSubmatch(template, -1) {
		f := figures[m[1]]
		if f == nil || !strings.Contains(f.Display, ".") {
			continue
		}
		two := 2
		f.Display = displayValue(f.Value, &two)
	}
}

// lessFigure finds a figure the words after it, or right before it, already say is less.
var lessFigure = regexp.MustCompile(`(?i)\{\{\s*([A-Za-z0-9_]+)\s*\}\}%?(?: [a-z]+){0,2} (?:less|fewer|lower|below|down)\b|\b(?:decline|decrease|drop|fall|reduction|down|fell|dropped|decreased)(?: (?:of|by))? \{\{\s*([A-Za-z0-9_]+)\s*\}\}`)

// asLess takes the minus sign off a figure that is said to be less, which would otherwise say it twice: "-20 fewer than last week".
func asLess(template string, figures map[string]*Figure) {
	for _, m := range lessFigure.FindAllStringSubmatch(template, -1) {
		if f := figures[m[1]+m[2]]; f != nil && len(f.Display) > 1 && f.Display[0] == '-' && f.Display[1] >= '0' && f.Display[1] <= '9' {
			f.Display = f.Display[1:]
		}
	}
}

func formatFloat(f float64, decimals *int) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	if decimals != nil {
		return strconv.FormatFloat(f, 'f', *decimals, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !longFraction.MatchString(s) {
		return s
	}
	if math.Abs(f) >= 1 {
		return strconv.FormatFloat(f, 'f', 2, 64)
	}
	short, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 3, 64), 64) //nolint:errcheck // it was a number before it was rounded
	return strconv.FormatFloat(short, 'f', -1, 64)
}

// longFraction is a number with ten decimals or more, which is what a division leaves and nobody measured. No coordinate or rate is given with as many.
var longFraction = regexp.MustCompile(`^-?\d+\.\d{10,}$`)

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "..."
}

// renderTable writes a table as GitHub-flavoured markdown.
func renderTable(t *Table) string {
	var b strings.Builder
	if t.Title != "" {
		b.WriteString("**" + escapeValue(t.Title) + "**\n\n")
	}
	b.WriteString("|")
	for _, c := range t.Columns {
		b.WriteString(" " + escapeValue(c) + " |")
	}
	b.WriteString("\n|")
	for range t.Columns {
		b.WriteString(" --- |")
	}
	for _, row := range t.Rows {
		b.WriteString("\n|")
		for _, cell := range row {
			b.WriteString(" " + escapeValue(displayValue(cell, nil)) + " |")
		}
	}
	if t.Truncated {
		fmt.Fprintf(&b, "\n\nFirst %d rows shown.", len(t.Rows))
	}
	return b.String()
}

// allowedNumbers is the set of numbers and identifiers the model may write
// itself, because they were given to it by the task's author or the
// harness and not read from data.
type allowedNumbers struct {
	numbers map[string]bool
	words   map[string]bool
	// ids are ids of this run's own records, whose digits say how much of nothing.
	ids []string
	// names are the text cells of the run's queries that have letters and digits in them, such as "Store 12", in lower case.
	names map[string]bool
	// dates are the days the run is to count, however they are written.
	dates []*regexp.Regexp
	// spelled are the numbers the author wrote in words, as digits.
	spelled map[string]bool
	// noValue is set once the model was told that a figure has no value.
	noValue bool
}

// emptyCell is how a refusal starts to say that a figure has no value.
const emptyCell = "points at an empty cell"

// maxNameRunes is the longest text cell that counts as a name. A longer one is a description, whose numbers are figures.
const maxNameRunes = 80

// addName lets the text write out a cell that names something. Only the whole of it is allowed, so its number alone still has to be a figure.
func (a *allowedNumbers) addName(cell any) {
	s, ok := cell.(string)
	if !ok || utf8.RuneCountInString(s) > maxNameRunes || !hasLetter([]rune(s)) || !strings.ContainsFunc(s, unicode.IsDigit) || isTime(s) {
		return
	}
	if name := plainWords(s); name != "" {
		if a.names == nil {
			a.names = map[string]bool{}
		}
		a.names[name] = true
	}
}

// plainWords is text in lower case with single spaces and plain hyphens, since a model may write a name with other ones.
func plainWords(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\u2010", "-", "\u2011", "-").Replace(strings.ToLower(s))), " ")
}

// withoutNames is line with each allowed name that stands in it as whole words taken out, the longest first.
func (a *allowedNumbers) withoutNames(line string) string {
	text := plainWords(line)
	var found []string
	for name := range a.names {
		if strings.Contains(text, name) {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return line
	}
	slices.SortFunc(found, func(x, y string) int { return cmp.Or(len(y)-len(x), strings.Compare(x, y)) })
	for _, name := range found {
		var b strings.Builder
		rest, before := text, ' '
		for {
			i := strings.Index(rest, name)
			if i < 0 {
				b.WriteString(rest)
				break
			}
			if i > 0 {
				before, _ = utf8.DecodeLastRuneInString(rest[:i])
			}
			end := i + len(name)
			if isWordRune(before) || continues(rest[end:]) {
				_, n := utf8.DecodeRuneInString(rest[i:])
				b.WriteString(rest[:i+n])
				before, _ = utf8.DecodeRuneInString(rest[i:])
				rest = rest[i+n:]
				continue
			}
			b.WriteString(rest[:i] + " ")
			before, rest = ' ', rest[end:]
		}
		text = b.String()
	}
	return text
}

// continues reports whether text goes on with the word or number before it, as ".5" does after "Store 1".
func continues(text string) bool {
	r := []rune(text)
	return len(r) > 0 && (isWordRune(r[0]) || len(r) > 1 && isNumberSeparator(r[0]) && unicode.IsDigit(r[1]))
}

// addID lets the text name a record by its id. Only the id written whole is allowed, not a number that is part of it.
func (a *allowedNumbers) addID(id string) {
	if len(id) >= 8 {
		a.ids = append(a.ids, id)
	}
}

// newAllowedNumbers collects the numeric tokens, the digit-bearing words
// and the numbers written in words of the given trusted texts.
func newAllowedNumbers(trusted ...string) *allowedNumbers {
	a := &allowedNumbers{numbers: map[string]bool{}, words: map[string]bool{}}
	for _, text := range trusted {
		a.addSpelled(text)
		a.addIdentifiers(text)
		for _, tok := range numericTokens(text) {
			a.numbers[tok.digits] = true
		}
	}
	return a
}

// addTrusted allows every number and identifier in text, which the run read from a source the answer cites, such as a knowledge entry.
func (a *allowedNumbers) addTrusted(text string) {
	a.addIdentifiers(text)
	for _, tok := range numericTokens(text) {
		a.numbers[tok.digits] = true
	}
}

// addIdentifiers allows the digit-bearing words of text (table names such
// as orders_2024) without allowing its bare numbers.
func (a *allowedNumbers) addIdentifiers(text string) {
	for _, tok := range numericTokens(text) {
		if tok.word != "" {
			a.words[strings.ToLower(tok.word)] = true
		}
	}
}

// numericToken is a run of digits found in text. word is the identifier
// it is part of when it is glued to letters on its left (q1, orders_2024).
type numericToken struct {
	text   string
	digits string
	word   string
}

// numericTokens finds every run of digits in text, with the separators
// inside it. List markers at the start of a line are skipped.
func numericTokens(text string) []numericToken {
	var out []numericToken
	r := []rune(text)
	for i := 0; i < len(r); i++ {
		if !unicode.IsDigit(r[i]) {
			continue
		}
		start := i
		for i < len(r) && (unicode.IsDigit(r[i]) || (isNumberSeparator(r[i]) && i+1 < len(r) && unicode.IsDigit(r[i+1]))) {
			i++
		}
		tok := numericToken{text: string(r[start:i])}
		tok.digits = strings.Map(func(c rune) rune {
			if unicode.IsDigit(c) {
				return c
			}
			return -1
		}, tok.text)

		// A word reaches left over letters, digits and underscores.
		ws := start
		for ws > 0 && isWordRune(r[ws-1]) {
			ws--
		}
		if ws < start && hasLetter(r[ws:start]) {
			we := i
			for we < len(r) && isWordRune(r[we]) {
				we++
			}
			tok.word = string(r[ws:we])
		}
		if tok.word == "" && isListMarker(r, start, i) {
			i--
			continue
		}
		out = append(out, tok)
		i--
	}
	return out
}

func isNumberSeparator(c rune) bool { return c == '.' || c == ',' }

func isWordRune(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

func hasLetter(r []rune) bool {
	for _, c := range r {
		if unicode.IsLetter(c) || c == '_' {
			return true
		}
	}
	return false
}

// isListMarker reports whether the digits at r[start:end] are a list
// number: first thing on the line, at most three digits, then '.' or ')'
// and a space.
func isListMarker(r []rune, start, end int) bool {
	if end-start > 3 || end+1 >= len(r) {
		return false
	}
	if (r[end] != '.' && r[end] != ')') || r[end+1] != ' ' {
		return false
	}
	for j := start - 1; j >= 0 && r[j] != '\n'; j-- {
		if r[j] != ' ' && r[j] != '\t' {
			return false
		}
	}
	return true
}

// checkNumbers refuses every number in text that the model wrote itself.
//
// A number passes when the task's author wrote the same number, or when
// it is part of an identifier: glued to letters and at most three digits
// long (q1, Q3, sha256, p99), or a word the task or one of the run's
// statements contains (orders_2024), or part of a name that a query cell
// holds, written whole ("Store 12"). Everything else has to be a figure.
func checkNumbers(rej *rejection, allowed *allowedNumbers, where, text string) {
	for _, id := range allowed.ids {
		// Some models write the hyphens of an id as ones that do not break
		for _, hyphen := range []string{"-", "\u2010", "\u2011"} {
			text = strings.ReplaceAll(text, strings.ReplaceAll(id, "-", hyphen), " ")
		}
	}
	if len(allowed.names) > 0 {
		lines := strings.Split(text, "\n")
		for i := range lines {
			lines[i] = allowed.withoutNames(lines[i])
		}
		text = strings.Join(lines, "\n")
	}
	for _, date := range allowed.dates {
		text = date.ReplaceAllString(text, " ")
	}
	var bad []string
	seen := map[string]bool{}
	for _, tok := range numericTokens(text) {
		if allowed.numbers[tok.digits] || tok.word == "" && allowed.spelled[tok.text] {
			continue
		}
		show := tok.text
		if tok.word != "" {
			if utf8.RuneCountInString(tok.digits) <= 3 && tok.digits == tok.text {
				continue
			}
			if allowed.words[strings.ToLower(tok.word)] {
				continue
			}
			show = tok.word
		}
		if !seen[show] {
			seen[show] = true
			bad = append(bad, show)
		}
	}
	if len(bad) == 0 {
		return
	}
	if len(bad) > 8 {
		bad = append(bad[:8], "...")
	}
	rej.add("%s contains numbers that are not figures (%s): cite each as a figure from a query cell, use the number exactly as a knowledge entry you read with read_knowledge gives it, or leave it out", where, strings.Join(bad, ", "))
}

var (
	imagePattern = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	linkPattern  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// destPattern is what a link's label leaves behind when it holds brackets of its own. refPattern is a definition of where a label leads, on a line of its own or in a list, when that can be an address: "[ERROR]: failed" is a line of a log.
	destPattern  = regexp.MustCompile(`\]\([^)]*[/\\:&][^)]*\)`)
	refPattern   = regexp.MustCompile(`(?im)^((?:[\s>*+-]|\d+[.)])*\[[^\]]+\]:\s*)<?(?:(?:mailto|javascript|data|tel):|\S*[/\\]{2}|\S*&#?\w+;)\S*`)
	urlPattern   = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*:(?:\\*/|\\+u002f){2}` + restOfLink)
	wwwPattern   = regexp.MustCompile(`(?i)(?:\b|_)www\.[a-z0-9]` + restOfLink)
	autoPattern  = regexp.MustCompile(`<[^<>\s]*[:@][^<>\s]*>`)
	blankPattern = regexp.MustCompile(`\n{3,}`)
)

// restOfLink is a link after its scheme, up to a space, a quote or a bracket that it did not open itself, as one in .../Foo_(bar) is.
const restOfLink = `(?:[^\s<>"()\[\]]|\([^\s<>"()]*\)|\[[^\s<>"\[\]]*\])*`

// withoutLink is what stands for a link: a sign that ends it and belongs to the sentence around it stays.
func withoutLink(link string) string {
	return "[link removed]" + link[len(strings.TrimRight(link, ".,;:!?'\\")):]
}

// startsJSON is how JSON that holds anything begins, whole or cut.
var startsJSON = regexp.MustCompile(`^\s*(?:\{\s*(?:["}]|$)|\[\s*(?:["{\[\]\d-]|true|false|null|$))`)

// sanitizePayload is sanitizeText for a request's body, which is mostly JSON: each string is read by itself, so a link or a sign that looks like markup takes nothing of the next field with it. A string may hold JSON of its own, as what a queue passes on does. The body may be cut in the middle of a string or be no JSON at all, and what is left between the strings is read the same way.
func sanitizePayload(s string) string {
	if !startsJSON.MatchString(s) {
		return sanitizeText(s)
	}
	if strings.Contains(jsonString.ReplaceAllString(s, ""), "<") {
		// JSON has none outside its strings, so this is markup whose quotes look like them. A cut string may hold one, and loses little by it.
		s = sanitizeText(s)
	}
	var b strings.Builder
	at := 0
	for _, m := range jsonString.FindAllStringIndex(s, -1) {
		b.WriteString(sanitizeText(s[at:m[0]]))
		quoted := s[m[0]:m[1]]
		var text string
		if json.Unmarshal([]byte(quoted), &text) != nil {
			quoted = `"` + sanitizeText(quoted[1:len(quoted)-1]) + `"`
		} else if safe := sanitizePayload(text); safe != text {
			quoted = quote(safe)
		}
		b.WriteString(quoted)
		at = m[1]
	}
	b.WriteString(sanitizeText(s[at:]))
	return b.String()
}

// quote is a string in JSON with &, < and > as they are.
func quote(s string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// withoutTags is text without what stands between angle brackets, in brackets inside brackets too.
func withoutTags(s string) string {
	var out []byte
	var open []int
	for i := range len(s) {
		switch {
		case s[i] == '<':
			open = append(open, len(out))
		case s[i] == '>' && len(open) > 0:
			out, open = out[:open[len(open)-1]], open[:len(open)-1]
			continue
		}
		out = append(out, s[i])
	}
	return string(out)
}

// sanitizeText takes links, images and markup out of text the model
// wrote. The agent has no reason to produce a link, and a link is the one
// thing in a delivered result that could carry data somewhere else when a
// reader follows it.
func sanitizeText(s string) string {
	s = strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' {
			return c
		}
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	// Taking one thing out can join the halves of another or leave a link's other half, so repeat until nothing changes. No text a person writes has labels in labels this deep, and past that no label leads anywhere.
	for pass := 0; ; pass++ {
		before := s
		if pass >= 20 {
			s = strings.ReplaceAll(s, "](", "] (")
		}
		s = imagePattern.ReplaceAllString(s, "$1")
		s = linkPattern.ReplaceAllString(s, "$1")
		s = destPattern.ReplaceAllString(s, "]")
		s = refPattern.ReplaceAllString(s, "${1}[link removed]")
		s = autoPattern.ReplaceAllString(s, "[link removed]")
		s = urlPattern.ReplaceAllStringFunc(s, withoutLink)
		s = wwwPattern.ReplaceAllStringFunc(s, withoutLink)
		s = withoutTags(s)
		if s == before {
			return s
		}
	}
}

var valueEscaper = strings.NewReplacer(
	"\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]",
	"<", "\\<", ">", "\\>", "|", "\\|", "!", "\\!", "#", "\\#",
	"\r", " ", "\n", " ", "\t", " ", "://", ":\\//",
)

// escapeValue makes a value read from data inert in markdown: it cannot
// open a link, an image, markup or a table cell, and a URL in it is not
// one a chat client will turn into a link.
func escapeValue(s string) string {
	s = strings.Map(func(c rune) rune {
		if c == '\n' || c == '\r' || c == '\t' {
			return c
		}
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	return valueEscaper.Replace(truncateRunes(s, maxValueRunes))
}

func collapseBlankLines(s string) string {
	return blankPattern.ReplaceAllString(s, "\n\n")
}
