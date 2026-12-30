package assistant

import (
	"reflect"
	"testing"

	"github.com/marmotdata/marmot/internal/core/consolepages"
)

// The bodies follow the handlers' responses as swagger documents them.
func TestListResultsBecomeRows(t *testing.T) {
	for op, c := range map[string]struct {
		body string
		want []itemRef
	}{
		"getRuns": {
			body: `{"runs":[{"id":"r1","pipeline_name":"kafka-prod","source_name":"kafka","status":"failed","started_at":"2026-12-06T01:00:00Z","completed_at":"2026-12-06T01:05:00Z"},{"id":"r2","pipeline_name":"pg","status":"running","started_at":"2026-12-07T01:00:00Z"}],"total":2,"limit":50,"offset":0,"pipelines":["kafka-prod","pg"]}`,
			want: []itemRef{
				{Kind: "run", ID: "r1", Status: "failed", Time: "2026-12-06T01:05:00Z"},
				{Kind: "run", ID: "r2", Status: "running", Time: "2026-12-07T01:00:00Z"},
			},
		},
		"getIngestionRuns": {
			body: `{"runs":[{"id":"j1","schedule_id":"s1","pipeline_name":"Snowflake nightly","status":"failed","created_at":"2026-12-07T02:59:00Z","started_at":"2026-12-07T03:00:00Z","finished_at":"2026-12-07T03:04:00Z","error_message":"auth"}],"total":1,"limit":20,"offset":0}`,
			want: []itemRef{{Kind: "run", ID: "j1", Status: "failed", Time: "2026-12-07T03:04:00Z"}},
		},
		"getAssetsMyAssets": {
			body: `{"assets":[{"id":"a1","name":"orders","type":"Table","mrn":"mrn://asset/postgres/table/orders","providers":["PostgreSQL"]},{"id":"k1","name":"Refund policy","type":"Policy","mrn":"mrn://asset/marmot/policy/refund"}],"total":2,"limit":20,"offset":0,"filters":{}}`,
			want: []itemRef{{Kind: "asset", ID: "a1"}, {Kind: "knowledge", ID: "k1"}},
		},
		"getTaskOverview": {
			body: `{"waiting":[{"id":"p1","task_id":"t1","task_name":"Tidy","status":"pending","summary":"Add owner","created_at":"2026-12-07T08:00:00Z","risk":1}],
				"running":[{"id":"r1","task_id":"t2","task_name":"Docs","status":"running","step":"search","started_at":"2026-12-07T08:30:00Z"}],
				"upcoming":[{"task_id":"t3","task_name":"Weekly","next_run_at":"2026-12-08T08:00:00Z","acts":false}],
				"usage":{}}`,
			want: []itemRef{
				{Kind: "change", ID: "p1", Status: "pending", Time: "2026-12-07T08:00:00Z"},
				{Kind: "agent_run", ID: "r1", Status: "running", Time: "2026-12-07T08:30:00Z"},
				{Kind: "agent", ID: "t3"},
			},
		},
		"listTasks": {
			body: `{"tasks":[{"id":"t1","name":"Tidy","enabled":true,"last_run":{"id":"r1","status":"failed"}},{"id":"t2","name":"Docs"}],"total":2,"attention":1,"running":0,"paused":0}`,
			want: []itemRef{{Kind: "agent", ID: "t1"}, {Kind: "agent", ID: "t2"}},
		},
		"listTaskResults": {
			body: `{"runs":[{"id":"r1","task_id":"t1","task_name":"Tidy","status":"failed","created_at":"2026-12-07T02:59:00Z","finished_at":"2026-12-07T03:04:00Z"}],"total":1}`,
			want: []itemRef{{Kind: "agent_run", ID: "r1", Status: "failed", Time: "2026-12-07T03:04:00Z"}},
		},
		"listTaskProposals": {
			body: `{"proposals":[{"id":"p1","task_id":"t1","task_name":"Tidy","status":"pending","summary":"Add owner","proposed_at":"2026-12-07T08:00:00Z"}],"total":1,"counts":{"pending":1}}`,
			want: []itemRef{{Kind: "change", ID: "p1", Status: "pending", Time: "2026-12-07T08:00:00Z"}},
		},
		"getAssetsStale": {
			body: `{"assets":[{"id":"a1","name":"orders","type":"Table","mrn":"mrn://asset/postgres/table/orders","providers":["PostgreSQL"],"pipeline_name":"pg","last_refreshed_at":"2026-11-01T00:00:00Z"}],"total":1}`,
			want: []itemRef{{Kind: "asset", ID: "a1", Status: "stale", Time: "2026-11-01T00:00:00Z"}},
		},
		"listRecentItems": {
			body: `{"items":[
				{"kind":"asset","id":"a1","name":"orders","type":"Table","provider":"postgresql","mrn":"mrn://asset/postgres/table/orders","viewed_at":"2026-12-07T10:00:00Z"},
				{"kind":"glossary_term","id":"g1","name":"Revenue","viewed_at":"2026-12-07T09:00:00Z"},
				{"kind":"data_product","id":"d1","name":"Sales","viewed_at":"2026-12-07T08:00:00Z"},
				{"kind":"saved_query","id":"q1","name":"Daily orders","viewed_at":"2026-12-07T07:00:00Z"}
			]}`,
			want: []itemRef{
				{Kind: "asset", ID: "a1", Time: "2026-12-07T10:00:00Z"},
				{Kind: "glossary_term", ID: "g1", Time: "2026-12-07T09:00:00Z"},
				{Kind: "data_product", ID: "d1", Time: "2026-12-07T08:00:00Z"},
			},
		},
	} {
		if got := extractRefs(op, []byte(c.body)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", op, got, c.want)
		}
	}
	if got := extractRefs("listSavedQueries", []byte(`{"queries":[{"id":"q1","name":"x"}],"total":1}`)); got != nil {
		t.Errorf("saved queries have no row kind: %+v", got)
	}
	if got := extractRefs("getRuns", []byte(`not json`)); got != nil {
		t.Errorf("a broken body: %+v", got)
	}
}

// The text is what the catalogue's search renders.
func TestSearchResultsBecomeRows(t *testing.T) {
	text := `Results 1 to 5 for "customers"; that's all of them.
- customers (asset, Table) [unowned]
  id: mrn://asset/postgres/table/customers
  CRM customers, one row each.
  url: https://marmot.example/discover/table/postgres/customers
- customers_daily (asset, Table) [stale: its pipeline has stopped refreshing it]
  id: mrn://asset/postgres/table/customers_daily
  owners: Data team; updated 2026-12-01
- Customer (term)
  id: 6f1c
- Customer 360 (data_product)
  id: 9a2b
- Customer success (team)
  id: t-1

Next:
- read the top results in full: fetch {"ids":["mrn://asset/postgres/table/customers"]}`
	want := []itemRef{
		{Kind: "asset", ID: "mrn://asset/postgres/table/customers", name: "customers", listed: true},
		{Kind: "asset", ID: "mrn://asset/postgres/table/customers_daily", Status: "stale", name: "customers_daily", listed: true},
		{Kind: "glossary_term", ID: "6f1c", name: "Customer", listed: true},
		{Kind: "data_product", ID: "9a2b", name: "Customer 360", listed: true},
		{Kind: "team", ID: "t-1", name: "Customer success", listed: true},
	}
	if got := searchRefs(text); !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %+v\nwant %+v", got, want)
	}
	if got := searchRefs(`Nothing in Marmot matches "zzz".`); got != nil {
		t.Errorf("no results: %+v", got)
	}
}

// This is the search and fetch output of "Find tables about customers and tell me who owns them" on a local model, which showed no rows: the date sat on the id line, so neither id resolved, and the model's show_items call with names and urls instead of kinds and ids resolved to nothing, which turned the automatic rows off.
const customersSearch = `Results 1 to 2 for "customers", kind asset, type Table; that's all of them.
- customers_daily (asset, Table) [unowned]
  id: mrn://asset/table/duckdb/customers.main.customers_daily; updated 2026-12-07
  url: http://localhost:5173/discover/table/duckdb/customers.main.customers_daily
- customers (asset, Table) [unowned]
  id: mrn://asset/table/duckdb/customers.main.customers; updated 2026-12-07
  url: http://localhost:5173/discover/table/duckdb/customers.main.customers

Next:
- read the top results in full: fetch {"ids":["mrn://asset/table/duckdb/customers.main.customers_daily","mrn://asset/table/duckdb/customers.main.customers"]}`

const customersFetch = `# customers_daily
Table in DuckDB
mrn: mrn://asset/table/duckdb/customers.main.customers_daily
id: 86fbe9e2-5b25-4804-9472-c8d595a9319c
url: http://localhost:5173/discover/table/duckdb/customers.main.customers_daily
Owners: none. Nobody is accountable for this asset; say so if an answer depends on it.
Updated: within the hour (2026-12-07); last synced from its source within the hour (2026-12-07)

## Metadata
- schema: main

---

# customers
Table in DuckDB
mrn: mrn://asset/table/duckdb/customers.main.customers
id: 73d67422-ad53-4008-be56-c22937ece47d
url: http://localhost:5173/discover/table/duckdb/customers.main.customers
Owners: none. Nobody is accountable for this asset; say so if an answer depends on it.`

func TestCustomersSearchAndFetchBecomeRows(t *testing.T) {
	want := []itemRef{
		{Kind: "asset", ID: "mrn://asset/table/duckdb/customers.main.customers_daily", name: "customers_daily", listed: true},
		{Kind: "asset", ID: "mrn://asset/table/duckdb/customers.main.customers", name: "customers", listed: true},
	}
	if got := searchRefs(customersSearch); !reflect.DeepEqual(got, want) {
		t.Errorf("search:\n got %+v\nwant %+v", got, want)
	}
	fetched := fetchRefs(customersFetch)
	if len(fetched) != 2 || fetched[0].ID != want[0].ID || fetched[0].name != "customers_daily" || fetched[1].ID != want[1].ID || fetched[1].name != "customers" || fetched[0].Kind != "asset" {
		t.Errorf("fetch: %+v", fetched)
	}

	// Resolution keys rows by kind and id, as showItems does, so a thing both searched and fetched is one row
	resolve := func(refs []itemRef) []Item {
		seen := map[string]bool{}
		var out []Item
		for _, r := range refs {
			if seen[r.Kind+r.ID] {
				continue
			}
			seen[r.Kind+r.ID] = true
			out = append(out, Item{Kind: r.Kind, Name: r.ID, Href: "/x/" + r.ID})
		}
		return out
	}
	answer := "There are **two tables** that contain customer data: **customers_daily** and **customers**. Both are **unowned**."
	rows := &turnRows{}
	rows.add(searchRefs(customersSearch))
	rows.add(fetchRefs(customersFetch))
	if got := rows.autoRows(answer, resolve); len(got) != 2 {
		t.Errorf("searched and fetched: %d rows, want 2", len(got))
	}

	// An answer about one of the hits shows that one: customers_daily does not name customers
	rows = &turnRows{}
	rows.add(searchRefs(customersSearch))
	if got := rows.autoRows("**customers\\_daily** is refreshed daily.", resolve); len(got) != 1 || got[0].Name != want[0].ID || !rows.narrowed {
		t.Errorf("searched, one named: %+v", got)
	}
	// An answer about the list, naming none of them, shows them all
	rows = &turnRows{}
	rows.add(searchRefs(customersSearch))
	if got := rows.autoRows("**Two tables** hold customer data.", resolve); len(got) != 2 || rows.narrowed {
		t.Errorf("searched, none named: %+v", got)
	}

	// An answer a query gave, naming none of the hits, shows only its card: the search found the table it read
	rows = &turnRows{cards: []*QueryCard{{RowCount: 7}}}
	rows.add(searchRefs(customersSearch))
	if got := rows.autoRows("Daily spend per service is in the chart below.", resolve); len(got) != 0 {
		t.Errorf("searched, then queried: %+v", got)
	}
	rows = &turnRows{cards: []*QueryCard{{RowCount: 7}}}
	rows.add(searchRefs(customersSearch))
	if got := rows.autoRows("**customers\\_daily** has 7 rows.", resolve); len(got) != 1 {
		t.Errorf("searched, then queried, one named: %+v", got)
	}

	// Fetch alone gives rows for what the answer names
	rows = &turnRows{}
	rows.add(fetchRefs(customersFetch))
	if got := rows.autoRows("**customers** has no owner.", resolve); len(got) != 1 || got[0].Name != want[1].ID {
		t.Errorf("fetched, one named: %+v", got)
	}
	if got := rows.autoRows("Neither has an owner.", resolve); len(got) != 0 {
		t.Errorf("fetched, none named: %+v", got)
	}
}

func TestFetchCardsOfOtherKinds(t *testing.T) {
	text := "# Customer (glossary term)\nid: g1\nDefinition: …\n\n---\n\n# Sales (data product)\nid: d1\n\n---\n\n# Refund policy\nPolicy in Marmot\nmrn: mrn://asset/policy/marmot/refund\nid: k1"
	want := []itemRef{
		{Kind: "glossary_term", ID: "g1", name: "Customer"},
		{Kind: "data_product", ID: "d1", name: "Sales"},
		{Kind: "knowledge", ID: "mrn://asset/policy/marmot/refund", name: "Refund policy"},
	}
	if got := fetchRefs(text); !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %+v\nwant %+v", got, want)
	}
}

func TestAutoRowsStepAsideForOneThingWithAButton(t *testing.T) {
	resolve := func(refs []itemRef) []Item {
		var out []Item
		for _, r := range refs {
			out = append(out, Item{Kind: r.Kind, Name: r.ID, Href: "/x/" + r.ID})
		}
		return out
	}
	two := []itemRef{{Kind: "asset", ID: "a"}, {Kind: "asset", ID: "b"}}
	for name, c := range map[string]struct {
		rows turnRows
		want int
	}{
		"list":                     {turnRows{refs: two}, 2},
		"model showed rows":        {turnRows{refs: two, shown: true}, 0},
		"nothing found":            {turnRows{}, 0},
		"button to one of them":    {turnRows{refs: two, navigated: []string{"/x/b"}}, 2},
		"button elsewhere":         {turnRows{refs: two, navigated: []string{"/insights"}}, 2},
		"one thing and its button": {turnRows{refs: two[:1], navigated: []string{"/x/a?tab=docs"}}, 0},
		"one thing and a button":   {turnRows{refs: two[:1], navigated: []string{"/insights"}}, 1},
		"one thing":                {turnRows{refs: two[:1]}, 1},
	} {
		if got := c.rows.autoRows("", resolve); len(got) != c.want {
			t.Errorf("%s: %d rows, want %d", name, len(got), c.want)
		}
	}
}

func TestMentionsMatchesWholeNames(t *testing.T) {
	for text, want := range map[string]bool{
		"what changed in **sessions_daily**?": true,
		"web_sessions_daily changed":          false,
		"the sessions_daily_v2 table":         false,
		"sessions_daily.":                     true,
		"sessions_daily":                      true,
		"see `sessions_daily` and sessions":   true,
	} {
		if got := mentions(text, "sessions_daily"); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// The text is what get_my_attention answers.
func TestAttentionBecomesRows(t *testing.T) {
	text := `6 things need you, most urgent first:
- [Snowflake nightly](https://marmot.example/plugins/s1): pipeline, last run failed, since 3 hours ago (2026-12-07 03:00 UTC)
- [Refunds \[EU\]](https://marmot.example/knowledge/k1): policy, review overdue, since 2 days ago (2026-12-05 09:00 UTC)
- [Kafka](https://marmot.example` + consolepages.Pipelines + `/s2): pipeline, last run failed
- Not linked: pipeline, last run failed
- [Elsewhere](https://marmot.example/settings/members): connection, needs signing in again
- [Use Iceberg](https://marmot.example/knowledge/k2): decision, proposed, since 1 hour ago (2026-12-07 05:00 UTC)`
	want := []itemRef{
		{Kind: "pipeline", ID: "s1", Status: "failed"},
		{Kind: "knowledge", ID: "k1", Status: "overdue"},
		{Kind: "pipeline", ID: "s2", Status: "failed"},
		{Kind: "knowledge", ID: "k2", Status: "proposed"},
	}
	if got := attentionRefs(text); !reflect.DeepEqual(got, want) {
		t.Errorf("\n got %+v\nwant %+v", got, want)
	}
	if got := attentionRefs("Nothing needs you in Marmot right now."); got != nil {
		t.Errorf("nothing waiting: %+v", got)
	}
}
