package snowflake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeTable is a canned statement result: column names, each with a type, and rows of string cells where nil is NULL.
type fakeTable struct {
	cols []column
	rows [][]*string
}

func s(v string) *string { return &v }

// tbl builds a result whose columns are all text unless the name carries a ":type" suffix, such as "ROW_COUNT:fixed".
func tbl(names string, rows ...[]*string) fakeTable {
	var cols []column
	for _, n := range strings.Split(names, ",") {
		n = strings.TrimSpace(n)
		typ := "text"
		if name, t, ok := strings.Cut(n, ":"); ok {
			n, typ = name, t
		}
		cols = append(cols, column{Name: n, Type: typ})
	}
	return fakeTable{cols: cols, rows: rows}
}

func r(cells ...string) []*string {
	out := make([]*string, len(cells))
	for i, c := range cells {
		if c != "\x00" {
			out[i] = s(c)
		}
	}
	return out
}

// null is a NULL cell for r.
const null = "\x00"

type fakeRequest struct {
	Marker   string
	SQL      string
	Body     submitBody
	Header   http.Header
	Query    string
	Retry    bool
	Database string
}

// fakeSnowflake answers the SQL API from canned results keyed by marker, or by marker and database as "marker@DB".
type fakeSnowflake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	results map[string]fakeTable
	errors  map[string]int
	seen    []fakeRequest
	// hook, when set, may answer a request itself.
	hook func(w http.ResponseWriter, req fakeRequest) bool
}

var dbInStatement = regexp.MustCompile(`(?:FROM|IN DATABASE|IN SCHEMA) "((?:[^"]|"")+)"`)

func newFake(t *testing.T) *fakeSnowflake {
	f := &fakeSnowflake{t: t, results: map[string]fakeTable{}, errors: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSnowflake) serve(w http.ResponseWriter, hr *http.Request) {
	req := fakeRequest{Header: hr.Header.Clone(), Query: hr.URL.RawQuery, Retry: hr.URL.Query().Get("retry") == "true"}
	if hr.Method == http.MethodPost && hr.URL.Path == "/api/v2/statements" {
		if err := json.NewDecoder(hr.Body).Decode(&req.Body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		req.SQL = req.Body.Statement
		req.Marker = marker(req.SQL)
		if m := dbInStatement.FindStringSubmatch(req.SQL); m != nil {
			req.Database = strings.ReplaceAll(m[1], `""`, `"`)
		}
	} else {
		req.Marker = hr.Method + " " + hr.URL.Path
	}
	f.mu.Lock()
	f.seen = append(f.seen, req)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil && hook(w, req) {
		return
	}
	if code, ok := f.errors[req.Marker]; ok {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "002003", "message": "SQL compilation error: canned failure"})
		return
	}
	res, ok := f.results[req.Marker+"@"+req.Database]
	if !ok {
		res, ok = f.results[req.Marker]
	}
	if !ok {
		// An unconfigured statement returns no rows, as an empty account would.
		res = fakeTable{cols: []column{{Name: "NAME", Type: "text"}}}
	}
	writeResult(w, http.StatusOK, res)
}

func writeResult(w http.ResponseWriter, status int, res fakeTable) {
	rows := res.rows
	if rows == nil {
		rows = [][]*string{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code":            "090001",
		"statementHandle": "01b2-handle",
		"resultSetMetaData": map[string]any{
			"numRows":       len(rows),
			"format":        "jsonv2",
			"rowType":       res.cols,
			"partitionInfo": []map[string]any{{"rowCount": len(rows)}},
		},
		"data": rows,
	})
}

func (f *fakeSnowflake) requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.seen...)
}

func (f *fakeSnowflake) markers() []string {
	var out []string
	for _, r := range f.requests() {
		out = append(out, r.Marker)
	}
	return out
}

// config is a token config pointing at the fake.
func (f *fakeSnowflake) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"account": "myorg-test", "token": "pat-secret", "url": f.srv.URL, "warehouse": "MARMOT_WH", "role": "MARMOT_READER"}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func testSource() *Source {
	return &Source{sleep: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
}
