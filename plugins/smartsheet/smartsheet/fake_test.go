package smartsheet

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/status"
)

const testToken = "test-token"

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  map[string]string
	Body   any
}

// fake is a Smartsheet API 2.0 fake, shaped after Smartsheet's published OpenAPI reference (https://developers.smartsheet.com/_bundle/api/smartsheet/openapi.yaml): token-paginated listings with data and lastKey, page-based column and cross-sheet reference listings, errors as {"errorCode", "message", "refId"} and the rate limit as a 429 with error code 4003. Every answer carries the extra fields the real API sends, email addresses, cell values and widget contents included, so tests can check the plugin drops them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers a path with this status.
	fail map[string]int
	// limited answers this many requests with a 429 before serving them.
	limited int

	workspaces []map[string]any
	children   map[string][]map[string]any
	columns    map[string][]map[string]any
	crossRefs  map[string][]map[string]any
	scopes     map[string][]map[string]any
	sights     map[string]map[string]any
	paths      map[string]map[string]any
	versions   map[string]int
	rows       map[string][]map[string]any
	nextRow    int
	discussion []recorded
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, nextRow: 7100, versions: map[string]int{"3001": 41, "3002": 7, "3003": 2, "3004": 3}}
	ws := func(id int, name, level string) map[string]any {
		return map[string]any{"id": id, "name": name, "accessLevel": level, "permalink": "https://app.smartsheet.com/workspaces/w" + strconv.Itoa(id)}
	}
	f.workspaces = []map[string]any{ws(1001, "Operations", "OWNER"), ws(1002, "Finance", "ADMIN")}
	ch := func(id int, name, kind, level string) map[string]any {
		m := map[string]any{
			"id": id, "name": name, "resourceType": kind, "permalink": "https://app.smartsheet.com/" + kind + "s/x" + strconv.Itoa(id),
			"createdAt": "2026-01-05T09:00:00Z", "modifiedAt": time.Now().UTC().Format(time.RFC3339),
		}
		if kind != "folder" {
			m["accessLevel"] = level
		}
		return m
	}
	f.children = map[string][]map[string]any{
		"/workspaces/1001": {ch(2001, "Projects", "folder", ""), ch(3001, "Project tracker", "sheet", "OWNER"), ch(4001, "Weekly status", "report", "OWNER"), ch(5001, "Ops dashboard", "sight", "VIEWER")},
		"/folders/2001":    {ch(2002, "Archive", "folder", ""), ch(3002, "Budget lines", "sheet", "EDITOR")},
		"/folders/2002":    {ch(3003, "Old tracker", "sheet", "VIEWER")},
		"/workspaces/1002": {ch(3004, "Invoices", "sheet", "ADMIN")},
	}
	var statuses []any
	for i := range 55 {
		statuses = append(statuses, "Option "+strconv.Itoa(i))
	}
	f.columns = map[string][]map[string]any{
		"3001": {
			{"id": 6001, "index": 0, "title": "Task Name", "type": "TEXT_NUMBER", "primary": true, "validation": false, "version": 0, "width": 150},
			{"id": 6002, "index": 1, "title": "Status", "type": "PICKLIST", "options": []any{"Open", "Done", "Open"}, "description": "Where the task is"},
			{"id": 6003, "index": 2, "title": "Assigned To", "type": "CONTACT_LIST", "contactOptions": []any{map[string]any{"email": "jane@private.example", "name": "Jane Roe"}}},
			{"id": 6004, "index": 3, "title": "Due", "type": "DATE"},
			{"id": 6005, "index": 4, "title": "Done", "type": "CHECKBOX", "symbol": "STAR"},
			{"id": 6006, "index": 5, "title": "Escalate to", "type": "TEXT_NUMBER", "formula": `=IF(Done@row, "boss@private.example", "")`},
			{"id": 6007, "index": 6, "title": "Created By", "type": "CONTACT_LIST", "systemColumnType": "CREATED_BY"},
			{"id": 6008, "index": 7, "title": "Watchers", "type": "MULTI_CONTACT_LIST", "hidden": true},
			{"id": 6009, "index": 8, "title": "Tier", "type": "PICKLIST", "options": statuses, "locked": true},
		},
		"3002": {{"id": 6101, "index": 0, "title": "Line", "type": "TEXT_NUMBER", "primary": true}, {"id": 6102, "index": 1, "title": "Amount", "type": "TEXT_NUMBER"}},
		"3003": {{"id": 6201, "index": 0, "title": "Name", "type": "TEXT_NUMBER", "primary": true}},
		"3004": {{"id": 6301, "index": 0, "title": "Invoice", "type": "TEXT_NUMBER", "primary": true}},
	}
	f.crossRefs = map[string][]map[string]any{
		"3002": {
			{"id": 1, "name": "Tracker range", "sourceSheetId": 3001, "startColumnId": 6001, "endColumnId": 6002, "status": "OK"},
			{"id": 2, "name": "Elsewhere", "sourceSheetId": 9999, "status": "OK"},
		},
	}
	f.scopes = map[string][]map[string]any{
		"4001": {{"assetType": "sheet", "assetId": 3001}, {"assetType": "sheet", "assetId": 3002}, {"assetType": "workspace", "assetId": 1002}},
	}
	f.sights = map[string]map[string]any{
		"5001": {"id": 5001, "name": "Ops dashboard", "columnCount": 4, "widgets": []any{
			map[string]any{"id": 1, "type": "CHART", "title": "Burn", "contents": map[string]any{"type": "CHART", "sheetId": 3001, "series": []any{map[string]any{"title": "TRAP-SERIES"}}}},
			map[string]any{"id": 2, "type": "METRIC", "contents": map[string]any{"type": "METRIC", "sheetId": 3002, "cellData": []any{map[string]any{"cell": map[string]any{"value": "TRAP-CELL", "displayValue": "TRAP-CELL"}}}}},
			map[string]any{"id": 3, "type": "SHORTCUTLIST", "contents": map[string]any{"type": "SHORTCUTLIST", "shortcutData": []any{map[string]any{"label": "Report", "hyperlink": map[string]any{"interactionType": "SMARTSHEET_ITEM", "reportId": 4001, "url": "https://app.smartsheet.com/reports/x"}}}}},
			map[string]any{"id": 4, "type": "RICHTEXT", "contents": map[string]any{"type": "RICHTEXT", "htmlContent": "<p>TRAP-HTML jane@private.example</p>"}},
		}},
	}
	f.paths = map[string]map[string]any{
		"3001": {"id": 1001, "name": "Operations", "sheets": []any{map[string]any{"id": 3001, "name": "Project tracker"}}},
		"3004": {"id": 1002, "name": "Finance", "sheets": []any{map[string]any{"id": 3004, "name": "Invoices"}}},
	}
	f.rows = map[string][]map[string]any{
		"3001": {
			{"id": 7001, "rowNumber": 1, "createdAt": "2026-01-05T10:00:00Z", "modifiedAt": "2026-01-05T10:00:00Z", "createdBy": map[string]any{"email": "jane@private.example"}, "cells": []any{
				map[string]any{"columnId": 6001, "value": "Launch", "displayValue": "Launch"},
				map[string]any{"columnId": 6002, "value": "Open", "displayValue": "Open"},
				map[string]any{"columnId": 6003, "value": "jane@private.example", "displayValue": "Jane Roe"},
				map[string]any{"columnId": 6005, "value": false},
				map[string]any{"columnId": 6006, "value": "", "formula": `=IF(Done@row, "boss@private.example", "")`},
			}},
			{"id": 7002, "rowNumber": 2, "createdAt": "2026-01-05T10:05:00Z", "cells": []any{
				map[string]any{"columnId": 6001, "value": 42, "displayValue": "42"},
			}},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/2.0", sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fake) requestPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (f *fake) lastBody(method, path string) any {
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

func apiErr(w http.ResponseWriter, code, errorCode int, msg string) {
	writeJSON(w, code, map[string]any{"errorCode": errorCode, "message": msg, "refId": "abc123"})
}

func orEmpty[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func (f *fake) rowByID(sheetID, rowID string) map[string]any {
	for _, r := range f.rows[sheetID] {
		if strconv.Itoa(toInt(r["id"])) == rowID {
			return r
		}
	}
	return nil
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/2.0")
	rec := recorded{Method: r.Method, Path: path, Query: map[string]string{}}
	for k := range r.URL.Query() {
		rec.Query[k] = r.URL.Query().Get(k)
	}
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		_ = dec.Decode(&rec.Body)
	}
	f.requests = append(f.requests, rec)

	if r.Header.Get("Authorization") != "Bearer "+testToken {
		apiErr(w, http.StatusUnauthorized, 1002, "Your Access Token is invalid.")
		return
	}
	if f.limited > 0 {
		f.limited--
		apiErr(w, http.StatusTooManyRequests, 4003, "Rate limit exceeded.")
		return
	}
	if code, ok := f.fail[path]; ok {
		apiErr(w, code, 1004, "You are not authorized to perform this action.")
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && path == "/workspaces":
		// Two pages, to exercise lastKey.
		if rec.Query["lastKey"] == "" {
			writeJSON(w, 200, map[string]any{"data": f.workspaces[:1], "lastKey": "page2"})
			return
		}
		writeJSON(w, 200, map[string]any{"data": f.workspaces[1:]})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "children":
		var out []map[string]any
		types := rec.Query["childrenResourceTypes"]
		for _, c := range f.children["/"+parts[0]+"/"+parts[1]] {
			if strings.Contains(types, c["resourceType"].(string)+"s") {
				out = append(out, c)
			}
		}
		writeJSON(w, 200, map[string]any{"data": orEmpty(out)})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "sheets" && parts[2] == "columns":
		cols, ok := f.columns[parts[1]]
		if !ok {
			apiErr(w, 404, 1006, "Not Found")
			return
		}
		writeJSON(w, 200, map[string]any{"pageNumber": 1, "pageSize": len(cols), "totalPages": 1, "totalCount": len(cols), "data": cols})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "sheets" && parts[2] == "crosssheetreferences":
		refs := orEmpty(f.crossRefs[parts[1]])
		writeJSON(w, 200, map[string]any{"pageNumber": 1, "totalPages": 1, "totalCount": len(refs), "data": refs})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "reports" && parts[2] == "scope":
		writeJSON(w, 200, map[string]any{"data": orEmpty(f.scopes[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "sights":
		s, ok := f.sights[parts[1]]
		if !ok {
			apiErr(w, 404, 1006, "Not Found")
			return
		}
		writeJSON(w, 200, s)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "sheets" && parts[2] == "version":
		v, ok := f.versions[parts[1]]
		if !ok {
			apiErr(w, 404, 1006, "Not Found")
			return
		}
		writeJSON(w, 200, map[string]any{"version": v})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "sheets" && parts[2] == "path":
		p, ok := f.paths[parts[1]]
		if !ok {
			apiErr(w, 404, 1006, "Not Found")
			return
		}
		writeJSON(w, 200, p)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "sheets" && parts[2] == "rows":
		row := f.rowByID(parts[1], parts[3])
		if row == nil {
			apiErr(w, 404, 1006, "Not Found")
			return
		}
		out := map[string]any{"sheetId": toInt(json.Number(parts[1])), "version": f.versions[parts[1]], "accessLevel": "OWNER"}
		for k, v := range row {
			out[k] = v
		}
		writeJSON(w, 200, out)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "sheets":
		rows := f.rows[parts[1]]
		if since := rec.Query["rowsModifiedSince"]; since != "" {
			cut, _ := time.Parse(time.RFC3339, since)
			var kept []map[string]any
			for _, row := range rows {
				at, _ := time.Parse(time.RFC3339, row["createdAt"].(string))
				if !at.Before(cut) {
					kept = append(kept, row)
				}
			}
			rows = kept
		}
		if n, err := strconv.Atoi(rec.Query["pageSize"]); err == nil && len(rows) > n {
			rows = rows[:n]
		}
		writeJSON(w, 200, map[string]any{"id": parts[1], "name": "Project tracker", "owner": "jane@private.example", "version": f.versions[parts[1]], "columns": f.columns[parts[1]], "rows": orEmpty(rows)})
	case len(parts) == 3 && parts[0] == "sheets" && parts[2] == "rows":
		f.versions[parts[1]]++
		switch r.Method {
		case http.MethodPost:
			body, _ := rec.Body.([]any)
			first, _ := body[0].(map[string]any)
			f.nextRow++
			row := map[string]any{"id": f.nextRow, "rowNumber": len(f.rows[parts[1]]) + 1, "createdAt": "2026-01-06T10:00:00Z", "cells": first["cells"]}
			f.rows[parts[1]] = append(f.rows[parts[1]], row)
			writeJSON(w, 200, map[string]any{"message": "SUCCESS", "resultCode": 0, "version": f.versions[parts[1]], "result": []any{map[string]any{"id": f.nextRow, "sheetId": parts[1], "rowNumber": row["rowNumber"]}}})
		case http.MethodPut:
			body, _ := rec.Body.([]any)
			upd, _ := body[0].(map[string]any)
			row := f.rowByID(parts[1], string(upd["id"].(json.Number)))
			for _, c := range upd["cells"].([]any) {
				cm := c.(map[string]any)
				cells, _ := row["cells"].([]any)
				found := false
				for _, existing := range cells {
					em := existing.(map[string]any)
					if strconv.Itoa(toInt(em["columnId"])) == string(cm["columnId"].(json.Number)) {
						em["value"], em["displayValue"] = cm["value"], nil
						delete(em, "displayValue")
						found = true
					}
				}
				if !found {
					row["cells"] = append(cells, map[string]any{"columnId": cm["columnId"], "value": cm["value"]})
				}
			}
			writeJSON(w, 200, map[string]any{"message": "SUCCESS", "resultCode": 0, "version": f.versions[parts[1]], "result": []any{row}})
		case http.MethodDelete:
			var kept []map[string]any
			for _, row := range f.rows[parts[1]] {
				if strconv.Itoa(toInt(row["id"])) != rec.Query["ids"] {
					kept = append(kept, row)
				}
			}
			f.rows[parts[1]] = kept
			writeJSON(w, 200, map[string]any{"message": "SUCCESS", "resultCode": 0, "version": f.versions[parts[1]], "result": []any{rec.Query["ids"]}})
		}
	case r.Method == http.MethodPost && parts[len(parts)-1] == "discussions":
		f.versions[parts[1]]++
		f.discussion = append(f.discussion, rec)
		writeJSON(w, 200, map[string]any{"message": "SUCCESS", "resultCode": 0, "version": f.versions[parts[1]], "result": map[string]any{"id": 8001, "title": "x", "comments": []any{}}})
	default:
		apiErr(w, 404, 1006, "Not Found")
	}
}

func codeOf(err error) string {
	return status.Code(err).String()
}

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), config)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	return res
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }
