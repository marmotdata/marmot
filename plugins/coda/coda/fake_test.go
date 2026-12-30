package coda

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/status"
)

const testToken = "test-coda-token"

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  map[string]string
	Auth   string
	Body   map[string]any
}

// fake is a Coda API v1 fake, shaped after Coda's published OpenAPI description (https://coda.io/apis/v1/openapi.json): listings as {items, nextPageToken}, docs with owner and ownerName, pages with parent and authors, tables listed as references and read whole, columns with their format, writes answered 202 with a requestId that /mutationStatus reports, page exports polled until complete and errors as {statusCode, statusMessage, message}. Answers carry the extra fields the real API sends, email addresses and formulas included, so tests can check the plugin drops them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers "METHOD path" with this status.
	fail map[string]int
	// limited answers this many requests with a 429 before serving them.
	limited int

	docs    []map[string]any
	pages   map[string][]map[string]any
	tables  map[string][]map[string]any
	columns map[string][]map[string]any
	rows    map[string][]map[string]any
	texts   map[string]string
	// shared holds each doc's sharing list. A doc without one is shared with its workspace.
	shared map[string][]map[string]any
	// exportPolls is how many polls an export answers inProgress before it completes.
	exportPolls int
	exports     map[string]int
	// mutationPolls is how many polls a change answers completed=false before it completes.
	mutationPolls int
	mutations     map[string]int
	nextID        int
	// pageSize splits listings into pages of this many items.
	pageSize int
	// syncTokens maps a sync token to the rows changed since it was handed out, by table key.
	syncTokens map[string]string
	syncFrom   map[string]int
}

func ref(id, name, link string) map[string]any {
	return map[string]any{"id": id, "type": "x", "name": name, "browserLink": link}
}

func person(name, email string) map[string]any {
	return map[string]any{"@context": "http://schema.org/", "@type": "Person", "name": name, "email": email}
}

func col(id, name, typ string, extra map[string]any) map[string]any {
	format := map[string]any{"type": typ, "isArray": false}
	c := map[string]any{"id": id, "type": "column", "href": "https://coda.io/apis/v1/x", "name": name, "format": format, "formula": "thisRow.Secret E2E-TRAP-FORMULA", "defaultValue": "User()"}
	for k, v := range extra {
		if k == "format" {
			for fk, fv := range v.(map[string]any) {
				format[fk] = fv
			}
			continue
		}
		c[k] = v
	}
	return c
}

func tableHref(docID, tableID string) string {
	return "https://coda.io/apis/v1/docs/" + docID + "/tables/" + tableID
}

func newFake(t *testing.T) *fake {
	f := &fake{
		t: t, fail: map[string]int{}, exports: map[string]int{}, mutations: map[string]int{}, pageSize: 100,
		syncTokens: map[string]string{}, syncFrom: map[string]int{},
	}
	ws := map[string]any{"id": "ws-Acme1", "type": "workspace", "name": "Acme", "browserLink": "https://coda.io/docs?workspaceId=ws-Acme1", "organizationId": "org-1"}
	f.docs = []map[string]any{
		{
			"id": "docA1", "type": "doc", "href": "https://coda.io/apis/v1/docs/docA1", "browserLink": "https://coda.io/d/_ddocA1", "name": "Team handbook",
			"owner": "owner-trap@private.example", "ownerName": "Grace Hopper", "createdAt": "2026-01-02T03:04:05.678Z", "updatedAt": "2026-02-03T04:05:06Z",
			"workspace": ws, "folder": ref("fl-Ops1", "Operations", "https://coda.io/docs?folderId=fl-Ops1"), "workspaceId": "ws-Acme1", "folderId": "fl-Ops1",
			"docSize": map[string]any{"totalRowCount": 12, "tableAndViewCount": 3, "pageCount": 3, "overApiSizeLimit": false},
		},
		{
			"id": "docB2", "type": "doc", "href": "https://coda.io/apis/v1/docs/docB2", "browserLink": "https://coda.io/d/_ddocB2", "name": "Sales tracker",
			"owner": "owner-trap@private.example", "ownerName": "Grace Hopper", "createdAt": "2026-01-05T00:00:00Z", "updatedAt": "2026-01-06T00:00:00Z",
			"workspace": ws, "workspaceId": "ws-Acme1",
		},
	}
	authors := []any{person("Author Trap", "author-trap@private.example")}
	f.pages = map[string][]map[string]any{
		"docA1": {
			{"id": "canvas-Welcome", "type": "page", "name": "Welcome", "subtitle": "Start here", "browserLink": "https://coda.io/d/_ddocA1/_suWelcome", "contentType": "canvas", "isHidden": false, "isEffectivelyHidden": false, "children": []any{ref("canvas-Onboard", "Onboarding", "")}, "authors": authors, "createdBy": authors[0], "createdAt": "2026-01-02T03:04:05Z", "updatedAt": "2026-01-03T00:00:00Z"},
			{"id": "canvas-Onboard", "type": "page", "name": "Onboarding", "browserLink": "https://coda.io/d/_ddocA1/_suOnboard", "contentType": "canvas", "isHidden": true, "isEffectivelyHidden": true, "parent": ref("canvas-Welcome", "Welcome", ""), "children": []any{}, "authors": authors, "updatedBy": authors[0]},
			{"id": "canvas-Embed", "type": "page", "name": "Status page", "browserLink": "https://coda.io/d/_ddocA1/_suEmbed", "contentType": "embed", "isHidden": false, "isEffectivelyHidden": false, "children": []any{}},
		},
		"docB2": {
			{"id": "canvas-Pipe", "type": "page", "name": "Pipeline", "browserLink": "https://coda.io/d/_ddocB2/_suPipe", "contentType": "canvas", "isHidden": false, "isEffectivelyHidden": false, "children": []any{}},
		},
	}
	f.texts = map[string]string{
		"docA1/canvas-Welcome": "# Welcome\r\n\r\nAsk [Ada](mailto:ada-trap@private.example) or write to help-trap@private.example.\n",
		"docA1/canvas-Onboard": "Read the handbook first.\n",
		"docB2/canvas-Pipe":    "Deals move left to right.\n",
	}
	page := func(docID, id, name string) map[string]any {
		return map[string]any{"id": id, "type": "page", "name": name, "browserLink": "https://coda.io/d/_d" + docID + "/_su" + id}
	}
	tref := func(docID, id, name, typ string) map[string]any {
		return map[string]any{"id": id, "type": "table", "tableType": typ, "name": name, "href": tableHref(docID, id), "browserLink": "https://coda.io/d/_d" + docID + "#_tu" + id}
	}
	teams := tref("docA1", "grid-Teams", "Teams", "table")
	teams["parent"] = page("docA1", "canvas-Welcome", "Welcome")
	teams["displayColumn"] = map[string]any{"id": "c-TName", "type": "column", "href": "x"}
	teams["rowCount"] = 4
	teams["layout"] = "default"
	teams["createdAt"] = "2026-01-02T03:04:05Z"
	teams["updatedAt"] = "2026-01-04T00:00:00Z"
	teams["sorts"] = []any{}
	projects := tref("docA1", "grid-Projects", "Projects", "table")
	projects["parent"] = page("docA1", "canvas-Welcome", "Welcome")
	projects["displayColumn"] = map[string]any{"id": "c-PName", "type": "column", "href": "x"}
	projects["rowCount"] = 8
	projects["layout"] = "card"
	projects["createdAt"] = "2026-01-02T03:04:05Z"
	projects["updatedAt"] = "2026-01-05T00:00:00Z"
	active := tref("docA1", "table-Active", "Active teams", "view")
	active["parent"] = page("docA1", "canvas-Onboard", "Onboarding")
	active["parentTable"] = tref("docA1", "grid-Teams", "Teams", "table")
	active["layout"] = "default"
	active["filter"] = map[string]any{"valid": true, "isVolatile": false, "hasUserFormula": false, "hasTodayFormula": false, "hasNowFormula": false}
	active["displayColumn"] = map[string]any{"id": "c-TName", "type": "column", "href": "x"}
	deals := tref("docB2", "grid-Deals", "Deals", "table")
	deals["parent"] = page("docB2", "canvas-Pipe", "Pipeline")
	deals["displayColumn"] = map[string]any{"id": "c-DName", "type": "column", "href": "x"}
	deals["layout"] = "default"
	deals["createdAt"] = "2026-01-05T00:00:00Z"
	deals["updatedAt"] = "2026-01-06T00:00:00Z"
	f.tables = map[string][]map[string]any{"docA1": {teams, projects, active}, "docB2": {deals}}
	f.columns = map[string][]map[string]any{
		"docA1/grid-Teams": {
			col("c-TName", "Name", "text", map[string]any{"display": true, "calculated": false}),
			col("c-TLead", "Lead", "person", nil),
		},
		"docA1/grid-Projects": {
			col("c-PName", "Name", "text", map[string]any{"display": true}),
			col("c-PStatus", "Status", "select", map[string]any{"format": map[string]any{"options": []any{map[string]any{"name": "Planned", "backgroundColor": "#fff"}, map[string]any{"name": "Active"}}}}),
			col("c-PTeam", "Team", "lookup", map[string]any{"format": map[string]any{"table": tref("docA1", "grid-Teams", "Teams", "table")}}),
			col("c-PContact", "Contact", "email", nil),
			col("c-POpen", "Open tasks", "number", map[string]any{"calculated": true}),
			col("c-PBudget", "Budget", "currency", nil),
		},
		"docB2/grid-Deals": {
			col("c-DName", "Name", "text", map[string]any{"display": true}),
			col("c-DProject", "Project", "lookup", map[string]any{"format": map[string]any{"isArray": true, "table": tref("docA1", "grid-Projects", "Projects", "table")}}),
			col("c-DGone", "Old list", "lookup", map[string]any{"format": map[string]any{"table": tref("docZ9", "grid-Gone", "Gone", "table")}}),
		},
	}
	f.rows = map[string][]map[string]any{
		"docA1/grid-Projects": {
			{"id": "i-Row1", "type": "row", "name": "Migration", "index": 0, "browserLink": "x", "createdAt": "2026-01-02T00:00:00Z", "updatedAt": "2026-01-03T00:00:00Z",
				"values": map[string]any{"c-PName": "Migration", "c-PStatus": "Planned", "c-PTeam": "Data", "c-PContact": "row-trap@private.example", "c-POpen": 3, "c-PBudget": 1200.5}},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/apis/v1", sleep: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (f *fake) lastBody(method, path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Method == method && f.requests[i].Path == path {
			return f.requests[i].Body
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func codaError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"statusCode": code, "statusMessage": http.StatusText(code), "message": msg})
}

// listing pages items with the fake's page size, using the item index as the page token.
func (f *fake) listing(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	start := 0
	if tok := r.URL.Query().Get("pageToken"); tok != "" {
		_, _ = fmt.Sscanf(tok, "p%d", &start)
	}
	end := min(start+f.pageSize, len(items))
	out := map[string]any{"items": items[start:end], "href": "x"}
	if end < len(items) {
		out["nextPageToken"] = fmt.Sprintf("p%d", end)
	}
	writeJSON(w, http.StatusOK, out)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: map[string]string{}, Auth: r.Header.Get("Authorization")}
	for k, v := range r.URL.Query() {
		rec.Query[k] = v[0]
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &rec.Body)
		}
	}
	f.requests = append(f.requests, rec)

	if strings.HasPrefix(r.URL.Path, "/blobs/") {
		key := strings.TrimPrefix(r.URL.Path, "/blobs/")
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = io.WriteString(w, f.texts[key])
		return
	}
	if rec.Auth != "Bearer "+testToken {
		codaError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "1")
		codaError(w, http.StatusTooManyRequests, "Too Many Requests")
		return
	}
	if code, ok := f.fail[r.Method+" "+r.URL.Path]; ok {
		codaError(w, code, "refused by the test")
		return
	}
	p := strings.Split(strings.TrimPrefix(r.URL.Path, "/apis/v1/"), "/")
	switch {
	case r.Method == http.MethodGet && len(p) == 1 && p[0] == "docs":
		items := f.docs
		if ws := r.URL.Query().Get("workspaceId"); ws != "" {
			items = nil
			for _, d := range f.docs {
				if d["workspaceId"] == ws {
					items = append(items, d)
				}
			}
		}
		f.listing(w, r, items)
	case r.Method == http.MethodGet && len(p) == 2 && p[0] == "docs":
		for _, d := range f.docs {
			if d["id"] == p[1] {
				writeJSON(w, http.StatusOK, d)
				return
			}
		}
		codaError(w, http.StatusNotFound, "Not Found")
	case r.Method == http.MethodGet && len(p) == 4 && p[2] == "acl" && p[3] == "permissions":
		perms, ok := f.shared[p[1]]
		if !ok {
			perms = withWorkspace
		}
		f.listing(w, r, perms)
	case r.Method == http.MethodGet && len(p) == 3 && p[2] == "pages":
		f.listing(w, r, f.pages[p[1]])
	case r.Method == http.MethodPost && len(p) == 5 && p[2] == "pages" && p[4] == "export":
		f.nextID++
		id := fmt.Sprintf("exp%d", f.nextID)
		f.exports[id] = 0
		writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": "inProgress", "href": "x"})
	case r.Method == http.MethodGet && len(p) == 6 && p[2] == "pages" && p[4] == "export":
		n := f.exports[p[5]]
		f.exports[p[5]] = n + 1
		if n < f.exportPolls {
			writeJSON(w, http.StatusOK, map[string]any{"id": p[5], "status": "inProgress", "href": "x"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": p[5], "status": "complete", "href": "x", "downloadLink": f.srv.URL + "/blobs/" + p[1] + "/" + p[3]})
	case r.Method == http.MethodGet && len(p) == 3 && p[2] == "tables":
		var refs []map[string]any
		for _, t := range f.tables[p[1]] {
			refs = append(refs, map[string]any{"id": t["id"], "type": "table", "tableType": t["tableType"], "name": t["name"], "href": t["href"], "browserLink": t["browserLink"], "parent": t["parent"]})
		}
		f.listing(w, r, refs)
	case r.Method == http.MethodGet && len(p) == 4 && p[2] == "tables":
		for _, t := range f.tables[p[1]] {
			if t["id"] == p[3] {
				writeJSON(w, http.StatusOK, t)
				return
			}
		}
		codaError(w, http.StatusNotFound, "Not Found")
	case r.Method == http.MethodGet && len(p) == 5 && p[4] == "columns":
		f.listing(w, r, f.columns[p[1]+"/"+p[3]])
	case len(p) == 5 && p[4] == "rows":
		f.serveRows(w, r, p[1]+"/"+p[3], rec)
	case len(p) == 6 && p[4] == "rows":
		f.serveRow(w, r, p[1]+"/"+p[3], p[5], rec)
	case r.Method == http.MethodGet && len(p) == 2 && p[0] == "mutationStatus":
		n, ok := f.mutations[p[1]]
		if !ok {
			codaError(w, http.StatusNotFound, "Not Found")
			return
		}
		f.mutations[p[1]] = n + 1
		writeJSON(w, http.StatusOK, map[string]any{"completed": n >= f.mutationPolls})
	default:
		codaError(w, http.StatusNotFound, "no route "+r.Method+" "+r.URL.Path)
	}
}

func (f *fake) mutation() string {
	f.nextID++
	id := fmt.Sprintf("req-%d", f.nextID)
	f.mutations[id] = 0
	return id
}

func (f *fake) serveRows(w http.ResponseWriter, r *http.Request, key string, rec recorded) {
	switch r.Method {
	case http.MethodGet:
		rows := f.rows[key]
		q := r.URL.Query()
		if tok := q.Get("syncToken"); tok != "" {
			from, ok := f.syncFrom[tok]
			if !ok || f.syncTokens[tok] != key {
				codaError(w, http.StatusBadRequest, "bad sync token")
				return
			}
			rows = rows[min(from, len(rows)):]
		}
		if n := q.Get("limit"); n == "10" && len(rows) > 10 {
			rows = rows[:10]
		}
		f.nextID++
		tok := fmt.Sprintf("sync%d", f.nextID)
		f.syncTokens[tok] = key
		f.syncFrom[tok] = len(f.rows[key])
		writeJSON(w, http.StatusOK, map[string]any{"items": rows, "href": "x", "nextSyncToken": tok})
	case http.MethodPost:
		f.nextID++
		id := fmt.Sprintf("i-New%d", f.nextID)
		values := map[string]any{}
		rows, _ := rec.Body["rows"].([]any)
		if len(rows) == 1 {
			cells, _ := rows[0].(map[string]any)["cells"].([]any)
			for _, c := range cells {
				m := c.(map[string]any)
				values[m["column"].(string)] = m["value"]
			}
		}
		f.rows[key] = append(f.rows[key], map[string]any{"id": id, "type": "row", "name": values["c-PName"], "createdAt": "2026-03-01T00:00:00Z", "updatedAt": "2026-03-01T00:00:00Z", "values": values})
		writeJSON(w, http.StatusAccepted, map[string]any{"requestId": f.mutation(), "addedRowIds": []string{id}})
	default:
		codaError(w, http.StatusMethodNotAllowed, "no")
	}
}

func (f *fake) serveRow(w http.ResponseWriter, r *http.Request, key, rowID string, rec recorded) {
	i := -1
	for j, row := range f.rows[key] {
		if row["id"] == rowID {
			i = j
		}
	}
	if i < 0 {
		codaError(w, http.StatusNotFound, "Not Found")
		return
	}
	row := f.rows[key][i]
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, row)
	case http.MethodPut:
		cells, _ := rec.Body["row"].(map[string]any)["cells"].([]any)
		values := row["values"].(map[string]any)
		for _, c := range cells {
			m := c.(map[string]any)
			values[m["column"].(string)] = m["value"]
		}
		row["updatedAt"] = "2026-03-02T00:00:00Z"
		writeJSON(w, http.StatusAccepted, map[string]any{"requestId": f.mutation(), "id": rowID})
	case http.MethodDelete:
		f.rows[key] = append(f.rows[key][:i], f.rows[key][i+1:]...)
		writeJSON(w, http.StatusAccepted, map[string]any{"requestId": f.mutation(), "id": rowID})
	}
}

func grant(access string, principal map[string]any) map[string]any {
	return map[string]any{"id": "AclXyz", "access": access, "principal": principal}
}

var (
	withPaula     = []map[string]any{grant("write", map[string]any{"type": "email", "email": "paula-trap@private.example"}), grant("readonly", map[string]any{"type": "internalAccess", "internalAccessType": "support"})}
	withWorkspace = append([]map[string]any{grant("write", map[string]any{"type": "workspace", "workspaceId": "ws-Acme1"})}, withPaula...)
)

func codeOf(err error) string {
	return status.Code(err).String()
}

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), config)
	require.NoError(t, err)
	return res
}
