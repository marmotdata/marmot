package looker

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
	testClientID     = "looker_e2e_id"
	testClientSecret = "looker_e2e_secret"
)

// fake is an in-process Looker API 4.0 over TLS holding one instance: a Snowflake and a PostgreSQL connection, one project with two models, shared, personal and embed folders, Looks, dashboards and schedules. Writes change its state, so tools can be planned, run and undone against it.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	fail     map[string]int
	requests []string
	bodies   map[string]string
	logins   int
	token    string
	// expireOnce answers the next API call 401, as Looker does for an expired token.
	expireOnce bool
}

func j(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	return v
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, fail: map[string]int{}, bodies: map[string]string{}, token: "tok-1"}
	f.routes["GET /connections"] = j(`[
		{"name":"snowflake_prod","dialect":{"name":"snowflake"},"dialect_name":"snowflake","host":"kelp.snowflakecomputing.com","port":"443","database":"ANALYTICS","schema":"PUBLIC","username":"looker","password":"********"},
		{"name":"pg_shop","dialect":{"name":"postgres"},"host":"PG.internal","port":"","database":"shop","username":"looker"}
	]`)
	f.routes["GET /projects"] = j(`[{"id":"ecommerce","name":"ecommerce","uses_git":true,"git_remote_url":"https://bot:s3cret@github.com/kelp/looker.git","git_production_branch_name":"main","validation_required":true,"pull_request_mode":"recommended"}]`)
	f.routes["GET /lookml_models"] = j(`[
		{"name":"shop","label":"Shop","project_name":"ecommerce","allowed_db_connection_names":["pg_shop"],"unlimited_db_connections":false,"explores":[{"name":"accounts"}]},
		{"name":"ecommerce","label":"E-commerce","project_name":"ecommerce","unlimited_db_connections":true,"explores":[{"name":"orders"}]}
	]`)
	f.routes["GET /lookml_models/ecommerce/explores/orders"] = j(`{
		"id":"ecommerce::orders","name":"orders","label":"Orders","description":"Every order","model_name":"ecommerce","project_name":"ecommerce",
		"view_name":"orders","sql_table_name":"MARTS.ORDERS","connection_name":"snowflake_prod","dialect_name":"snowflake","hidden":false,"group_label":"Sales","source_file":"ecommerce.model.lkml",
		"fields":{"dimensions":[
			{"name":"orders.id","type":"number","label_short":"ID","view":"orders","original_view":"orders","primary_key":true},
			{"name":"orders.status","type":"string","label_short":"Status","description":"Order status","view":"orders","original_view":"orders"},
			{"name":"customers.name","type":"string","label_short":"Name","view":"customers","original_view":"customers"},
			{"name":"buyer.email","type":"string","label_short":"Email","view":"buyer","original_view":"users","hidden":true}
		],"measures":[
			{"name":"orders.count","type":"count","label_short":"Count","view":"orders","original_view":"orders"}
		]},
		"joins":[
			{"name":"customers","sql_table_name":"marts.customers","relationship":"many_to_one","type":"left_outer"},
			{"name":"buyer","from":"users","sql_table_name":"{{ _user_attributes['schema'] }}.users","relationship":"many_to_one"}
		]
	}`)
	f.routes["GET /lookml_models/shop/explores/accounts"] = j(`{
		"id":"shop::accounts","name":"accounts","label":"","model_name":"shop","project_name":"ecommerce",
		"view_name":"accounts","sql_table_name":"public.accounts","connection_name":"pg_shop","dialect_name":"postgres",
		"fields":{"dimensions":[{"name":"accounts.id","type":"number","view":"accounts","original_view":"accounts","primary_key":true}],"measures":[]},
		"joins":[]
	}`)
	f.routes["GET /folders"] = j(`[
		{"id":"1","name":"Shared","is_shared_root":true,"created_at":"2024-01-01T00:00:00.000+00:00"},
		{"id":"2","name":"Users","is_users_root":true},
		{"id":"5","name":"Finance","parent_id":"1","creator_id":"21","created_at":"2024-02-01T00:00:00.000+00:00"},
		{"id":"6","name":"Marketing","parent_id":"1"},
		{"id":"7","name":"Ada Lovelace","parent_id":"2","is_personal":true,"creator_id":"21"},
		{"id":"8","name":"Embed","is_embed_shared_root":true}
	]`)
	for _, fd := range f.routes["GET /folders"].([]any) {
		m := fd.(map[string]any)
		f.routes["GET /folders/"+m["id"].(string)] = m
	}
	f.routes["GET /looks"] = j(`[
		{"id":"11","title":"Weekly orders","folder_id":"5"},
		{"id":"12","title":"Private","folder_id":"7"},
		{"id":"13","title":"Trashed","folder_id":"5","deleted":true}
	]`)
	f.routes["GET /looks/11"] = j(`{"id":"11","title":"Weekly orders","description":"Orders per week","user_id":"21","folder_id":"5","public":false,
		"created_at":"2024-03-01T00:00:00.000+00:00","updated_at":"2024-03-02T00:00:00.000+00:00","view_count":42,"favorite_count":3,"last_viewed_at":"2026-12-19T00:00:00.000+00:00",
		"query":{"id":"901","model":"ecommerce","view":"orders","fields":["orders.status","orders.count"]}}`)
	f.routes["GET /dashboards"] = j(`[
		{"id":"31","title":"Revenue","folder":{"id":"5"}},
		{"id":"32","title":"Mine","folder":{"id":"7"}},
		{"id":"ecommerce::overview","title":"Overview"}
	]`)
	f.routes["GET /dashboards/31"] = j(`{"id":"31","title":"Revenue","description":"Revenue at a glance","user_id":"22","folder_id":"5","hidden":false,
		"created_at":"2024-04-01T00:00:00.000+00:00","updated_at":"2024-04-02T00:00:00.000+00:00","view_count":7,
		"dashboard_elements":[
			{"id":"101","type":"vis","title":"Orders by status","query":{"model":"ecommerce","view":"orders","fields":["orders.status","orders.count"]}},
			{"id":"102","type":"vis","title":"","look_id":"11","look":{"id":"11","title":"Weekly orders","query":{"model":"ecommerce","view":"orders"}}},
			{"id":"103","type":"text","title_text":"Notes"}
		]}`)
	f.routes["GET /users/21"] = j(`{"id":"21","email":"ada@example.com","display_name":"Ada Lovelace"}`)
	f.routes["GET /scheduled_plans"] = j(`[
		{"id":"41","name":"Weekly orders to finance","enabled":true,"look_id":"11","last_run_at":"2026-12-19T08:00:00.000+00:00","last_run_status":"success"},
		{"id":"42","name":"Old digest","enabled":false,"dashboard_id":"31","last_run_status":"failure","last_run_at":"2026-01-01T08:00:00.000+00:00"}
	]`)
	f.routes["GET /scheduled_plans/41"] = j(`{"id":"41","name":"Weekly orders to finance","enabled":true,"user_id":"21","look_id":"11","crontab":"0 8 * * 1","updated_at":"2026-01-01T00:00:00.000+00:00",
		"last_run_at":"2026-12-19T08:00:00.000+00:00","scheduled_plan_destination":[{"id":"1","type":"email","format":"csv","address":"finance@example.com"},{"id":"2","type":"webhook","format":"json","address":"https://hooks.example.com/abc?token=secret"}]}`)
	f.routes["GET /scheduled_plans/42"] = j(`{"id":"42","name":"Old digest","enabled":false,"dashboard_id":"31","scheduled_plan_destination":[{"type":"email","address":"a@example.com"}]}`)

	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, apiPath)
	key := r.Method + " " + path
	body, _ := io.ReadAll(r.Body)
	f.requests = append(f.requests, key+"?"+r.URL.RawQuery)
	f.bodies[key] = string(body)

	if key == "POST /login" {
		form, _ := url.ParseQuery(string(body))
		if form.Get("client_id") != testClientID || form.Get("client_secret") != testClientSecret || r.URL.RawQuery != "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Not found"})
			return
		}
		f.logins++
		writeJSON(w, http.StatusOK, map[string]any{"access_token": f.token, "token_type": "Bearer", "expires_in": 3600})
		return
	}
	if r.Header.Get("Authorization") != "token "+f.token {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Requires authentication."})
		return
	}
	if f.expireOnce {
		f.expireOnce = false
		f.token = "tok-2"
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Requires authentication."})
		return
	}
	if n := f.fail[key]; n != 0 {
		writeJSON(w, n, map[string]any{"message": "boom"})
		return
	}

	switch {
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/looks/"), r.Method == http.MethodPatch && strings.HasPrefix(path, "/dashboards/"):
		cur, ok := f.routes["GET "+path].(map[string]any)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not found"})
			return
		}
		var patch map[string]any
		_ = json.Unmarshal(body, &patch)
		for k, v := range patch {
			cur[k] = v
		}
		cur["updated_at"] = "2026-12-20T00:00:0" + string(rune('0'+len(f.requests)%10)) + ".000+00:00"
		writeJSON(w, http.StatusOK, cur)
		return
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/run_once"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/scheduled_plans/"), "/run_once")
		cur, ok := f.routes["GET /scheduled_plans/"+id]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not found"})
			return
		}
		writeJSON(w, http.StatusOK, cur)
		return
	}

	v, ok := f.routes[key]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not found", "documentation_url": "https://cloud.google.com/looker/docs/"})
		return
	}
	if key == "GET /lookml_models" {
		// One page holds every model the fake has, so offset 0 returns them and any later offset returns none.
		if r.URL.Query().Get("offset") != "0" {
			v = []any{}
		}
	}
	if raw, ok := v.(rawBody); ok {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// rawBody is a route answered with these bytes as they are.
type rawBody []byte

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) set(key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = v
}

func (f *fake) failWith(key string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[key] = status
}

func (f *fake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) source() *Source {
	return &Source{httpClient: f.srv.Client()}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"base_url": f.srv.URL, "client_id": testClientID, "client_secret": testClientSecret}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
