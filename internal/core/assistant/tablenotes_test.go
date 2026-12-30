package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// assetJSON is an asset as the API answers it, with a comment in its metadata and its columns as one JSON list, as ClickHouse's plugin stores them.
func assetJSON(t *testing.T, id, name, description, comment string, columns []map[string]any) string {
	t.Helper()
	cols, err := json.Marshal(columns)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(map[string]any{
		"id": id, "name": name, "description": description,
		"metadata": map[string]any{"comment": comment, "engine": "ReplacingMergeTree"},
		"schema":   map[string]string{"columns": string(cols)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(a)
}

func resolvePath(mrn string) string {
	return "/api/v1/mrn/resolve?" + url.Values{"mrn": {mrn}}.Encode()
}

// queryServer is a catalogue whose query_data answers each call with the next of answers, as an error when it starts with "error:".
func queryServer(answers ...string) http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	n := 0
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			text := answers[min(n, len(answers)-1)]
			n++
			msg, isErr := strings.CutPrefix(text, "error:")
			return &mcpsdk.CallToolResult{IsError: isErr, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: msg}}}, nil, nil
		})
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

// gpt-oss summed every record type of a cost table whose comment, held in its metadata with no description, says spend is the Usage rows alone, and gave the credits' residue as the day's spend. The result now carries what the catalogue says of each table read, as the person may read it.
func TestAQueryResultCarriesWhatTheCatalogueSaysOfItsTables(t *testing.T) {
	comment := "AWS cost per day, account, service and record_type. Spend before credits: sum(amount_usd) WHERE record_type = 'Usage'. Credit rows are negative; all types sum to ~0. Read with FINAL."
	long := strings.Repeat("A long column comment that goes on. ", 20)
	tables := map[string]string{
		"mrn://table/clickhouse/costs.aws_daily":     "aws",
		"mrn://table/clickhouse/costs.llm_daily":     "llm",
		"mrn://table/clickhouse/product.users_daily": "users",
		"mrn://table/clickhouse/product.extra":       "extra",
	}
	var read strings.Builder
	read.WriteString("# Query result: 1 row(s)\n\n| date | daily_spend |\n| --- | --- |\n| 2026-12-10 | -1.979e-07 |\n\n## What the catalog says about the tables read\n\n")
	// The person may not see the first table listed: it resolves to nothing for them
	read.WriteString("- **secret_costs** (Table) · `mrn://table/clickhouse/costs.secret`\n")
	for _, m := range []string{"mrn://table/clickhouse/costs.aws_daily", "mrn://table/clickhouse/costs.llm_daily", "mrn://table/clickhouse/product.users_daily", "mrn://table/clickhouse/product.extra"} {
		read.WriteString("- **" + tables[m] + "** (Table): kept by bob@example.com · `" + m + "`\n")
	}
	read.WriteString("\n_Recorded in Marmot's query log as q1._")

	var results []llm.ToolResult
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "ClickHouse AWS", Statement: "SELECT date, sum(amount_usd) AS daily_spend FROM costs.aws_daily GROUP BY date ORDER BY date DESC LIMIT 1"})),
		func(turn llm.Turn) *llm.Reply {
			results = append(results, turn.Results...)
			return calls(call("q2", "query_data", queryIn{Source: "ClickHouse AWS", Statement: "SELECT sum(amount_usd) FROM costs.aws_daily WHERE record_type = 'Usage'"}))
		},
		func(turn llm.Turn) *llm.Reply {
			results = append(results, turn.Results...)
			return answer("It was **30.98** USD.")
		},
	)
	h.api.mcp = queryServer(read.String())
	h.api.get = map[string]string{
		"/api/v1/assets/aws": assetJSON(t, "aws", "aws_daily", "", comment, []map[string]any{
			{"column_name": "date", "data_type": "Date", "comment": "Day the cost was incurred (UTC)."},
			{"column_name": "account", "data_type": "String", "comment": "AWS account."},
			{"column_name": "record_type", "data_type": "String", "comment": "Usage, Credit (negative) or Tax."},
			{"column_name": "fetched_at", "data_type": "DateTime"},
		}),
		"/api/v1/assets/llm":   assetJSON(t, "llm", "llm_daily", "LLM use per day and model.", "Ask Ann (ann@example.com) first.", nil),
		"/api/v1/assets/users": assetJSON(t, "users", "users_daily", "", long, []map[string]any{{"column_name": "user_id", "comment": long}}),
		"/api/v1/assets/extra": assetJSON(t, "extra", "extra", "A fourth table, past the note's bound.", "", nil),
	}
	for m, id := range tables {
		h.api.get[resolvePath(m)] = `{"kind":"asset","id":"` + id + `","mrn":"` + m + `"}`
	}
	if err := h.svc.Send(t.Context(), h.alice, "", "How much is daily AWS spend?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	got := results[0].Content
	_, note, ok := strings.Cut(got, "## About these tables\n")
	if !ok {
		t.Fatalf("no note in:\n%s", got)
	}
	for _, want := range []string{
		"- aws_daily: " + comment + " Columns: date: Day the cost was incurred (UTC).; account: AWS account.; record_type: Usage, Credit (negative) or Tax.",
		"- llm_daily: LLM use per day and model. Its comment in the source: Ask Ann ((email address left out)) first.",
		"- users_daily: A long column comment",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(got, "@example.com") {
		t.Errorf("an address is in what the catalogue says of the tables:\n%s", got)
	}
	for _, unwanted := range []string{"secret", "a fourth table", "fetched_at"} {
		if strings.Contains(strings.ToLower(note), unwanted) {
			t.Errorf("note has %q:\n%s", unwanted, note)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(note), "\n")[1:] {
		if n := utf8.RuneCountInString(line); n > maxNoteRunes+1 {
			t.Errorf("a table's line is %d runes:\n%s", n, line)
		}
	}
	// The note is data, inside the result's tag, like the rest of it
	if !strings.HasSuffix(strings.TrimSpace(got), string(checkTables)) || strings.LastIndex(got, "</") < strings.Index(got, "## About these tables") {
		t.Errorf("the note is outside the data tag:\n%s", got)
	}
	// The columns a statement names come first, so they survive the bound
	if want := "- aws_daily: " + comment + " Columns: record_type: Usage, Credit (negative) or Tax.; date:"; !strings.Contains(results[1].Content, want) {
		t.Errorf("the second query's note lacks %q:\n%s", want, results[1].Content)
	}
	// Read as the person, and each table once a turn though two queries read it
	reads := map[string]int{}
	for _, r := range h.api.requests {
		if r.path == "/api/v1/mcp" {
			continue
		}
		if r.auth != "Bearer "+h.alice.Token {
			t.Errorf("%s %s was sent as %q", r.method, r.path, r.auth)
		}
		reads[r.path+"?"+r.query]++
	}
	if reads["/api/v1/assets/aws?"] != 1 || reads["/api/v1/assets/extra?"] != 0 {
		t.Errorf("reads = %v", reads)
	}
}

// A query that fails lists no tables read, so the tables its statement names are found among the source's tables the person may query, and described as on success: the model can see why the query failed and write the right one.
func TestAFailedQueryCarriesWhatTheCatalogueSaysOfTheTablesItNamed(t *testing.T) {
	var result llm.ToolResult
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "ClickHouse AWS", Statement: "SELECT sum(cost_usd) FROM `costs`.`aws_daily` a JOIN costs.hidden h ON a.date = h.date"})),
		func(turn llm.Turn) *llm.Reply {
			result = turn.Results[0]
			return answer("The column is amount_usd.")
		},
	)
	h.api.mcp = queryServer("error:Query failed: Missing columns: 'cost_usd'")
	tablesPath := func(q string) string {
		return "/api/v1/query/sources/ClickHouse AWS/tables?" + url.Values{"limit": {"10"}, "q": {q}}.Encode()
	}
	h.api.get = map[string]string{
		// The source's tables as the person may query them: hidden is not among them
		tablesPath("aws_daily"): `[{"asset_id":"other","name":"aws_daily","schema":"archive"},{"asset_id":"aws","name":"aws_daily","schema":"costs"}]`,
		tablesPath("hidden"):    `[]`,
		"/api/v1/assets/aws": assetJSON(t, "aws", "aws_daily", "", "Spend before credits: sum(amount_usd) WHERE record_type = 'Usage'.", []map[string]any{
			{"column_name": "amount_usd", "data_type": "Float64", "comment": "Cost in USD."},
		}),
	}
	if err := h.svc.Send(t.Context(), h.alice, "", "What did AWS cost?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Content, "Missing columns") {
		t.Fatalf("result = %+v", result)
	}
	want := "## About these tables\nWhat the catalogue says each table read holds, in its owners' words.\n- aws_daily: Spend before credits: sum(amount_usd) WHERE record_type = 'Usage'. Columns: amount_usd: Cost in USD."
	if !strings.Contains(result.Content, want) {
		t.Errorf("result lacks %q:\n%s", want, result.Content)
	}
	if strings.Contains(result.Content, "- hidden") {
		t.Errorf("a table the person may not query is described:\n%s", result.Content)
	}
}

// Of two tables with one name the one the source reads is told, and both where nobody knows which that is.
func TestAFailedQueryIsNotToldOfOneTableAtRandom(t *testing.T) {
	for _, bare := range []bool{true, false} {
		var result llm.ToolResult
		h := newHarness(t, PlanLimits{},
			calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT totl FROM orders"})),
			func(turn llm.Turn) *llm.Reply {
				result = turn.Results[0]
				return answer("The column is total.")
			},
		)
		h.api.mcp = queryServer("error:Query failed: column totl does not exist")
		h.api.get = map[string]string{
			"/api/v1/query/sources/shop/tables": fmt.Sprintf(`[{"asset_id":"sales","name":"orders","schema":"sales"},{"asset_id":"public","name":"orders","schema":"public","bare":%t}]`, bare),
			"/api/v1/assets/sales":              `{"id":"sales","mrn":"mrn://asset/table/postgresql/shop.sales.orders","name":"orders","schema":{"columns":"[{\"column_name\":\"region\",\"data_type\":\"text\"}]"}}`,
			"/api/v1/assets/public":             `{"id":"public","mrn":"mrn://asset/table/postgresql/shop.public.orders","name":"orders","schema":{"columns":"[{\"column_name\":\"total\",\"data_type\":\"text\"}]"}}`,
		}
		if err := h.svc.Send(t.Context(), h.alice, "", "What did we sell?", nil, &events{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Content, "- The columns of shop.public.orders: total text") || !strings.Contains(result.Content, "called orders: sales.orders, public.orders.") {
			t.Errorf("bare %v: %s", bare, result.Content)
		}
		if strings.Contains(result.Content, "- The columns of shop.sales.orders: region text") == bare {
			t.Errorf("bare %v: %s", bare, result.Content)
		}
	}
}

// A statement that failed over a name is answered with the real ones: gpt-oss guessed at columns three times running and gave up.
func TestAFailedStatementHearsTheRealNames(t *testing.T) {
	a := &noteAsset{Name: "orders", Schema: map[string]string{"columns": `[{"column_name":"order_id","data_type":"integer"},{"column_name":"total_eur","data_type":"numeric"}]`}}
	if got := a.columns(maxNoteColumns); got != "order_id integer, total_eur numeric" {
		t.Errorf("columns = %q", got)
	}
	a.Metadata = map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"order_id"}, "referenced_table": "shop.orders", "referenced_columns": []any{"id"}}}}
	if got := a.columns(maxNoteColumns); got != "order_id integer -> shop.orders.id, total_eur numeric" {
		t.Errorf("the columns with a foreign key: %q", got)
	}
	if got := (&noteAsset{Schema: map[string]string{"id": "uuid"}}).columns(maxNoteColumns); got != "id uuid" {
		t.Errorf("columns = %q", got)
	}
}

// PostgreSQL's plugin describes every table as a table in its database, which once kept the comment that says what to sum from the model.
func TestAPluginsDescriptionHidesNobodysWords(t *testing.T) {
	const generic, comment, people = "PostgreSQL table public.cloud_costs in database quayside", "One row per day and record_type. Sum only record_type = 'usage'.", "Ask the Yard Office before you use this for a bill."
	table := func(user, plugin, comment string) *noteAsset {
		a := &noteAsset{Name: "cloud_costs", UserDescription: user, Description: plugin, Metadata: map[string]any{}, Schema: map[string]string{"columns": `[{"column_name":"amount","data_type":"numeric","comment":"In euros."}]`}}
		if comment != "" {
			a.Metadata["comment"] = comment
		}
		return a
	}
	for name, c := range map[string]struct {
		asset *noteAsset
		want  []string
	}{
		"a comment and a generic description": {table("", generic, comment), []string{generic, comment}},
		"people's words and a comment":        {table(people, generic, comment), []string{people, comment}},
		"a long text of people's":             {table(strings.Repeat("Read the handbook first. ", 60), generic, comment), []string{"Read the handbook first.", comment}},
		"only the plugin's description":       {table("", generic, ""), []string{generic}},
	} {
		note := c.asset.note("SELECT sum(amount) FROM cloud_costs")
		for _, want := range append(c.want, "In euros.") {
			if !strings.Contains(note, want) {
				t.Errorf("%s: %q is not in %q", name, want, note)
			}
		}
	}
	if note := table(comment, generic, comment).note(""); strings.Count(note, comment) != 1 {
		t.Errorf("said twice: %q", note)
	}
}

// BigQuery's plugin keeps a table's comment under description, and a long comment leaves room for that of the column that was summed.
func TestATablesCommentIsToldWhereverItsPluginKeepsIt(t *testing.T) {
	table := func(metadata map[string]any) *noteAsset {
		return &noteAsset{Name: "crates", Description: "BigQuery table quay.crates in project harbour", Metadata: metadata, Schema: map[string]string{"columns": `[{"column_name":"amount","data_type":"numeric","comment":"In euro cents."}]`}}
	}
	const comment = "Sum only record_type = 'usage'."
	if note := table(map[string]any{"description": comment}).note("SELECT sum(amount) FROM crates"); !strings.Contains(note, comment) {
		t.Errorf("no comment: %q", note)
	}
	if note := table(map[string]any{"comment": strings.Repeat("One row per crate and day. ", 25)}).note("SELECT sum(amount) FROM crates"); !strings.Contains(note, "In euro cents.") {
		t.Errorf("no comment of the column: %q", note)
	}
}

func TestTheTypesOfHeldColumnsDoNotListTheirValues(t *testing.T) {
	asset := func(marks string) string {
		return `{"id":"a","mrn":"mrn://table/clickhouse/runs","name":"runs","schema":{"columns":"[{\"column_name\":\"kind\",\"data_type\":\"Enum8('CANARY' = 1)\"},{\"column_name\":\"size\",\"data_type\":\"Enum8('small' = 1)\"}]"},"field_annotations":` + marks + `}`
	}
	const marked = `[{"schema":"columns","path":"kind","pii":true}]`
	for name, tt := range map[string]struct{ asset, terms, want string }{
		"unmarked":           {asset("[]"), "null", "kind Enum8('CANARY' = 1), size Enum8('small' = 1)"},
		"marked":             {asset(marked), "[]", "kind Enum8, size Enum8('small' = 1)"},
		"a term on it whole": {asset("[]"), `[{"term_name":"Personal data"}]`, "kind Enum8, size Enum8"},
		"no terms read":      {asset("[]"), "{", "kind Enum8, size Enum8"},
	} {
		tr := &transport{api: &fakeAPI{get: map[string]string{"/api/v1/assets/a": tt.asset, "/api/v1/assets/terms/a": tt.terms}}, token: "t"}
		if got := readNoteAsset(t.Context(), tr, "a").columns(maxNoteColumns); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}
