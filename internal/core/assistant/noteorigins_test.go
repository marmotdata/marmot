package assistant

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// noRows is what a query for names gives when it finds none.
const noRows = "# Query result: 0 row(s)\n\n| full_name |\n| --- |\n"

// ranQueries is what the model reads of each statement of one reply, over a table of customers with their names and towns and one of orders with their states, and how the gate judges it. answers has what a statement gives, and one that is not in it gives a count of 0.
func ranQueries(t *testing.T, answers map[string]string, statements ...string) (contents []string, classes []sensitivity.Class) {
	t.Helper()
	const at = "mrn://asset/table/postgresql/shop.public."
	tables := map[string][]string{"customers": {"full_name", "town"}, "orders": {"state"}}
	gate, api, queries := shelf{}, map[string]string{}, &queryLog{}
	var listed []string
	for table, columns := range tables {
		listed = append(listed, fmt.Sprintf(`{"asset_id":%q,"name":%q}`, table, table))
		known := &sensitivity.Asset{MRN: at + table, Name: table, Columns: []sensitivity.Column{{Name: "id"}}}
		schema := []map[string]any{{"column_name": "id", "data_type": "integer"}}
		for _, c := range columns {
			known.Columns = append(known.Columns, sensitivity.Column{Name: c})
			schema = append(schema, map[string]any{"column_name": c, "data_type": "text"})
		}
		gate[known.MRN], api["/api/v1/assets/"+table] = known, assetJSON(t, table, table, "", "", schema)
	}
	api["/api/v1/query/sources/tools/tables"] = "[" + strings.Join(listed, ",") + "]"
	given := map[string]string{}
	var asked []llm.ToolCall
	for i, s := range statements {
		asked = append(asked, call(fmt.Sprint("q", i), "query_data", queryIn{Source: "tools", Statement: s}))
		q := &dataquery.Query{Statement: s}
		for table := range tables {
			if strings.Contains(s, " "+table) {
				q.ReferencedMRNs = append(q.ReferencedMRNs, at+table)
			}
		}
		queries.list = append(queries.list, q)
		given[s] = answers[s]
		if given[s] == "" {
			given[s] = resultOf("| n |", "| --- |", "| 0 |")
		}
	}
	h := newHarness(t, PlanLimits{}, calls(asked...), func(turn llm.Turn) *llm.Reply {
		for _, r := range turn.Results {
			contents = append(contents, r.Content)
		}
		return answer("Nothing was found.")
	}, answer("Nothing was found."), answer("Nothing was found."))
	h.api.get = api
	h.svc.models = judged{h.models, sensitivity.NewClassifier(gate)}
	h.svc.SetQueryLog(queries)
	var ran []string
	h.api.mcp = statementServer(&ran, given)
	ask(t, h, "", "How many were there?")
	for _, r := range h.models.opened[0].Said[1].Results {
		classes = append(classes, sensitivity.NewClassifier(gate).Classify(t.Context(), r.From).Class)
	}
	require.Len(t, contents, len(statements))
	return contents, classes
}

// A note that repeats something of an earlier result is judged as that result is, and one that repeats nothing of it is not.
func TestANoteIsJudgedAsTheResultsItRepeats(t *testing.T) {
	const names, states = "SELECT full_name FROM customers", "SELECT state, count(*) AS n FROM orders GROUP BY state"
	answers := map[string]string{
		names:  resultOf("| full_name |", "| --- |", "| Ana Quill |", "| Luis Marsh |", "| Eva Thorne |"),
		states: resultOf("| state | n |", "| --- | --- |", "| open | 4 |", "| sent | 9 |", "| lost | 2 |"),
		"SELECT full_name FROM customers WHERE full_name = 'Eva Thorne'": resultOf("| full_name |", "| --- |", "| Eva Thorne |"),
		"SELECT full_name FROM customers WHERE town = 'wexby'":           noRows,
		"SELECT town, count(*) AS n FROM customers GROUP BY town":        resultOf("| town | n |", "| --- | --- |", "| Wexby | 4 |", "| Hartle | 9 |", "| Dunmoor | 2 |"),
	}
	const byName, byState = "SELECT count(*) AS n FROM customers WHERE full_name = 'ana quill'", "SELECT count(*) AS n FROM orders WHERE state = 'Open'"
	for name, c := range map[string]struct {
		statements []string
		says       string
		class      sensitivity.Class
	}{
		"a name an earlier result showed":             {[]string{names, byName}, "'Ana Quill'", sensitivity.Sensitive},
		"a name that a pattern is near":               {[]string{names, "SELECT count(*) AS n FROM customers WHERE full_name LIKE '%AnaQuill%'"}, "'Ana Quill'", sensitivity.Sensitive},
		"a name an earlier condition found":           {[]string{"SELECT full_name FROM customers WHERE full_name = 'Eva Thorne'", "SELECT count(*) AS n FROM customers WHERE full_name = 'eva-thorne'"}, "'Eva Thorne'", sensitivity.Sensitive},
		"a name shown two results before":             {[]string{names, states, byName}, "'Ana Quill'", sensitivity.Sensitive},
		"a state an earlier result showed":            {[]string{states, byState}, "'open'", sensitivity.Clean},
		"a state, after a result with names":          {[]string{names, states, byState}, "'open'", sensitivity.Clean},
		"no note at all, after a result with names":   {[]string{names, "SELECT count(*) AS n FROM orders"}, "", sensitivity.Clean},
		"nothing of another column shown before it":   {[]string{names, "SELECT count(*) AS n FROM orders WHERE state = 'late'"}, "Read its values with", sensitivity.Clean},
		"an earlier query, beside a look at a column": {[]string{"SELECT full_name FROM customers WHERE town = 'wexby'", "SELECT town, count(*) AS n FROM customers GROUP BY town"}, "Your earlier query", sensitivity.Sensitive},
	} {
		t.Run(name, func(t *testing.T) {
			contents, classes := ranQueries(t, answers, c.statements...)
			last := len(contents) - 1
			assert.Contains(t, contents[last], c.says)
			assert.Equal(t, c.class, classes[last], contents[last])
		})
	}
}

// What a note says to run next is something the model may be given.
func TestANoteAdvisesNoQueryThatWouldBeHeldBack(t *testing.T) {
	const advice = "Read its values with"
	for name, c := range map[string]struct {
		statement string
		advised   bool
	}{
		"names":                              {"SELECT count(*) AS n FROM customers WHERE full_name = 'Quil'", false},
		"names left out":                     {"SELECT count(*) AS n FROM customers WHERE full_name <> 'Quil'", false},
		"names like a word":                  {"SELECT count(*) AS n FROM customers WHERE full_name LIKE '%Quil%'", false},
		"names in a join":                    {"SELECT count(*) AS n FROM orders o JOIN customers c ON c.id = o.id WHERE c.full_name = 'Quil'", false},
		"states":                             {"SELECT count(*) AS n FROM orders WHERE state = 'late'", true},
		"states in a join with the people":   {"SELECT count(*) AS n FROM orders o JOIN customers c ON c.id = o.id WHERE o.state = 'late'", true},
		"names, where the result names some": {"SELECT full_name FROM customers WHERE full_name = 'Quil'", true},
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string]string{"SELECT full_name FROM customers WHERE full_name = 'Quil'": noRows}
			contents, _ := ranQueries(t, answers, c.statement)
			assert.Equal(t, c.advised, strings.Contains(contents[0], advice), contents[0])
			if name == "names" {
				assert.Contains(t, contents[0], "count the rows that hold part of the word with LIKE")
			}
		})
	}
}
