package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// judged is a Models whose sessions judge what a query read by a catalogue, as the gate does.
type judged struct {
	*connected
	sensitivity.Classifier
}

type judgedSession struct {
	modelconn.Session
	by sensitivity.Classifier
}

func (s judgedSession) Classify(ctx context.Context, o sensitivity.Origin) sensitivity.Held {
	return s.by.Classify(ctx, o)
}

func (j judged) Open(ctx context.Context, o modelconn.Opening) (modelconn.Session, error) {
	s, err := j.connected.Open(ctx, o)
	return judgedSession{s, j.Classifier}, err
}

// shelf is a catalogue of tables by their MRNs.
type shelf map[string]*sensitivity.Asset

func (s shelf) Asset(_ context.Context, mrn string) (*sensitivity.Asset, error) { return s[mrn], nil }

// statementServer answers each statement with its own text and notes which were run.
func statementServer(ran *[]string, answers map[string]string) http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in queryIn) (*mcpsdk.CallToolResult, any, error) {
			*ran = append(*ran, in.Statement)
			text, ok := answers[in.Statement]
			return &mcpsdk.CallToolResult{IsError: !ok, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

// A filter on a word its column never holds finds nothing. What the column holds is said beside that, unless it is something the gate would hold back from a model that asked only for a count, and with where it came from.
func TestAFilterThatFindsNothingIsToldWhatItsColumnHolds(t *testing.T) {
	const loans, members, scratch = "mrn://table/postgresql/loans", "mrn://table/postgresql/members", "mrn://table/postgresql/scratch"
	catalogue := func() shelf {
		return shelf{
			loans:   {MRN: loans, Name: "loans", Columns: []sensitivity.Column{{Name: "loan_id"}, {Name: "condition"}, {Name: "lent_to"}}},
			members: {MRN: members, Name: "members", Tags: []string{"PII"}, Columns: []sensitivity.Column{{Name: "member_id"}, {Name: "holder"}}},
		}
	}
	marked := func(s shelf) { s[loans].Marked = []sensitivity.Column{{Name: "lent_to", Labels: []string{"pii"}}} }
	look := func(column, table string) string {
		return "SELECT " + column + ", count(*) FROM " + table + " GROUP BY " + column
	}
	for name, c := range map[string]struct {
		statement string
		read      []string
		// look is the statement that lists the column, values what it holds and lookRead what the log says it read
		look     string
		values   []string
		lookRead []string
		mark     func(shelf)
		ran      bool
		told     bool
	}{
		"a column anyone may read":            {statement: "SELECT count(*) AS n FROM loans WHERE condition = 'mislaid'", read: []string{loans}, look: look("condition", "loans"), values: []string{"LOST", "WORN"}, lookRead: []string{loans}, ran: true, told: true},
		"a marked column":                     {statement: "SELECT count(*) AS n FROM loans WHERE lent_to = 'x'", read: []string{loans}, look: look("lent_to", "loans"), values: []string{"Ada Marsh"}, lookRead: []string{loans}, mark: marked},
		"a tagged table that is joined":       {statement: "SELECT count(*) AS n FROM loans l JOIN members m ON m.member_id = l.loan_id WHERE m.holder = 'x'", read: []string{loans, members}, look: look("holder", "members"), values: []string{"Ada Marsh"}, lookRead: []string{members}},
		"a view of a tagged table":            {statement: "SELECT count(*) AS n FROM lent WHERE holder = 'x'", read: []string{loans}, look: look("holder", "lent"), values: []string{"Ada Marsh"}, lookRead: []string{loans, members}},
		"a view of a table not in the log":    {statement: "SELECT count(*) AS n FROM lent WHERE holder = 'x'", read: []string{loans}, look: look("holder", "lent"), values: []string{"Ada Marsh"}, lookRead: []string{loans, scratch}},
		"a look the log does not hold":        {statement: "SELECT count(*) AS n FROM loans WHERE condition = 'mislaid'", read: []string{loans}, look: look("condition", "loans"), values: []string{"LOST"}, ran: true},
		"email addresses":                     {statement: "SELECT count(*) AS n FROM loans WHERE condition = 'mislaid'", read: []string{loans}, look: look("condition", "loans"), values: []string{"ada@example.com"}, lookRead: []string{loans}, ran: true},
		"nothing says which tables it read":   {statement: "SELECT count(*) AS n FROM loans WHERE condition = 'mislaid'", look: look("condition", "loans"), values: []string{"LOST"}, lookRead: []string{loans}},
		"a table whose columns are not known": {statement: "SELECT count(*) AS n FROM scratch WHERE who = 'x'", read: []string{loans}, look: look("who", "scratch"), values: []string{"Ada Marsh"}, lookRead: []string{loans}},
	} {
		t.Run(name, func(t *testing.T) {
			var told string
			h := newHarness(t, PlanLimits{},
				calls(call("q1", "query_data", queryIn{Source: "tools", Statement: c.statement})),
				func(turn llm.Turn) *llm.Reply {
					told = turn.Results[0].Content
					return answer("Nothing was found by that name.")
				},
				answer("Nothing was found by that name."),
			)
			shelf := catalogue()
			if c.mark != nil {
				c.mark(shelf)
			}
			h.api.get = map[string]string{}
			var tables []map[string]string
			for table, columns := range map[string][]string{"loans": {"condition", "lent_to"}, "members": {"holder"}, "lent": {"holder"}, "scratch": nil} {
				tables = append(tables, map[string]string{"asset_id": table, "name": table})
				var list []map[string]any
				for _, column := range columns {
					list = append(list, map[string]any{"column_name": column, "data_type": "text"})
				}
				h.api.get["/api/v1/assets/"+table] = assetJSON(t, table, table, "", "", list)
			}
			listed, err := json.Marshal(tables)
			if err != nil {
				t.Fatal(err)
			}
			h.api.get["/api/v1/query/sources/tools/tables"] = string(listed)
			h.svc.models = judged{h.models, sensitivity.NewClassifier(shelf)}
			h.svc.SetQueryLog(&queryLog{list: []*dataquery.Query{{Statement: c.statement, ReferencedMRNs: c.read}, {Statement: c.look, ReferencedMRNs: c.lookRead}}})
			rows := []string{"|  | 12 |"}
			for _, v := range c.values {
				rows = append(rows, "| "+v+" | 7 |")
			}
			var ran []string
			h.api.mcp = statementServer(&ran, map[string]string{c.statement: resultOf("| n |", "| --- |", "| 0 |"), c.look: resultOf("| value | count |", "| --- | --- |", rows...) + "\nColumns with NULL, shown as an empty cell: `value`\n"})
			ask(t, h, "", "How many were there?")

			want := []string{c.statement}
			if c.ran {
				want = append(want, c.look)
			}
			if !slices.Equal(ran, want) {
				t.Errorf("ran %q, want %q", ran, want)
			}
			if !c.told {
				if !strings.Contains(told, "it found nothing") && c.look != look("who", "scratch") {
					t.Errorf("the model was not told to look:\n%s", told)
				}
				for _, v := range c.values {
					if strings.Contains(told, v) {
						t.Errorf("the model was told %q:\n%s", v, told)
					}
				}
				return
			}
			for _, w := range []string{"condition never holds 'mislaid'", "It holds 'LOST', 'WORN', and 12 rows have no value."} {
				if !strings.Contains(told, w) {
					t.Errorf("the model was not told %q:\n%s", w, told)
				}
			}
			// A result kept back beside a change that waits is judged again when it is sent
			from := h.models.opened[0].Said[1].Results[0].From
			shelf[loans].Marked = []sensitivity.Column{{Name: "condition", Labels: []string{"pii"}}}
			if got := sensitivity.NewClassifier(shelf).Classify(t.Context(), from); got.Class != sensitivity.Sensitive {
				t.Errorf("the values are %v once their column is marked: %+v", got.Class, from)
			}
		})
	}
}

// The second of two results repeats what the look for the first showed, so it is judged as the first is once the column is marked.
func TestAValueSaidAgainKeepsWhereItCameFrom(t *testing.T) {
	const loans, look = "mrn://table/postgresql/loans", "SELECT condition, count(*) FROM loans GROUP BY condition"
	statements := []string{"SELECT count(*) AS n FROM loans WHERE condition = 'mislaid'", "SELECT count(*) AS n FROM loans WHERE condition = 'gone'"}
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "tools", Statement: statements[0]}), call("q2", "query_data", queryIn{Source: "tools", Statement: statements[1]})),
		answer("Nothing was found by that name."), answer("Nothing was found by that name."))
	h.api.get = map[string]string{
		"/api/v1/query/sources/tools/tables": `[{"asset_id":"loans","name":"loans"}]`,
		"/api/v1/assets/loans":               assetJSON(t, "loans", "loans", "", "", []map[string]any{{"column_name": "condition", "data_type": "text"}}),
	}
	catalogue := shelf{loans: {MRN: loans, Name: "loans", Columns: []sensitivity.Column{{Name: "condition"}}}}
	h.svc.models = judged{h.models, sensitivity.NewClassifier(catalogue)}
	log := &queryLog{}
	for _, s := range append(statements, look) {
		log.list = append(log.list, &dataquery.Query{Statement: s, ReferencedMRNs: []string{loans}})
	}
	h.svc.SetQueryLog(log)
	var ran []string
	none := resultOf("| n |", "| --- |", "| 0 |")
	h.api.mcp = statementServer(&ran, map[string]string{statements[0]: none, statements[1]: none, look: resultOf("| condition | count |", "| --- | --- |", "| LOST | 7 |")})
	ask(t, h, "", "How many were there?")
	if len(ran) != 3 {
		t.Errorf("ran %q", ran)
	}
	catalogue[loans].Marked = []sensitivity.Column{{Name: "condition", Labels: []string{"pii"}}}
	for i, r := range h.models.opened[0].Said[1].Results {
		if !strings.Contains(r.Content, "It holds 'LOST'") {
			t.Errorf("result %d does not say what the column holds:\n%s", i, r.Content)
		}
		if got := sensitivity.NewClassifier(catalogue).Classify(t.Context(), r.From); got.Class != sensitivity.Sensitive {
			t.Errorf("result %d is %v once the column is marked: %+v", i, got.Class, r.From)
		}
	}
}

// What a look shows is said only where it is certain. Each of these found nothing for another reason, or was not seen whole.
func TestALookAtAColumnSaysNothingFalse(t *testing.T) {
	many := make([]string, 600)
	for i := range many {
		many[i] = fmt.Sprintf("T-%03d", i)
	}
	twoSchemas := libraryTables()
	for _, schema := range []string{"north", "south"} {
		loans := *twoSchemas.assets["loans"]
		twoSchemas.assets[schema] = &loans
		twoSchemas.ids["name tools\x00"+schema+"\x00loans"] = schema
	}
	const cut = ", truncated at the row limit"
	for name, c := range map[string]struct {
		statements []string
		head       string
		values     map[string][]string
		never      []string
		says       string
	}{
		"another condition is why": {statements: []string{"SELECT count(*) AS n FROM loans WHERE condition = 'LOST' AND lent_on = '2031-01-01'"}, values: map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"LOST", "WORN"}}, never: []string{"holds", "found nothing"}},
		"a table of the same name in another schema": {
			statements: []string{"SELECT count(*) AS n FROM north.loans WHERE condition = 'lost'", "SELECT count(*) AS n FROM south.loans WHERE condition = 'gone' AND lent_on = '2031-01-01'"},
			values:     map[string][]string{"SELECT condition, count(*) FROM north.loans GROUP BY condition": {"LST"}, "SELECT condition, count(*) FROM south.loans GROUP BY condition": {"gone"}}, never: []string{"never holds 'gone'"},
		},
		"more values than are kept": {statements: []string{"SELECT count(*) AS n FROM tools WHERE tool_name = 'T-550' AND branch_id = 9"}, values: map[string][]string{"SELECT tool_name, count(*) FROM tools GROUP BY tool_name": many}, never: []string{"never holds", "Read its values"}, says: "too many values to list"},
		"a list that was cut short": {statements: []string{"SELECT count(*) AS n FROM tools WHERE tool_name = 'Belt Sander' AND branch_id = 9"}, head: cut, values: map[string][]string{"SELECT tool_name, count(*) FROM tools GROUP BY tool_name": {"Belt-Sander", "Drill"}}, never: []string{"never holds", "finds nothing"}, says: "It holds 'Belt-Sander'"},
		"a quoted name":             {statements: []string{`SELECT count(*) AS n FROM loans WHERE "condition" = 'mislaid'`}, values: map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"reader"}}, never: []string{"reader"}},
		"a WITH after a comment":    {statements: []string{"-- open ones\nWITH loans AS (SELECT upper(state) AS condition FROM old_loans) SELECT count(*) AS n FROM loans WHERE condition = 'GONE'"}, values: map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds"}},
		"a WITH after a look at the table": {
			statements: []string{"SELECT count(*) AS n FROM loans WHERE condition = 'gone'", "WITH loans AS (SELECT upper(state) AS condition FROM old_loans) SELECT count(*) AS n FROM loans WHERE condition = 'LENT' AND lent_on = '2031-01-01'"},
			values:     map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds 'LENT'"},
		},
		"the same with its columns named": {
			statements: []string{"SELECT count(*) AS n FROM loans WHERE condition = 'gone'", "WITH loans (condition) AS (SELECT upper(state) FROM old_loans) SELECT count(*) AS n FROM loans WHERE condition = 'LENT'"},
			values:     map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds 'LENT'"},
		},
		"the same with its name quoted": {
			statements: []string{"SELECT count(*) AS n FROM loans WHERE condition = 'gone'", `WITH "loans" /* old */ AS (SELECT upper(state) AS condition FROM old_loans) SELECT count(*) AS n FROM loans WHERE condition = 'LENT'`},
			values:     map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds 'LENT'"},
		},
		"a column kept apart by its quotes": {
			statements: []string{"SELECT count(*) AS n FROM loans WHERE condition = 'gone'", `SELECT count(*) AS n FROM loans WHERE "Condition" = 'LENT'`},
			values:     map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds 'LENT'"}, says: `Its values are listed by SELECT "Condition", count(*) FROM loans GROUP BY "Condition"`,
		},
		"a value that differs by its accents": {
			statements: []string{"SELECT count(*) AS n FROM loans WHERE lower(condition) = 'prete' AND lent_on = '2031-01-01'"},
			values:     map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"Prêté"}}, never: []string{"never holds"}, says: "was not seen to hold 'prete'",
		},
		"the same table in another database": {
			statements: []string{"SELECT count(*) AS n FROM test.public.loans WHERE condition = 'gone'", "SELECT count(*) AS n FROM prod.public.loans WHERE condition = 'LENT' AND lent_on = '2031-01-01'"},
			values:     map[string][]string{"SELECT condition, count(*) FROM test.public.loans GROUP BY condition": {"worn"}, "SELECT condition, count(*) FROM prod.public.loans GROUP BY condition": {"LENT"}}, never: []string{"never holds 'LENT'"},
		},
		"a WITH named as a table is": {statements: []string{"WITH loans AS (SELECT upper(state) AS condition FROM old_loans) SELECT count(*) AS n FROM loans WHERE condition = 'GONE'"}, values: map[string][]string{"SELECT condition, count(*) FROM loans GROUP BY condition": {"worn"}}, never: []string{"never holds"}},
	} {
		t.Run(name, func(t *testing.T) {
			rows := &turnRows{tables: twoSchemas, read: &evidence{}, look: func(_, statement, _ string) *queryResult {
				listed := c.values[statement]
				return rowsOf(fmt.Sprintf("# Query result: %d row(s)%s\n\n| value | count |\n| --- | --- |\n| %s | 3 |\n", len(listed), c.head, strings.Join(listed, " | 3 |\n| ")))
			}}
			var note string
			for _, statement := range c.statements {
				q := rowsOf("# Query result: 1 row(s)\n\n| n |\n| --- |\n| 0 |\n")
				note = whole(rows.readQuery(t.Context(), nil, q.card("tools", statement), statement, q))
			}
			for _, w := range c.never {
				if strings.Contains(note, w) {
					t.Errorf("it says %q:\n%s", w, note)
				}
			}
			if !strings.Contains(note, c.says) {
				t.Errorf("it does not say %q:\n%s", c.says, note)
			}
		})
	}
}

// A turn lists a few columns by itself and no more, each once.
func TestATurnListsFewColumnsByItself(t *testing.T) {
	var ran []string
	rows := &turnRows{tables: libraryTables(), read: &evidence{}, look: func(_, statement, _ string) *queryResult {
		ran = append(ran, statement)
		return nil
	}}
	for _, column := range []string{"condition", "insurer", "grade", "condition"} {
		statement := "SELECT count(*) AS n FROM loans WHERE " + column + " = 'zz'"
		q := rowsOf("# Query result: 1 row(s)\n\n| n |\n| --- |\n| 0 |\n")
		rows.readQuery(t.Context(), nil, q.card("tools", statement), statement, q)
	}
	if len(ran) != maxLooks {
		t.Errorf("listed %q", ran)
	}
}
