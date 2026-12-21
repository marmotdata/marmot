package amplitude

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testProject = "424242"
	testKey     = "api-key"
	testSecret  = "secret-key"
	testToken   = "pat-token"
)

// traps are values the fake puts only where the plugin must never look or must drop; none may reach a result.
var traps = []string{"grace@kelp.example", "owner-trap@kelp.example", "trap-alice@private.example", "TRAP-USER-PROPERTY-VALUE"}

// fake serves the Taxonomy, Behavioral Cohorts and Developer API endpoints the plugin reads, shaped as Amplitude's API reference documents them, and records every request.
type fake struct {
	t        *testing.T
	analytic *httptest.Server
	dev      *httptest.Server
	mu       sync.Mutex
	requests []string
	// override answers a path ("GET /api/3/cohorts") with a status and body in place of the fixture.
	override map[string]func(w http.ResponseWriter)
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, override: map[string]func(http.ResponseWriter){}}
	f.analytic = httptest.NewServer(http.HandlerFunc(f.serveAnalytics))
	f.dev = httptest.NewServer(http.HandlerFunc(f.serveDeveloper))
	t.Cleanup(f.analytic.Close)
	t.Cleanup(f.dev.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{analyticsURL: f.analytic.URL, developerURL: f.dev.URL, noSleep: true}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"project_id": testProject, "api_key": testKey, "secret_key": testSecret, "access_token": testToken, "project_name": "Kelp web", "tags": []any{"e2e"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *fake) record(r *http.Request, body string) string {
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	entry := key
	if r.URL.RawQuery != "" {
		entry += "?" + r.URL.RawQuery
	}
	if body != "" {
		entry += " " + body
	}
	f.requests = append(f.requests, entry)
	f.mu.Unlock()
	return key
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serveAnalytics(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	key := f.record(r, string(raw))
	if u, p, ok := r.BasicAuth(); !ok || u != testKey || p != testSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "errors": []any{map[string]any{"message": "Invalid API key"}}})
		return
	}
	if o, ok := f.override[key]; ok {
		o(w)
		return
	}
	switch key {
	case "GET /api/2/taxonomy/event":
		writeJSON(w, 200, map[string]any{"success": true, "data": eventTypesFixture()})
	case "GET /api/2/taxonomy/event-property":
		form, _ := url.ParseQuery(string(raw))
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			http.Error(w, "form body expected", http.StatusBadRequest)
			return
		}
		writeJSON(w, 200, map[string]any{"success": true, "data": eventPropertiesFixture(form.Get("event_type"))})
	case "GET /api/2/taxonomy/user-property":
		writeJSON(w, 200, map[string]any{"success": true, "data": userPropertiesFixture()})
	case "GET /api/3/cohorts":
		if r.URL.Query().Has("includeSyncInfo") {
			f.t.Errorf("the plugin asked for cohort sync metadata")
		}
		writeJSON(w, 200, map[string]any{"cohorts": cohortsFixture()})
	case "GET /api/2/usersearch", "GET /api/2/useractivity":
		f.t.Errorf("the plugin read user data: %s", key)
		writeJSON(w, 200, map[string]any{"matches": []any{map[string]any{"user_id": "TRAP-USER-PROPERTY-VALUE"}}})
	default:
		http.NotFound(w, r)
	}
}

func (f *fake) serveDeveloper(w http.ResponseWriter, r *http.Request) {
	key := f.record(r, "")
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"title": "Unauthorized", "status": 401})
		return
	}
	if o, ok := f.override[key]; ok {
		o(w)
		return
	}
	base := "/v1/projects/" + testProject + "/charts"
	switch {
	case key == "GET "+base:
		q := r.URL.Query()
		if q.Get("limit") != "200" || q.Get("sort") != "name" {
			http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		if q.Get("cursor") == "" {
			writeJSON(w, 200, map[string]any{"data": []any{chartFixture("ch-b2", false), chartFixture("ch-a1", false)}, "pagination": map[string]any{"next_cursor": "2", "has_more": true}})
			return
		}
		writeJSON(w, 200, map[string]any{"data": []any{chartFixture("ch-c3", true), chartFixture("ch-d4", false)}, "pagination": map[string]any{"next_cursor": nil, "has_more": false}})
	case strings.HasPrefix(key, "GET "+base+"/"):
		id := strings.TrimPrefix(key, "GET "+base+"/")
		if r.URL.Query().Get("include_definition") != "true" {
			http.Error(w, "definition expected", http.StatusBadRequest)
			return
		}
		c := chartFixture(id, false)
		if c == nil {
			writeJSON(w, 404, map[string]any{"title": "Not found", "status": 404})
			return
		}
		c["definition"] = chartDefinitions[id]
		writeJSON(w, 200, map[string]any{"data": c})
	default:
		http.NotFound(w, r)
	}
}

func eventTypesFixture() []any {
	return []any{
		map[string]any{"event_type": "Sign Up", "category": map[string]any{"name": "Onboarding"}, "description": "A visitor creates an account.", "display_name": "Signed up", "is_active": true, "is_hidden_from_dropdowns": false, "is_hidden_from_persona_results": false, "is_hidden_from_pathfinder": false, "is_hidden_from_timeline": false, "tags": []any{"growth"}, "owner": "Ada Lovelace"},
		map[string]any{"event_type": "Checkout Completed", "category": map[string]any{"name": "Checkout"}, "description": "An order is paid for.", "display_name": nil, "is_active": true, "is_hidden_from_dropdowns": false, "tags": []any{}, "owner": "grace@kelp.example"},
		map[string]any{"event_type": "Song Played", "category": nil, "description": nil, "display_name": nil, "is_active": false, "is_hidden_from_dropdowns": true, "tags": []any{}, "owner": nil},
	}
}

func eventPropertiesFixture(event string) []any {
	switch event {
	case "Sign Up":
		return []any{
			map[string]any{"event_property": "plan", "event_type": "Sign Up", "description": "Plan chosen at sign-up.", "type": "string", "regex": nil, "enum_values": "Free, Standard, Premium", "is_array_type": false, "is_required": true, "is_hidden": false, "classifications": []any{}},
			map[string]any{"event_property": "email", "event_type": "Sign Up", "description": "", "type": "string", "regex": nil, "enum_values": nil, "is_array_type": false, "is_required": false, "is_hidden": false, "classifications": []any{}},
			map[string]any{"event_property": "referrer", "event_type": "Sign Up", "description": nil, "type": nil, "regex": "^https?://", "enum_values": nil, "is_array_type": false, "is_required": false, "is_hidden": true, "classifications": nil},
		}
	case "Checkout Completed":
		currencies := []string{"AUD", "BRL", "CAD", "CHF", "CNY", "CZK", "DKK", "EUR", "GBP", "HKD", "HUF", "INR", "JPY", "KRW", "MXN", "NOK", "NZD", "PLN", "SEK", "SGD", "THB", "TRY", "USD", "ZAR", "ILS"}
		return []any{
			map[string]any{"event_property": "amount", "event_type": "Checkout Completed", "description": "Order total.", "type": "number", "enum_values": nil, "is_array_type": false, "is_required": true, "is_hidden": false, "classifications": []any{"REVENUE"}},
			map[string]any{"event_property": "currency", "event_type": "Checkout Completed", "description": nil, "type": "string", "enum_values": strings.Join(currencies, ","), "is_array_type": false, "is_required": true, "is_hidden": false, "classifications": []any{}},
			map[string]any{"event_property": "userPhone", "event_type": "Checkout Completed", "description": nil, "type": "string", "enum_values": nil, "is_array_type": false, "is_required": false, "is_hidden": false, "classifications": []any{}},
			map[string]any{"event_property": "items", "event_type": "Checkout Completed", "description": nil, "type": "string", "enum_values": nil, "is_array_type": true, "is_required": false, "is_hidden": false, "classifications": []any{}},
		}
	}
	return []any{}
}

func userPropertiesFixture() []any {
	return []any{
		map[string]any{"user_property": "device_id", "description": nil, "type": nil, "enum_values": nil, "regex": nil, "is_array_type": false, "is_hidden": false, "classifications": []any{"PII"}, "deleted": false},
		map[string]any{"user_property": "gp:plan", "description": "Current plan.", "type": "string", "enum_values": "Free, Standard, Premium", "regex": nil, "is_array_type": false, "is_hidden": false, "classifications": []any{}, "deleted": false},
		map[string]any{"user_property": "gp:ip_address", "description": nil, "type": "string", "enum_values": nil, "regex": nil, "is_array_type": false, "is_hidden": false, "classifications": []any{}, "deleted": false},
		map[string]any{"user_property": "location_lat", "description": nil, "type": nil, "enum_values": nil, "regex": nil, "is_array_type": false, "is_hidden": false, "classifications": []any{}, "deleted": false},
	}
}

var chartMeta = map[string]map[string]any{
	"ch-a1": {"name": "Weekly sign-ups", "description": "Sign-ups per week.", "chart_type": "event_segmentation", "created_at": "2026-03-02T10:00:00Z", "updated_at": "2026-12-01T09:00:00Z", "created_by": "ada"},
	"ch-b2": {"name": "Checkout funnel", "description": nil, "chart_type": "funnels", "created_at": "2026-04-05T12:00:00Z", "updated_at": "2026-12-02T09:00:00Z", "created_by": "grace@kelp.example"},
	"ch-c3": {"name": "Old chart", "description": nil, "chart_type": "users", "created_at": nil, "updated_at": nil, "created_by": nil},
	"ch-d4": {"name": "Listener retention", "description": nil, "chart_type": "retention", "created_at": "2026-05-06T08:00:00Z", "updated_at": "2026-12-03T09:00:00Z", "created_by": nil},
}

var chartDefinitions = map[string]any{
	"ch-a1": map[string]any{"type": "eventsSegmentation", "params": map[string]any{"events": []any{map[string]any{"event_type": "Sign Up", "filters": []any{}, "group_by": []any{}}}}},
	"ch-b2": map[string]any{"type": "funnels", "params": map[string]any{"events": []any{map[string]any{"event_type": "_active"}, map[string]any{"event_type": "Sign Up"}, map[string]any{"event_type": "Checkout Completed", "filters": []any{map[string]any{"subprop_key": "gp:email", "subprop_value": []any{"trap-alice@private.example"}}}}}}},
	"ch-d4": map[string]any{"type": "retention", "params": map[string]any{"startEvent": map[string]any{"event_type": "_active"}, "retentionEvents": []any{map[string]any{"event_type": "Song Played"}, map[string]any{"event_type": "Unplanned Event"}}}},
}

func chartFixture(id string, archived bool) map[string]any {
	m, ok := chartMeta[id]
	if !ok {
		return nil
	}
	out := map[string]any{"id": id, "object": "chart", "project_id": testProject, "url": "https://app.amplitude.com/analytics/kelp/chart/" + id, "archived": archived}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cohortsFixture() []any {
	return []any{
		map[string]any{
			"appId": 424242, "archived": false, "id": "coh1", "name": "Recent sign-ups", "description": "Signed up in the last month.",
			"owners": []any{"owner-trap@kelp.example"}, "viewers": []any{}, "published": true, "size": 111, "type": "redshift",
			"lastMod": 1679437294, "createdAt": 1679437288, "lastComputed": 1679440233, "hidden": false,
			"definition": map[string]any{"version": 3, "countGroup": map[string]any{"name": "User", "is_computed": false}, "cohortType": "UNIQUES", "andClauses": []any{
				map[string]any{"negated": false, "orClauses": []any{map[string]any{"type": "event", "time_type": "rolling", "time_value": 30, "offset": 0, "interval": 1, "type_value": "Sign Up", "operator": ">=", "operator_value": 1, "group_by": []any{}, "metric": nil}}},
				map[string]any{"negated": false, "orClauses": []any{map[string]any{"type": "user_property", "type_value": "gp:email", "operator": "is", "values": []any{"trap-alice@private.example"}}}},
			}},
		},
		map[string]any{
			"appId": 424242, "archived": false, "id": "coh2", "name": "Lapsed listeners", "description": nil,
			"owners": []any{"ada", "grace@kelp.example"}, "published": false, "size": 42, "type": "redshift", "createdAt": 1700000000, "hidden": false,
			"definition": map[string]any{"cohortType": "UNIQUES", "andClauses": []any{
				map[string]any{"negated": true, "orClauses": []any{
					map[string]any{"type": "event", "time_type": "rolling", "time_value": 7, "interval": 1, "type_value": "Song Played", "operator": ">=", "operator_value": 5},
					map[string]any{"type": "event", "time_type": "rolling", "time_value": 7, "interval": 1, "type_value": "_active", "operator": ">=", "operator_value": 1},
				}},
			}},
		},
		map[string]any{"appId": 424242, "archived": true, "id": "coh3", "name": "Archived", "owners": []any{}, "size": 1, "definition": map[string]any{}},
	}
}
