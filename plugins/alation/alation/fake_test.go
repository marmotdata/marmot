package alation

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeAlation serves the parts of the Alation REST APIs the plugin reads, in the shapes of Alation's published OpenAPI files (see model.go). Lists are served from pages: each page but the last carries an X-Next-Page header, as the relational, terms, documents, folders and dataflow endpoints do.
type fakeAlation struct {
	mu       sync.Mutex
	pages    map[string][]any // path -> pages, each page a JSON value
	byQuery  map[string]any   // path?query -> body, for lookups by ID
	status   map[string]int
	requests []recorded
	// nextPage, when set, overrides the X-Next-Page of the first page of a path.
	nextPage map[string]string
}

type recorded struct {
	method, path string
	query        url.Values
	header       http.Header
	body         string
}

func newFake() *fakeAlation {
	return &fakeAlation{pages: map[string][]any{}, byQuery: map[string]any{}, status: map[string]int{}, nextPage: map[string]string{}}
}

func (f *fakeAlation) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{method: r.Method, path: r.URL.Path, query: r.URL.Query(), header: r.Header.Clone(), body: string(raw)})
	f.mu.Unlock()

	path := r.URL.Path
	if s := f.status[path]; s != 0 {
		w.WriteHeader(s)
		_, _ = w.Write([]byte(`{"detail":"boom"}`))
		return
	}
	switch path {
	case "/integration/v1/createAPIAccessToken/":
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if body["refresh_token"] != "refresh-1" || body["user_id"] != float64(102) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"api_access_token":"access-1","user_id":102,"token_status":"active"}`))
		return
	case "/oauth/v2/token":
		user, pass, ok := r.BasicAuth()
		if !ok || user != "client-1" || pass != "secret-1" || !strings.Contains(string(raw), "grant_type=client_credentials") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"jwt-1","token_type":"Bearer","expires_in":3600}`))
		return
	}
	if r.Header.Get("TOKEN") != "access-1" && r.Header.Get("Authorization") != "Bearer jwt-1" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if body, ok := f.byQuery[path+"?"+r.URL.Query().Encode()]; ok {
		f.write(w, body)
		return
	}
	pages, ok := f.pages[path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	// The page is chosen by the page query parameter the fake writes into its X-Next-Page, falling back to the first.
	i := 0
	if p := r.URL.Query().Get("page"); p != "" {
		i = int(p[0] - '0')
	}
	if i >= len(pages) {
		f.write(w, []any{})
		return
	}
	if i == 0 && f.nextPage[path] != "" {
		w.Header().Set("X-Next-Page", f.nextPage[path])
	} else if i+1 < len(pages) {
		q := r.URL.Query()
		q.Set("page", string(rune('0'+i+1)))
		w.Header().Set("X-Next-Page", path+"?"+q.Encode())
	}
	f.write(w, filterDS(pages[i], r.URL.Query().Get("ds_id")))
}

// filterDS keeps the objects of one data source when the request names one, as the relational endpoints' ds_id filter does.
func filterDS(page any, dsID string) any {
	list, ok := page.([]any)
	if !ok || dsID == "" {
		return page
	}
	out := []any{}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if id, ok := m["ds_id"]; ok && fmt.Sprint(id) != dsID {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func (f *fakeAlation) write(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeAlation) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeAlation) seen(path string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.path == path {
			out = append(out, r)
		}
	}
	return out
}

// obj builds a JSON object from key, value pairs.
func obj(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func field(id int, name string, value any) map[string]any {
	return obj("field_id", id, "field_name", name, "value", value)
}

func ref(otype string, oid int) map[string]any { return obj("otype", otype, "oid", oid) }

// seeded returns a fake holding a Snowflake data source with a schema and two tables whose list is split over two pages, a steward, trust flags, a glossary with two related terms, a document and a dataflow, plus the traps: a steward whose display name is an email address, user emails in the user answers, a credential custom field and a data source password.
func seeded() *fakeAlation {
	f := newFake()
	f.pages["/integration/v1/datasource/"] = []any{[]any{
		obj("id", 7, "dbtype", "snowflake", "host", "acme.snowflakecomputing.com", "port", 443, "title", "Snowflake prod", "db_password", "hunter2", "owner_ids", []int{102}),
		obj("id", 9, "dbtype", "sybase", "host", "legacy", "title", "Legacy"),
	}}
	f.pages["/integration/v2/datasource/"] = []any{[]any{}}
	f.pages["/integration/v2/schema/"] = []any{[]any{
		obj("id", 30, "name", "ANALYTICS.RAW", "title", "Raw zone", "description", "<p>Landing tables</p>", "ds_id", 7, "key", "7.ANALYTICS.RAW", "url", "/schema/30/",
			"custom_fields", []any{field(8, "Steward", []any{ref("groupprofile", 4)})}),
	}}
	f.pages["/integration/v2/table/"] = []any{
		[]any{obj("id", 50, "name", "orders", "ds_id", 9, "key", "9.dbo.orders", "schema_name", "dbo"), obj("id", 40, "name", "ORDERS", "title", "Orders", "description", "<p>Every <b>order</b> placed.</p>", "ds_id", 7, "key", "7.ANALYTICS.RAW.ORDERS", "url", "/table/40/",
			"table_type", "TABLE", "schema_id", 30, "schema_name", "ANALYTICS.RAW",
			"custom_fields", []any{
				field(8, "Steward", []any{ref("user", 1), ref("user", 2)}),
				field(10009, "Notes", "<p>Refreshed hourly</p>"),
				field(10010, "Service Account Password", "hunter2"),
				field(10011, "Load command", "COPY INTO x FROM 's3://b' CREDENTIALS=(AWS_KEY_ID='a' token=abc)"),
				field(10012, "Domain", []any{"Finance", "Sales"}),
				obj("field_id", 10001, "field_name", "INDUSTRY", "value", nil, "source_tag_applied_state", "not_applied"),
				field(10013, "Glossary links", []any{ref("glossary_term", 501)}),
			})},
		[]any{obj("id", 41, "name", "DAILY_REVENUE", "ds_id", 7, "key", "7.ANALYTICS.RAW.DAILY_REVENUE", "url", "/table/41/", "table_type", "VIEW", "schema_id", 30, "schema_name", "ANALYTICS.RAW")},
	}
	f.pages["/integration/v2/column/"] = []any{[]any{
		obj("id", 401, "name", "AMOUNT", "column_type", "NUMBER(10,2)", "description", "Order amount", "ds_id", 7, "table_id", 40, "position", 2, "nullable", true),
		obj("id", 400, "name", "ID", "column_type", "NUMBER(38,0)", "ds_id", 7, "table_id", 40, "position", 1, "nullable", false, "index", obj("isPrimaryKey", true)),
		obj("id", 410, "name", "TOTAL", "column_type", "NUMBER(12,2)", "ds_id", 7, "table_id", 41, "position", 1),
	}}
	f.pages["/integration/flag/"] = []any{[]any{
		obj("id", 1, "flag_type", "ENDORSEMENT", "is_propagated", false, "subject", obj("id", 40, "otype", "table", "is_deleted", false), "user", obj("id", 1, "display_name", "Dana Steward")),
		obj("id", 2, "flag_type", "DEPRECATION", "flag_reason", "Use ORDERS", "is_propagated", false, "subject", obj("id", "41", "otype", "table", "is_deleted", false)),
		obj("id", 3, "flag_type", "WARNING", "is_propagated", true, "subject", obj("id", 40, "otype", "table", "is_deleted", false)),
	}}
	f.byQuery["/integration/v2/user/?"+url.Values{"id": {"1", "2"}, "limit": {"100"}, "values": {"id,display_name"}}.Encode()] = []any{
		obj("id", 1, "display_name", "Dana Steward", "email", "dana@example.com"),
		obj("id", 2, "display_name", "lee@example.com", "email", "lee@example.com"),
	}
	f.byQuery["/integration/v1/group/?"+url.Values{"id": {"4"}, "limit": {"100"}, "values": {"id,display_name"}}.Encode()] = []any{
		obj("id", 4, "display_name", "Data Platform", "email", "data-platform@example.com"),
	}
	f.pages["/integration/v2/document/"] = []any{[]any{
		obj("id", 900, "title", "Revenue playbook", "description", "<h2>Why</h2><p>How we count <em>revenue</em>.</p><ul><li>Gross</li></ul>", "parent_folder_id", 80, "document_hub_id", 3,
			"custom_fields", []any{field(8, "Steward", []any{ref("user", 1)}), field(20, "Terms", []any{ref("glossary_term", 502)})}),
		obj("id", 901, "title", "Old page", "deleted", true, "document_hub_id", 3),
	}}
	f.pages["/integration/v2/folder/"] = []any{[]any{obj("id", 80, "title", "Finance", "document_hub_id", 3)}}
	f.pages["/integration/v1/search/"] = []any{obj("total", 1, "results", []any{obj("id", 60, "otype", "glossary_v3", "title", "Sales", "text", "Sales terms")})}
	f.pages["/integration/v2/term/"] = []any{[]any{
		obj("id", 501, "title", "Order", "description", "<p>A confirmed purchase.</p>", "glossary_ids", []int{60},
			"custom_fields", []any{obj("field_id", 15, "value", []any{ref("glossary_term", 502), ref("table", 41)})}),
		obj("id", 502, "title", "Revenue", "description", "Money from orders", "glossary_ids", []int{60}),
	}}
	f.pages["/integration/v2/dataflow/"] = []any{obj(
		"dataflow_objects", []any{obj("id", 1, "external_id", "api/df101", "title", "Daily revenue", "description", "Sums orders", "content", "select sum(amount) from orders", "group_name", "Snowflake-1")},
		"paths", []any{
			[]any{[]any{obj("otype", "table", "key", "7.ANALYTICS.RAW.ORDERS")}, []any{obj("otype", "dataflow", "key", "api/df101")}, []any{obj("otype", "table", "key", "7.ANALYTICS.RAW.DAILY_REVENUE")}},
			[]any{[]any{obj("otype", "column", "key", "7.ANALYTICS.RAW.ORDERS.AMOUNT")}, []any{obj("otype", "dataflow", "key", "api/df101")}, []any{obj("otype", "column", "key", "7.ANALYTICS.RAW.DAILY_REVENUE.TOTAL")}},
			[]any{[]any{obj("otype", "file", "key", "3./landing/a.csv")}, []any{obj("otype", "dataflow", "key", "api/df101")}, []any{obj("otype", "table", "key", "7.ANALYTICS.RAW.ORDERS")}},
		},
	)}
	return f
}
