package mixpanel

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testProject = "4242"
	testUser    = "marmot.sa.mp-service-account"
	testSecret  = "mp-secret-0a1b2c3d"
)

// Privacy traps the fake puts where Mixpanel does: a contact's email address on an event, sample values in a property's examples and a cohort's size. None may leave the plugin.
const (
	trapEmail   = "owner.private@example.org"
	trapExample = "TRAP-SAMPLE-VALUE"
)

// fake serves the parts of Mixpanel's app and query APIs the plugin reads, shaped after Mixpanel's published OpenAPI documents (github.com/mixpanel/docs, openapi/lexicon-schemas.openapi.yaml and openapi/query.openapi.yaml): Lexicon schemas as {"status":"ok","results":[...]}, and bare arrays for saved funnels and cohorts.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	routes map[string]any
	// fail maps "METHOD path" to the statuses it answers with, one per request, before answering normally.
	fail     map[string][]int
	requests []string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string][]int{}, routes: map[string]any{
		"GET /api/app/projects/" + testProject + "/schemas": map[string]any{"status": "ok", "results": schemasFixture()},
		"GET /api/query/funnels/list":                       []any{map[string]any{"funnel_id": 9070, "name": "Checkout funnel"}, map[string]any{"funnel_id": 7509, "name": "Signup funnel"}},
		"POST /api/query/cohorts/list": []any{
			map[string]any{"id": 2000, "name": "Churn risk", "description": "", "created": "2024-04-02 23:22:01", "is_visible": 0, "count": 25, "project_id": 4242},
			map[string]any{"id": 1000, "name": "Power users", "description": "Bought three times in a month", "created": "2024-03-19 23:49:51", "is_visible": 1, "count": 150, "project_id": 4242},
		},
	}}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testUser+":"+testSecret))
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := r.Method + " " + r.URL.Path
		f.requests = append(f.requests, key+"?"+r.URL.RawQuery)
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized","status":"error"}`))
			return
		}
		if r.URL.Path != "/api/app/projects/"+testProject+"/schemas" && r.URL.Query().Get("project_id") != testProject {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"project_id is required","status":"error"}`))
			return
		}
		if codes := f.fail[key]; len(codes) > 0 {
			f.fail[key] = codes[1:]
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(codes[0])
			_, _ = w.Write([]byte(`{"error":"Rate limit exceeded","status":"error"}`))
			return
		}
		body, ok := f.routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found","status":"error"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source { return &Source{baseURL: f.srv.URL, noSleep: true} }

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"project_id": testProject, "username": testUser, "secret": testSecret, "project_name": "Web app", "tags": []any{"analytics"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func schemasFixture() []any {
	return []any{
		map[string]any{
			"entityType": "event", "name": "Added To Cart",
			"schemaJson": map[string]any{
				"description": "A shopper added an item to their cart.",
				"required":    []any{"item_id"},
				"properties": map[string]any{
					"item_id":    map[string]any{"type": "integer", "description": "Internal ID of the item", "examples": []any{trapExample}},
					"item_price": map[string]any{"type": []any{"number", "null"}, "description": "Price when added"},
					"currency":   map[string]any{"type": "string", "enum": []any{"EUR", "GBP", "USD"}, "metadata": map[string]any{"com.mixpanel": map[string]any{"displayName": "Currency code"}}},
				},
				"metadata": map[string]any{"com.mixpanel": map[string]any{
					"displayName": "Add to cart", "tags": []any{"commerce", "core"}, "hidden": false, "dropped": false,
					"contacts": []any{trapEmail}, "teamContacts": []any{"Growth", "Checkout"},
				}},
			},
		},
		map[string]any{
			"entityType": "event", "name": "Legacy Ping",
			"schemaJson": map[string]any{
				"properties": map[string]any{"debug": map[string]any{"type": "boolean", "metadata": map[string]any{"com.mixpanel": map[string]any{"hidden": true, "dropped": true}}}},
				"metadata":   map[string]any{"com.mixpanel": map[string]any{"hidden": true, "dropped": true}},
			},
		},
		map[string]any{
			"entityType": "profile", "name": "$user",
			"schemaJson": map[string]any{
				"description": "Everyone who signed up.",
				"properties": map[string]any{
					"plan":     map[string]any{"type": "string", "description": "Subscription plan", "examples": []any{trapExample}},
					"$country": map[string]any{"type": "string"},
				},
			},
		},
	}
}
