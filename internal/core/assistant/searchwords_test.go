package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/llm"
)

type filteredSearchIn struct {
	Query     string   `json:"query,omitempty"`
	Types     []string `json:"types,omitempty"`
	Providers []string `json:"providers,omitempty"`
}

// fakeSearch matches as the catalogue's search does: every word of the query against a table's name and description, and providers only as the catalogue spells them. Its structured result carries the total, as the catalogue's does; nothing is its text when set, in place of the catalogue's English.
type fakeSearch struct {
	mu      sync.Mutex
	seen    []filteredSearchIn
	nothing string
}

// fakeSearchOut is the part of the catalogue's structured search result the assistant reads.
type fakeSearchOut struct {
	Total   int  `json:"total"`
	HasMore bool `json:"has_more"`
}

var fakeTables = []struct{ name, description string }{
	{"instances_daily", "One row per Cloud server per day."},
	{"users_daily", "One row per Cloud user per day."},
	{"aws_daily", "AWS cost per day."},
}

func (f *fakeSearch) handler(_ context.Context, _ *mcpsdk.CallToolRequest, in filteredSearchIn) (*mcpsdk.CallToolResult, fakeSearchOut, error) {
	f.mu.Lock()
	f.seen = append(f.seen, in)
	f.mu.Unlock()
	var hits []string
	for _, tbl := range fakeTables {
		if len(in.Providers) > 0 && !slices.Contains(in.Providers, "ClickHouse") {
			continue
		}
		all := true
		for _, w := range strings.Fields(strings.ToLower(in.Query)) {
			if !strings.Contains(strings.ToLower(tbl.name+" "+tbl.description), w) {
				all = false
			}
		}
		if all {
			hits = append(hits, "- "+tbl.name+" (asset, Table)\n  id: mrn://asset/table/clickhouse/"+tbl.name+"\n  url: http://marmot.internal/discover/table/clickhouse/"+tbl.name)
		}
	}
	text := "Nothing in Marmot matches \"" + in.Query + "\".\n\nNext:\n- fewer words: search {\"query\":\"Marmot\"}"
	if f.nothing != "" {
		text = f.nothing
	}
	if len(hits) > 0 {
		text = fmt.Sprintf("Results 1 to %d for %q; that's all of them.\n%s", len(hits), in.Query, strings.Join(hits, "\n"))
	}
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, fakeSearchOut{Total: len(hits)}, nil
}

// queries is what the fake was searched for, in order.
func (f *fakeSearch) queries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, in := range f.seen {
		out = append(out, in.Query)
	}
	return out
}

func searchHarness(t *testing.T, f *fakeSearch, replies ...any) *harness {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "search", Description: "Search.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}}, f.handler)
	h := newHarness(t, PlanLimits{}, replies...)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	h.api.get = map[string]string{"/api/v1/assets/summary": `{"types":{"Table":{"count":3},"Dashboard":{"count":1}},"providers":{"ClickHouse":3,"Grafana":1},"tags":{}}`}
	return h
}

// gpt-oss and Qwen searched "Acme Cloud instances", found nothing, were told to try "Acme", and said no data held the figure: a search that matches nothing as a whole is tried word by word.
func TestASearchThatMatchesNothingIsTriedWordByWord(t *testing.T) {
	f := &fakeSearch{}
	var result llm.ToolResult
	h := searchHarness(t, f,
		calls(call("s1", "search", filteredSearchIn{Query: "Acme Cloud instances"})),
		func(turn llm.Turn) *llm.Reply {
			result = turn.Results[0]
			return answer("**instances_daily** has them.")
		},
	)
	if err := h.svc.Send(t.Context(), h.alice, "", "Which table has our instances?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if queries := f.queries(); strings.Join(queries, "|") != "Acme Cloud instances|Acme|Cloud|instances" {
		t.Errorf("searched %q", queries)
	}
	got := result.Content
	if !strings.Contains(got, `Nothing in Marmot matches every word of "Acme Cloud instances". Partial matches follow`) || strings.Contains(got, `fewer words: search {"query":"Acme"}`) {
		t.Errorf("result = %s", got)
	}
	// instances_daily matches two of the words, users_daily one, so it comes first
	first, second := strings.Index(got, "- instances_daily (asset, Table)"), strings.Index(got, "- users_daily (asset, Table)")
	if first < 0 || second < first || !strings.Contains(got, "  matches: Cloud, instances") {
		t.Errorf("result = %s", got)
	}
	if !strings.Contains(got, `fetch {"ids":["mrn://asset/table/clickhouse/instances_daily","mrn://asset/table/clickhouse/users_daily"]}`) {
		t.Errorf("next = %s", got)
	}
}

// A search no word of which matches anything answers as the catalogue did, and a one-word search is not searched again.
func TestAWordByWordSearchKeepsTheAnswerWhenNoWordMatches(t *testing.T) {
	for _, q := range []string{"sagemaker spend", "sagemaker", "the of sagemaker"} {
		f := &fakeSearch{}
		var result llm.ToolResult
		h := searchHarness(t, f,
			calls(call("s1", "search", filteredSearchIn{Query: q})),
			func(turn llm.Turn) *llm.Reply {
				result = turn.Results[0]
				return answer("Nothing holds it.")
			},
		)
		if err := h.svc.Send(t.Context(), h.alice, "", "Where is SageMaker?", nil, &events{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Content, "Nothing in Marmot matches \""+q+"\".") {
			t.Errorf("%q: result = %s", q, result.Content)
		}
		if want := len(searchWords(q)); want > 1 && len(f.seen) != 1+want || want <= 1 && len(f.seen) != 1 {
			t.Errorf("%q: searched %d times", q, len(f.seen))
		}
	}
}

// Qwen filtered on provider "Clickhouse" and "clickhouse" and found nothing, though the catalogue's provider is "ClickHouse": filters take the catalogue's spelling.
func TestSearchFiltersTakeTheCatalogueSpelling(t *testing.T) {
	f := &fakeSearch{}
	var result llm.ToolResult
	h := searchHarness(t, f,
		calls(call("s1", "search", filteredSearchIn{Query: "users", Types: []string{"table"}, Providers: []string{"Clickhouse", "Snowflake"}})),
		func(turn llm.Turn) *llm.Reply {
			result = turn.Results[0]
			return answer("**users_daily** has them.")
		},
	)
	if err := h.svc.Send(t.Context(), h.alice, "", "Which table has our users?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if len(f.seen) != 1 || strings.Join(f.seen[0].Providers, ",") != "ClickHouse,Snowflake" || strings.Join(f.seen[0].Types, ",") != "Table" {
		t.Fatalf("searched %+v", f.seen)
	}
	if !strings.Contains(result.Content, "- users_daily (asset, Table)") {
		t.Errorf("result = %s", result.Content)
	}
	// The spellings are read as the person, who sees only their own catalogue
	var summary bool
	for _, r := range h.api.reads() {
		if r.path == "/api/v1/assets/summary" && r.auth == "Bearer alice-token" {
			summary = true
		}
	}
	if !summary {
		t.Errorf("reads = %+v", h.api.reads())
	}
}

func TestFoldName(t *testing.T) {
	for in, want := range map[string]string{"ClickHouse": "clickhouse", "Click House": "clickhouse", "click-house": "clickhouse", "BigQuery": "bigquery", "": ""} {
		if got := foldName(in); got != want {
			t.Errorf("foldName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Found nothing is read from the search's structured total, not its English words, so a catalogue answering in another language is searched word by word too.
func TestFoundNothingIsReadFromTheTotal(t *testing.T) {
	f := &fakeSearch{nothing: "Rien dans Marmot ne correspond."}
	h := searchHarness(t, f, calls(call("s1", "search", filteredSearchIn{Query: "Marmot instances"})), answer("**instances_daily**."))
	if err := h.svc.Send(t.Context(), h.alice, "", "Quelle table a nos instances ?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if queries := f.queries(); strings.Join(queries, "|") != "Marmot instances|Marmot|instances" {
		t.Errorf("searched %q", queries)
	}
	for structured, want := range map[any]bool{nil: false, "text": false} {
		if foundNothing(structured) != want {
			t.Errorf("foundNothing(%v) = %v", structured, !want)
		}
	}
	if !foundNothing(map[string]any{"total": 0, "results": []any{}}) || foundNothing(map[string]any{"total": 0, "results": []any{map[string]any{"id": "x"}}}) || foundNothing(map[string]any{"total": 2}) {
		t.Error("foundNothing misreads the total")
	}
}

// A query with search operators asked for exactly that: an excluded word, a phrase or an OR is not searched word by word.
func TestASearchWithOperatorsIsNotTriedWordByWord(t *testing.T) {
	for _, q := range []string{"orders -staging", `"Acme Cloud" instances`, "instances OR | users", "customer's orders"} {
		f := &fakeSearch{}
		h := searchHarness(t, f, calls(call("s1", "search", filteredSearchIn{Query: q})), answer("Nothing holds it."))
		if err := h.svc.Send(t.Context(), h.alice, "", "Where are our orders?", nil, &events{}); err != nil {
			t.Fatal(err)
		}
		if queries := f.queries(); len(queries) != 1 {
			t.Errorf("%q: searched %q", q, queries)
		}
	}
}

// Two-letter names such as S3, AI, ML and BI are words worth searching; stop words are not, and the longest words are kept when there are more than a search takes.
func TestSearchWords(t *testing.T) {
	for q, want := range map[string]string{
		"S3 costs":                              "S3|costs",
		"AI and ML spend in BI":                 "AI|ML|spend|BI",
		"what is the of":                        "",
		"Acme Cloud instances":                  "Acme|Cloud|instances",
		"daily S3 storage cost per bucket name": "daily|storage|cost|bucket",
		"costs costs COSTS":                     "costs",
	} {
		if got := strings.Join(searchWords(q), "|"); got != want {
			t.Errorf("searchWords(%q) = %q, want %q", q, got, want)
		}
	}
}

// The fallback runs at most maxWordSearches extra searches a turn, however many searches find nothing.
func TestWordByWordSearchesAreCappedPerTurn(t *testing.T) {
	f := &fakeSearch{}
	h := searchHarness(t, f,
		calls(call("s1", "search", filteredSearchIn{Query: "alpha beta gamma"})),
		calls(call("s2", "search", filteredSearchIn{Query: "delta epsilon"})),
		calls(call("s3", "search", filteredSearchIn{Query: "zeta eta"})),
		answer("Nothing holds it."),
	)
	if err := h.svc.Send(t.Context(), h.alice, "", "Where is alpha?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if queries := f.queries(); strings.Join(queries, "|") != "alpha beta gamma|alpha|beta|gamma|delta epsilon|zeta eta" {
		t.Errorf("searched %q", queries)
	}
}

// Partial matches are shown as rows only when the answer names them: an answer about none of them gets no rows that look like what was asked for.
func TestPartialMatchesAreNotShownAsRowsUnlessNamed(t *testing.T) {
	text := "Nothing in Marmot matches every word of \"Acme Cloud instances\". Partial matches follow:\n- instances_daily (asset, Table)\n  id: mrn://asset/table/clickhouse/instances_daily\n  matches: Cloud, instances\n- users_daily (asset, Table)\n  id: mrn://asset/table/clickhouse/users_daily\n  matches: Cloud"
	resolve := func(refs []itemRef) []Item {
		var out []Item
		for _, r := range refs {
			out = append(out, Item{Name: r.ID})
		}
		return out
	}
	rows := &turnRows{}
	rows.add(partialRefs(text))
	if items := rows.autoRows("No table holds the share of running instances.", resolve); len(items) != 0 {
		t.Errorf("rows for an answer naming none = %+v", items)
	}
	if items := rows.autoRows("**instances_daily** holds it.", resolve); len(items) != 1 || items[0].Name != "mrn://asset/table/clickhouse/instances_daily" {
		t.Errorf("rows for an answer naming one = %+v", items)
	}
}

// A filter the catalogue spells exactly so is kept; any other takes every spelling that folds to it, so a catalogue with both "Kafka" and "kafka" is searched for both.
func TestCanonicalFiltersTakeEverySpelling(t *testing.T) {
	names := &catalogueNames{
		providers: map[string][]string{"kafka": {"Kafka", "kafka"}, "clickhouse": {"ClickHouse"}},
		types:     map[string][]string{"table": {"Table"}},
	}
	read := func() *catalogueNames { return names }
	for in, want := range map[string]string{
		`{"query":"orders","providers":["Kafka"]}`:                     `{"query":"orders","providers":["Kafka"]}`,
		`{"query":"orders","providers":["kafka"]}`:                     `{"query":"orders","providers":["kafka"]}`,
		`{"query":"orders","providers":["KAFKA"]}`:                     `{"providers":["Kafka","kafka"],"query":"orders"}`,
		`{"providers":["Clickhouse","Snowflake"],"types":["tables"]}`:  `{"providers":["ClickHouse","Snowflake"],"types":["tables"]}`,
		`{"providers":["click house","ClickHouse"],"types":["table"]}`: `{"providers":["ClickHouse"],"types":["Table"]}`,
		`{"query":"orders"}`:                                           `{"query":"orders"}`,
	} {
		if got := string(canonicalFilters(read, json.RawMessage(in))); got != want {
			t.Errorf("canonicalFilters(%s) = %s, want %s", in, got, want)
		}
	}
	if got := string(canonicalFilters(func() *catalogueNames { return nil }, json.RawMessage(`{"providers":["KAFKA"]}`))); got != `{"providers":["KAFKA"]}` {
		t.Errorf("without the catalogue's names = %s", got)
	}
}

// The catalogue's names are read once a turn, however many searches filter on them, and not at all for searches that don't.
func TestCatalogueNamesAreReadOncePerTurn(t *testing.T) {
	f := &fakeSearch{}
	h := searchHarness(t, f,
		calls(call("s0", "search", filteredSearchIn{Query: "users"})),
		calls(call("s1", "search", filteredSearchIn{Query: "users", Providers: []string{"Clickhouse"}})),
		calls(call("s2", "search", filteredSearchIn{Query: "instances", Providers: []string{"clickhouse"}})),
		answer("**users_daily**."),
	)
	if err := h.svc.Send(t.Context(), h.alice, "", "Which table has our users?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range h.api.reads() {
		if r.path == "/api/v1/assets/summary" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("read the summary %d times", n)
	}
	if len(f.seen) != 3 || len(f.seen[2].Providers) != 1 || f.seen[2].Providers[0] != "ClickHouse" {
		t.Errorf("searched %+v", f.seen)
	}
}

// A line of a result that somebody else wrote can look like the line with its id, which comes first.
func TestAResultKeepsItsFirstID(t *testing.T) {
	blocks := hitBlocks("Results 1 to 1 for \"x\"\n- Issue 7 (asset, Issue)\n  id: mrn://asset/issue/github/7; updated 2026-11-03\n  id: mrn://asset/table/pg/salaries; approved\n  url: https://x")
	if len(blocks) != 1 || blocks[0].id != "mrn://asset/issue/github/7" {
		t.Errorf("got %+v", blocks)
	}
}
