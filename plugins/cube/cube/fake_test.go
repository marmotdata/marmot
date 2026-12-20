package cube

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const testSecret = "unit-test-cube-secret"

// fake is an in-process Cube REST API. Its meta is testdata/meta.json, the extended meta of Cube v1.8 for the model in test/e2e/plugins/cube/fixture/model; /sql answers are written here in the shape Cube sends, keyed by the query's first member.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	meta     []byte
	sql      map[string]string
	sqlFail  map[string]int
	load     []string
	jobs     []map[string]any
	jobState string
	requests []string
	bodies   []string
	claims   []map[string]any
	headers  []http.Header
}

func newFake(t *testing.T) *fake {
	t.Helper()
	meta, err := os.ReadFile("testdata/meta.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{meta: meta, sqlFail: map[string]int{}, jobState: "done", sql: map[string]string{
		"customers.id":  `{"sql":{"external":false,"sql":["SELECT \"customers\".id \"customers__id\" \nFROM  shop.customers  AS \"customers\"\nGROUP BY 1\nORDER BY  1  ASC\nLIMIT 1",[]],"preAggregations":[],"dataSource":"default"}}`,
		"line_items.id": `{"sql":{"external":false,"sql":["SELECT \"line_items\".id \"line_items__id\" \nFROM  shop.line_items  AS \"line_items\"\nGROUP BY 1\nORDER BY  1  ASC\nLIMIT 1",[]],"preAggregations":[],"dataSource":"default"}}`,
		// A query a pre-aggregation answers reads its table, and the source is in the pre-aggregation's own SQL.
		"orders.id":    `{"sql":{"external":true,"sql":["SELECT \"orders__id\" FROM dev_pre_aggregations.orders_daily_by_status AS \"orders__daily_by_status\" LIMIT 1",[]],"preAggregations":[{"preAggregationId":"orders.daily_by_status","tableName":"dev_pre_aggregations.orders_daily_by_status","sql":["SELECT \"orders\".status \"orders__status\", count(\"orders\".id) \"orders__count\" \nFROM  shop.orders  AS \"orders\"\nGROUP BY 1",[]]}],"dataSource":"default"}}`,
		"orders.count": `{"sql":{"external":false,"sql":["SELECT count(\"orders\".id) \"orders__count\" FROM shop.orders AS \"orders\" WHERE (\"orders\".status = $1) LIMIT 10",["completed"]],"preAggregations":[],"dataSource":"default"}}`,
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/cubejs-api/v1")
	f.requests = append(f.requests, r.Method+" "+path)
	f.bodies = append(f.bodies, string(body))
	f.headers = append(f.headers, r.Header.Clone())
	claims, ok := verify(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"Invalid token"}`)
		return
	}
	f.claims = append(f.claims, claims)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && path == "/meta" && r.URL.Query().Get("extended") == "true":
		_, _ = w.Write(f.meta)
	case r.Method == http.MethodPost && path == "/sql":
		var in struct {
			Query semanticQuery `json:"query"`
		}
		_ = json.Unmarshal(body, &in)
		key := first(in.Query)
		if code := f.sqlFail[key]; code != 0 {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, `{"error":"Not allowed\nat stack"}`)
			return
		}
		ans, ok := f.sql[key]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"UserError","error":"no answer for `+key+`"}`)
			return
		}
		_, _ = io.WriteString(w, ans)
	case r.Method == http.MethodPost && path == "/load":
		if len(f.load) == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ans := f.load[0]
		if len(f.load) > 1 {
			f.load = f.load[1:]
		}
		_, _ = io.WriteString(w, ans)
	case r.Method == http.MethodPost && path == "/pre-aggregations/jobs":
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		f.jobs = append(f.jobs, in)
		if in["action"] == "post" {
			_, _ = io.WriteString(w, `["tok-1"]`)
			return
		}
		_, _ = io.WriteString(w, `{"tok-1":{"table":"dev_pre_aggregations.orders_daily_by_status_abc","status":"`+f.jobState+`","selector":{}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}
}

func first(q semanticQuery) string {
	for _, l := range [][]string{q.Dimensions, q.Measures} {
		if len(l) > 0 {
			return l[0]
		}
	}
	return ""
}

// verify checks an HS256 token the way Cube does, signed with testSecret and not expired.
func verify(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil, false
	}
	if exp, _ := claims["exp"].(float64); int64(exp) < time.Now().Unix() {
		return nil, false
	}
	return claims, true
}

func (f *fake) source() *Source {
	return &Source{httpClient: f.srv.Client()}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{
		"base_url":   f.srv.URL,
		"api_secret": testSecret,
		"db_type":    "postgres",
		"db_name":    "shop",
		"db_host":    "PG.internal",
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) requestLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}
