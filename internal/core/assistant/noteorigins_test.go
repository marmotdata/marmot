package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// noRows is what a query for names gives when it finds none.
const noRows = "# Query result: 0 row(s)\n\n| full_name |\n| --- |\n"

// outside is a model that may have only what is clean.
type outside struct{ judged }

func (outside) MayHave(ctx context.Context, id string, h sensitivity.Held) bool {
	return outsideOnly{}.MayHave(ctx, id, h)
}

func (o outside) MayGoOn(ctx context.Context, id string, h sensitivity.Held) bool {
	return o.MayHave(ctx, id, h)
}

// shopOf sets a harness up with customers with their names and towns, orders with their states and depots with their names, and gives what the gate knows of them. answers has what a statement gives, and one that is not in it gives a count of 0.
func shopOf(t *testing.T, h *harness, answers map[string]string, statements ...string) shelf {
	t.Helper()
	const at = "mrn://asset/table/postgresql/shop.public."
	tables := map[string][]string{"customers": {"full_name", "town"}, "orders": {"state"}, "depots": {"depot_name"}}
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
		gate[known.MRN], api["/api/v1/assets/"+table] = known, strings.Replace(assetJSON(t, table, table, "", "", schema), "{", `{"mrn":"`+known.MRN+`",`, 1)
	}
	api["/api/v1/query/sources/tools/tables"] = "[" + strings.Join(listed, ",") + "]"
	given := map[string]string{}
	for _, s := range statements {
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
	h.api.get = api
	h.svc.SetQueryLog(queries)
	var ran []string
	h.api.mcp = statementServer(&ran, given)
	return gate
}

// ranQueries is what the model reads of each statement of one reply over that shop, and how the gate judges it.
func ranQueries(t *testing.T, asks string, inside bool, answers map[string]string, statements ...string) (contents []string, classes []sensitivity.Class) {
	t.Helper()
	var asked []llm.ToolCall
	for i, s := range statements {
		asked = append(asked, call(fmt.Sprint("q", i), "query_data", queryIn{Source: "tools", Statement: s}))
	}
	h := newHarness(t, PlanLimits{}, calls(asked...), func(turn llm.Turn) *llm.Reply {
		for _, r := range turn.Results {
			contents = append(contents, r.Content)
		}
		return answer("Nothing was found.")
	}, answer("Nothing was found."), answer("Nothing was found."))
	gate := shopOf(t, h, answers, statements...)
	h.svc.models = judged{h.models, sensitivity.NewClassifier(gate)}
	if !inside {
		h.svc.models = outside{judged{h.models, sensitivity.NewClassifier(gate)}}
	}
	ask(t, h, "", asks)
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
		"nothing of another column shown before it":   {[]string{names, "SELECT count(*) AS n FROM orders WHERE state = 'late'"}, "Its values are listed by", sensitivity.Clean},
		"an earlier query, beside a look at a column": {[]string{"SELECT full_name FROM customers WHERE town = 'wexby'", "SELECT town, count(*) AS n FROM customers GROUP BY town"}, "Your earlier query", sensitivity.Sensitive},
	} {
		t.Run(name, func(t *testing.T) {
			contents, classes := ranQueries(t, "How many were there?", true, answers, c.statements...)
			last := len(contents) - 1
			assert.Contains(t, contents[last], c.says)
			assert.Equal(t, c.class, classes[last], contents[last])
		})
	}
}

// What a note says to run next is something the model may be given, and one that may have everything is told to read as before.
func TestANoteAdvisesNoQueryThatWouldBeHeldBack(t *testing.T) {
	const count = "SELECT count(*) AS n FROM "
	answers := map[string]string{
		count + "customers": resultOf("| n |", "| --- |", "| 40 |"),
		count + "orders":    resultOf("| n |", "| --- |", "| 90 |"),
		"SELECT customer_id, count(*) AS n FROM orders GROUP BY customer_id": resultOf("| customer_id | n |", "| --- | --- |", "| 4 | 3 |", "| 7 | 2 |", "| 9 | 1 |"),
		"SELECT depot_id, count(*) AS n FROM orders GROUP BY depot_id":       resultOf("| depot_id | n |", "| --- | --- |", "| 4 | 3 |", "| 7 | 2 |", "| 9 | 1 |"),
	}
	const plain = "How many were there?"
	for name, c := range map[string]struct {
		asked, statement string
		// outside and inside are what a model that may have only what is clean, and one that may have all, is told to read
		outside, inside string
	}{
		"names":                             {plain, count + "customers WHERE full_name = 'Quil'", "", "Its values are listed by SELECT full_name,"},
		"names left out":                    {plain, count + "customers WHERE full_name <> 'Quil'", "", "Its values are listed by SELECT full_name,"},
		"names like a word":                 {plain, count + "customers WHERE full_name LIKE '%Quil%'", "", "Its values are listed by SELECT full_name,"},
		"names in a join":                   {plain, count + "orders o JOIN customers c ON c.id = o.customer_id WHERE c.full_name = 'Quil'", "", "Its values are listed by SELECT full_name,"},
		"states":                            {plain, count + "orders WHERE state = 'late'", "Its values are listed by SELECT state,", "Its values are listed by SELECT state,"},
		"states in a join with the people":  {plain, count + "orders o JOIN customers c ON c.id = o.customer_id WHERE o.state = 'late'", "Its values are listed by SELECT state,", "Its values are listed by SELECT state,"},
		"a town nobody asked the query for": {"How many customers do we have in Hartle?", count + "customers", "The values of one are listed by a statement such as SELECT town,", "The values of one are listed by a statement such as SELECT full_name,"},
		"which customers":                   {"Which customers ordered most?", "SELECT customer_id, count(*) AS n FROM orders GROUP BY customer_id", "", "The table customers has their names in full_name"},
		"which depots":                      {"Which depots ordered most?", "SELECT depot_id, count(*) AS n FROM orders GROUP BY depot_id", "The table depots has their names in depot_name", "The table depots has their names in depot_name"},
	} {
		for may, advice := range map[string]string{"outside": c.outside, "inside": c.inside} {
			t.Run(name+" "+may, func(t *testing.T) {
				contents, _ := ranQueries(t, c.asked, may == "inside", answers, c.statement)
				for _, words := range []string{"Its values are listed by", "The values of one are listed by a statement such as", "has their names in"} {
					assert.Equal(t, strings.Contains(advice, words), strings.Contains(contents[0], words), contents[0])
				}
				assert.Contains(t, contents[0], advice)
			})
		}
	}
	contents, _ := ranQueries(t, plain, false, nil, count+"customers WHERE full_name = 'Quil'")
	assert.Contains(t, contents[0], "count the rows that hold part of the word with LIKE")
	contents, _ = ranQueries(t, "How many customers do we have in Hartle?", false, answers, count+"customers")
	assert.Contains(t, contents[0], "The values of customers.full_name may be sensitive.")
	assert.Contains(t, contents[0], "Do not list the values that may be sensitive.")
	contents, _ = ranQueries(t, plain, false, nil, "WITH o AS (SELECT * FROM orders) SELECT count(*) AS n FROM o WHERE state = 'late'")
	assert.NotContains(t, contents[0], "sensitive")
}

// goesOnInside is a model that may have only what is clean, before one that may have everything.
type goesOnInside struct{ outside }

func (goesOnInside) MayGoOn(context.Context, string, sensitivity.Held) bool { return true }

// The example of what to read is a column the model in use may read where there is one, though another could go on with the rest.
func TestAnExampleStaysWithTheModelInUse(t *testing.T) {
	const statement = "SELECT count(*) AS n FROM customers"
	h := newHarness(t, PlanLimits{}, calls(call("q", "query_data", queryIn{Source: "tools", Statement: statement})), func(turn llm.Turn) *llm.Reply {
		assert.Contains(t, turn.Results[0].Content, "such as SELECT town,")
		assert.NotContains(t, turn.Results[0].Content, "Do not list")
		return answer("There are 40.")
	}, answer("There are 40."), answer("There are 40."))
	gate := shopOf(t, h, map[string]string{statement: resultOf("| n |", "| --- |", "| 40 |")}, statement)
	h.svc.models = goesOnInside{outside{judged{h.models, sensitivity.NewClassifier(gate)}}}
	ask(t, h, "", "How many customers do we have in Hartle?")
	assert.GreaterOrEqual(t, len(h.models.opened[0].Said), 2)
}

// ruleOnly is the instance's settings with nothing in them but which model chats and where sensitive data may go.
type ruleOnly map[string]string

func (r ruleOnly) Get(_ context.Context, key string, dst any) (bool, error) {
	raw, ok := r[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal([]byte(raw), dst)
}

func (ruleOnly) Set(context.Context, string, any, string) error { return errors.New("not used") }

// changesAtOnce are tools whose change waits for nobody.
type changesAtOnce struct{ *fakeTools }

func (changesAtOnce) Call(context.Context, Caller, string, llm.ToolCall) (modelconn.Result, *Action) {
	return modelconn.Result{ToolResult: llm.ToolResult{Content: "restarted"}, From: byMarmot}, nil
}

// Where the rule has a model to go on with that may have the names, a note says to read them, and that model answers with them. The one outside never has them, and without such a model it answers with what it may have.
func TestANoteAdvisesNamesWhereAnotherModelGoesOnWithThem(t *testing.T) {
	const (
		byID   = "SELECT customer_id, count(*) AS n FROM orders GROUP BY customer_id"
		byName = "SELECT c.full_name, count(*) AS n FROM orders o JOIN customers c ON c.id = o.customer_id GROUP BY c.full_name"
	)
	answers := map[string]string{
		byID:   resultOf("| customer_id | n |", "| --- | --- |", "| 4 | 3 |", "| 7 | 2 |", "| 9 | 1 |"),
		byName: resultOf("| full_name | n |", "| --- | --- |", "| Ana Quill | 3 |", "| Luis Marsh | 2 |", "| Eva Thorne | 1 |"),
	}
	query := func(s string) *llm.Reply {
		return calls(call("q", "query_data", queryIn{Source: "tools", Statement: s}))
	}
	for name, c := range map[string]struct {
		behind         string
		change, goesOn bool
	}{"one inside": {"near", false, true}, "one inside, and a change in the same reply": {"near", true, false}, "another outside": {"far", false, false}, "none": {"", false, false}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{})
			h.svc.WithTools(changesAtOnce{&fakeTools{}})
			gate := shopOf(t, h, answers, byID, byName)
			advised := false
			models := map[string]*llmtest.Recorder{
				"first": {ModelName: "first", Answer: func(r llmtest.Request) (*llm.Reply, error) {
					if len(r.Turn.Results) == 0 {
						q := query(byID)
						if c.change {
							q.Calls = append(q.Calls, call("c", "restart_container", map[string]any{"name": "web"}))
						}
						return q, nil
					}
					if advised = advised || strings.Contains(r.Turn.Results[0].Content, "The table customers has their names in full_name"); advised {
						return query(byName), nil
					}
					return answer("Customer 4 ordered most, 3 times."), nil
				}},
				"near": {ModelName: "near", Answer: llmtest.Script(query(byName), answer("Ana Quill ordered most, 3 times."))},
				"far":  {ModelName: "far"},
			}
			svc := modelconn.NewService(h.svc.store.db, ruleOnly{modelconn.SettingsKey: `{"chat_model_id":"first"}`, modelconn.SensitiveDataKey: `{"continue_on":"` + c.behind + `"}`}, nil)
			svc.SetClassifier(sensitivity.NewClassifier(gate))
			for id, at := range map[string]modelconn.Location{"first": modelconn.LocationExternal, "far": modelconn.LocationExternal, "near": modelconn.LocationLocal} {
				m := models[id]
				require.NoError(t, svc.AddProvided(modelconn.Provided{Connection: modelconn.Connection{ID: id, Name: id, Location: at, ContextTokens: 200_000}, Build: func(modelconn.Purpose) (llm.ChatModel, error) { return m, nil }}))
			}
			h.svc.models = svc
			e, _, replies := ask(t, h, "", "Which customers ordered most?")
			assert.Empty(t, errorCodes(e))
			assert.Equal(t, c.goesOn, advised)
			assert.Empty(t, models["first"].Find("Ana Quill"))
			assert.Empty(t, models["far"].Requests())
			says := map[bool]string{true: "Ana Quill ordered most", false: "Customer 4 ordered most"}[c.goesOn]
			assert.Contains(t, strings.Join(replies, "\n"), says)
		})
	}
}
