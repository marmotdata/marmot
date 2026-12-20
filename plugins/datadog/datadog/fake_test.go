package datadog

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	testAPIKey = "0123456789abcdef0123456789abcdef"
	testAppKey = "abcdef0123456789abcdef0123456789abcdef01"
	testOAuth  = "dd-oauth-access-token"
)

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  string
	APIKey string
	AppKey string
	Auth   string
	Agent  string
	Body   map[string]any
}

// fake is a Datadog API fake, shaped after Datadog's published OpenAPI descriptions (DataDog/datadog-api-client-go .generator/schemas v1 and v2): JSON:API documents under data for v2, plain arrays and objects for v1, errors as {"errors": [...]}.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers this path with the status.
	fail map[string]int

	teams, entities, schemas, relations, slos, dashboards, notebooks []map[string]any
	monitors                                                         []map[string]any
	downtimes                                                        map[string]map[string]any
	matches                                                          map[string][]map[string]any
	events                                                           []map[string]any
	history                                                          map[string]any
	nextID                                                           int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, downtimes: map[string]map[string]any{}, matches: map[string][]map[string]any{}, nextID: 100}
	f.teams = []map[string]any{
		{"id": "team-payments", "type": "team", "attributes": map[string]any{"name": "Payments", "handle": "payments", "description": "Runs checkout", "user_count": 4}},
		{"id": "team-platform", "type": "team", "attributes": map[string]any{"name": "Platform", "handle": "platform", "description": nil, "user_count": 9}},
	}
	f.entities = []map[string]any{
		entityDoc("e-checkout", "service", "checkout-api", "default", "payments", "s-checkout"),
		entityDoc("e-orders-db", "datastore", "orders-db", "default", "payments", "s-orders-db"),
		entityDoc("e-events", "queue", "order-events", "default", "platform", "s-events"),
		entityDoc("e-shop", "system", "shop", "default", "payments", "s-shop"),
		entityDoc("e-discovered", "service", "legacy-cron", "default", "", ""),
		entityDoc("e-custom", "frontend", "web", "default", "", ""),
	}
	f.schemas = []map[string]any{
		schemaDoc("s-checkout", map[string]any{
			"apiVersion": "v3", "kind": "service",
			"metadata": map[string]any{
				"name": "checkout-api", "displayName": "Checkout API", "description": "Takes payments", "owner": "payments",
				"additionalOwners": []any{map[string]any{"name": "platform", "type": "operator"}},
				"links":            []any{map[string]any{"name": "Runbook", "type": "runbook", "url": "https://wiki.example.com/checkout"}, map[string]any{"name": "Bad", "type": "doc", "url": "javascript:alert(1)"}},
				"contacts":         []any{map[string]any{"type": "slack", "contact": "https://example.slack.com/archives/C1"}},
				"tags":             []any{"env:prod", "env:prod"},
			},
			"spec":         map[string]any{"type": "web", "tier": "1", "lifecycle": "production", "languages": []any{"go"}, "dependsOn": []any{"datastore:orders-db"}},
			"integrations": map[string]any{"pagerduty": map[string]any{"serviceURL": "https://example.pagerduty.com/service-directory/PSVC001"}},
		}),
		schemaDoc("s-orders-db", map[string]any{"apiVersion": "v3", "kind": "datastore", "metadata": map[string]any{"name": "orders-db", "owner": "payments"}, "spec": map[string]any{"type": "postgres", "lifecycle": "production"}}),
		schemaDoc("s-events", map[string]any{"apiVersion": "v3", "kind": "queue", "metadata": map[string]any{"name": "order-events", "owner": "platform"}, "spec": map[string]any{"type": "kafka"}}),
		schemaDoc("s-shop", map[string]any{"apiVersion": "v3", "kind": "system", "metadata": map[string]any{"name": "shop", "owner": "payments"}, "spec": map[string]any{"components": []any{"service:checkout-api"}}}),
	}
	f.relations = []map[string]any{
		relationDoc("service", "checkout-api", "datastore", "orders-db", "RelationTypeDependsOn"),
		relationDoc("datastore", "orders-db", "service", "checkout-api", "RelationTypeDependencyOf"),
		relationDoc("service", "legacy-cron", "queue", "order-events", "RelationTypeDependsOn"),
		relationDoc("service", "checkout-api", "system", "shop", "RelationTypePartsOf"),
		relationDoc("team", "payments", "service", "checkout-api", "RelationTypeOwns"),
		relationDoc("service", "checkout-api", "service", "unknown", "RelationTypeDependsOn"),
	}
	f.monitors = []map[string]any{
		{"id": 1001, "name": "Checkout p99 latency", "type": "query alert", "query": "avg(last_5m):p99:trace.http.request{service:checkout-api}\n > 2", "message": "Page @pagerduty-checkout", "tags": []any{"service:checkout-api", "team:payments"}, "priority": 2, "created": "2026-01-02T03:04:05.000000+00:00", "modified": "2026-03-01T00:00:00.000000+00:00", "creator": map[string]any{"name": "Ada Lovelace", "handle": "ada@example.com", "email": "ada@example.com"}, "overall_state": "Alert", "overall_state_modified": "2026-12-20T09:00:00+00:00",
			"state": map[string]any{"groups": map[string]any{"env:prod": map[string]any{"status": "Alert", "last_triggered_ts": 1797757200}, "env:staging": map[string]any{"status": "OK", "last_resolved_ts": 1797750000}}}},
		{"id": 1002, "name": "Orders DB connections", "type": "metric alert", "query": "avg(last_5m):sum:postgresql.connections{db:orders} > 90", "tags": []any{"service:orders-db"}, "priority": nil, "created": "2026-01-03T00:00:00.000000+00:00", "modified": "2026-01-03T00:00:00.000000+00:00", "creator": map[string]any{"name": nil, "handle": "grace@example.com"}, "overall_state": "OK"},
	}
	f.slos = []map[string]any{
		{"id": "abc123", "name": "Checkout availability", "description": "99.9% of checkouts succeed", "type": "monitor", "tags": []any{"service:checkout-api"}, "monitor_ids": []any{1001, 9999}, "created_at": 1767225600, "modified_at": 1767225600, "creator": map[string]any{"name": "Ada Lovelace", "handle": "ada@example.com"},
			"thresholds": []any{map[string]any{"timeframe": "30d", "target": 99.9, "target_display": "99.9", "warning": 99.95}}},
	}
	f.dashboards = []map[string]any{
		{"id": "abc-def-ghi", "title": "Checkout overview", "description": "Latency and errors", "author_handle": "ada@example.com", "layout_type": "ordered", "created_at": "2026-02-01T00:00:00.000000+00:00", "modified_at": "2026-12-01T00:00:00.000000+00:00", "url": "/dashboard/abc-def-ghi/checkout-overview", "is_read_only": false},
	}
	f.notebooks = []map[string]any{
		{"id": 42, "type": "notebooks", "attributes": map[string]any{"name": "Checkout outage postmortem", "author": map[string]any{"name": "Grace Hopper", "handle": "grace@example.com"}, "created": "2026-04-01T00:00:00.000000+00:00", "modified": "2026-12-01T00:00:00.000000+00:00", "status": "published", "metadata": map[string]any{"type": "postmortem", "is_template": false}}},
	}
	f.events = []map[string]any{
		{"id": "AAAA1", "type": "event", "attributes": map[string]any{"timestamp": "2026-12-20T09:30:00.000Z", "message": "Deployed v42\x1b[0m", "tags": []any{"service:checkout-api", "env:prod"}, "attributes": map[string]any{"title": "Deploy checkout-api", "status": "info", "source_type_name": "github", "monitor_id": nil}}},
	}
	f.history = map[string]any{"data": map[string]any{"from_ts": 1, "to_ts": 2, "type": "monitor", "overall": map[string]any{"sli_value": 99.95, "error_budget_remaining": map[string]any{"30d": 50.0}}}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func entityDoc(id, kind, name, namespace, owner, schemaID string) map[string]any {
	doc := map[string]any{"id": id, "type": "entity", "attributes": map[string]any{"apiVersion": "v3", "kind": kind, "name": name, "namespace": namespace, "owner": owner}}
	if schemaID != "" {
		doc["relationships"] = map[string]any{"schema": map[string]any{"data": map[string]any{"id": schemaID, "type": "schema"}}}
	}
	return doc
}

func schemaDoc(id string, schema map[string]any) map[string]any {
	return map[string]any{"id": id, "type": "schema", "attributes": map[string]any{"schema": schema}}
}

func relationDoc(fromKind, fromName, toKind, toName, typ string) map[string]any {
	return map[string]any{"id": fromName + "-" + toName, "type": "relation", "attributes": map[string]any{
		"from": map[string]any{"kind": fromKind, "name": fromName, "namespace": "default"},
		"to":   map[string]any{"kind": toKind, "name": toName, "namespace": "default"},
		"type": typ,
	}}
}

func (f *fake) reqs(method, prefix string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method == method && strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// window pages a list by a size parameter and a position parameter counting items or pages.
func window[T any](items []T, r *http.Request, sizeKey, posKey string, byPage bool) []T {
	size, err := strconv.Atoi(r.URL.Query().Get(sizeKey))
	if err != nil || size <= 0 {
		return items
	}
	pos, _ := strconv.Atoi(r.URL.Query().Get(posKey))
	start := pos
	if byPage {
		start = pos * size
	}
	if start >= len(items) {
		return []T{}
	}
	return items[start:min(start+size, len(items))]
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	f.mu.Lock()
	f.requests = append(f.requests, recorded{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		APIKey: r.Header.Get("DD-API-KEY"), AppKey: r.Header.Get("DD-APPLICATION-KEY"), Auth: r.Header.Get("Authorization"),
		Agent: r.Header.Get("User-Agent"), Body: body,
	})
	code := f.fail[r.URL.Path]
	f.mu.Unlock()
	if code != 0 {
		f.write(w, code, map[string]any{"errors": []any{"Forbidden"}})
		return
	}
	okKeys := r.Header.Get("DD-API-KEY") == testAPIKey && r.Header.Get("DD-APPLICATION-KEY") == testAppKey
	if !okKeys && r.Header.Get("Authorization") != "Bearer "+testOAuth {
		f.write(w, http.StatusForbidden, map[string]any{"errors": []any{"Forbidden"}})
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/api/v2/team":
		f.write(w, 200, map[string]any{"data": window(f.teams, r, "page[size]", "page[number]", true)})
	case r.Method == http.MethodGet && p == "/api/v2/catalog/entity":
		page := window(f.entities, r, "page[limit]", "page[offset]", false)
		var inc []map[string]any
		for _, e := range page {
			rel, _ := e["relationships"].(map[string]any)
			if rel == nil {
				continue
			}
			id := rel["schema"].(map[string]any)["data"].(map[string]any)["id"]
			for _, s := range f.schemas {
				if s["id"] == id {
					inc = append(inc, s)
				}
			}
		}
		f.write(w, 200, map[string]any{"data": page, "included": inc, "meta": map[string]any{"count": len(f.entities)}})
	case r.Method == http.MethodGet && p == "/api/v2/catalog/relation":
		f.write(w, 200, map[string]any{"data": window(f.relations, r, "page[limit]", "page[offset]", false)})
	case r.Method == http.MethodGet && p == "/api/v1/monitor":
		list := f.monitors
		if tag := r.URL.Query().Get("monitor_tags"); tag != "" {
			list = nil
			for _, m := range f.monitors {
				for _, t := range m["tags"].([]any) {
					if t == tag {
						list = append(list, m)
					}
				}
			}
		}
		f.write(w, 200, window(list, r, "page_size", "page", true))
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/monitor/"):
		id := strings.TrimPrefix(p, "/api/v1/monitor/")
		for _, m := range f.monitors {
			if fmt.Sprint(m["id"]) == id {
				f.write(w, 200, m)
				return
			}
		}
		f.write(w, 404, map[string]any{"errors": []any{"Monitor not found"}})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v2/monitor/") && strings.HasSuffix(p, "/downtime_matches"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v2/monitor/"), "/downtime_matches")
		f.write(w, 200, map[string]any{"data": f.matches[id]})
	case r.Method == http.MethodGet && p == "/api/v1/slo":
		f.write(w, 200, map[string]any{"data": window(f.slos, r, "limit", "offset", false)})
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/history"):
		f.write(w, 200, f.history)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/slo/"):
		id := strings.TrimPrefix(p, "/api/v1/slo/")
		for _, o := range f.slos {
			if o["id"] == id {
				f.write(w, 200, map[string]any{"data": o})
				return
			}
		}
		f.write(w, 404, map[string]any{"errors": []any{"SLO not found"}})
	case r.Method == http.MethodGet && p == "/api/v1/dashboard":
		f.write(w, 200, map[string]any{"dashboards": window(f.dashboards, r, "count", "start", false)})
	case r.Method == http.MethodGet && p == "/api/v1/notebooks":
		f.write(w, 200, map[string]any{"data": window(f.notebooks, r, "count", "start", false)})
	case r.Method == http.MethodGet && p == "/api/v2/events":
		f.write(w, 200, map[string]any{"data": f.events, "links": map[string]any{}})
	case r.Method == http.MethodPost && p == "/api/v1/events":
		f.write(w, 202, map[string]any{"status": "ok", "event": map[string]any{"id": 7, "id_str": "7", "title": body["title"], "url": "https://app.datadoghq.com/event/event?id=7"}})
	case r.Method == http.MethodGet && p == "/api/v2/downtime":
		var list []map[string]any
		for _, d := range f.downtimes {
			list = append(list, d)
		}
		f.write(w, 200, map[string]any{"data": window(list, r, "page[limit]", "page[offset]", false)})
	case r.Method == http.MethodPost && p == "/api/v2/downtime":
		f.nextID++
		id := fmt.Sprintf("00000000-0000-1234-0000-%012d", f.nextID)
		attrs := body["data"].(map[string]any)["attributes"].(map[string]any)
		sched := attrs["schedule"].(map[string]any)
		d := map[string]any{"id": id, "type": "downtime", "attributes": map[string]any{
			"message": attrs["message"], "scope": attrs["scope"], "monitor_identifier": attrs["monitor_identifier"], "status": "active",
			"modified": "2026-12-20T10:00:00.000000+00:00", "created": "2026-12-20T10:00:00.000000+00:00",
			"schedule": map[string]any{"start": "2026-12-20T10:00:00+00:00", "end": sched["end"]},
		}}
		f.downtimes[id] = d
		f.write(w, 200, map[string]any{"data": d})
	case strings.HasPrefix(p, "/api/v2/downtime/"):
		id := strings.TrimPrefix(p, "/api/v2/downtime/")
		d, ok := f.downtimes[id]
		if !ok {
			f.write(w, 404, map[string]any{"errors": []any{"Downtime not found"}})
			return
		}
		if r.Method == http.MethodDelete {
			d["attributes"].(map[string]any)["status"] = "canceled"
			w.WriteHeader(204)
			return
		}
		f.write(w, 200, map[string]any{"data": d})
	default:
		f.write(w, 404, map[string]any{"errors": []any{"Not found: " + r.Method + " " + p}})
	}
}
