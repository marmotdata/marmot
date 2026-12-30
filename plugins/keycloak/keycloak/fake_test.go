package keycloak

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fixed IDs of the fake realm's objects.
const (
	realmID = "0b9c0d1e-0000-4000-8000-0000000000aa"

	gEng      = "0b9c0d1e-0000-4000-8000-0000000000d1"
	gData     = "0b9c0d1e-0000-4000-8000-0000000000d2"
	gOncall   = "0b9c0d1e-0000-4000-8000-0000000000d3"
	gFinance  = "0b9c0d1e-0000-4000-8000-0000000000d4"
	gLocked   = "0b9c0d1e-0000-4000-8000-0000000000d5"
	cOrders   = "0b9c0d1e-0000-4000-8000-0000000000c1"
	cWeb      = "0b9c0d1e-0000-4000-8000-0000000000c2"
	cAccount  = "0b9c0d1e-0000-4000-8000-0000000000c9"
	rReader   = "0b9c0d1e-0000-4000-8000-0000000000b1"
	rWriter   = "0b9c0d1e-0000-4000-8000-0000000000b2"
	rOffline  = "0b9c0d1e-0000-4000-8000-0000000000b3"
	rDefault  = "0b9c0d1e-0000-4000-8000-0000000000b4"
	rOrdersRd = "0b9c0d1e-0000-4000-8000-0000000000b5"
	rOrdersAd = "0b9c0d1e-0000-4000-8000-0000000000b6"
	rViewProf = "0b9c0d1e-0000-4000-8000-0000000000b7"
	uAda      = "0b9c0d1e-0000-4000-8000-0000000000e1"
	uGrace    = "0b9c0d1e-0000-4000-8000-0000000000e2"
	uBob      = "0b9c0d1e-0000-4000-8000-0000000000e3"
	uLinus    = "0b9c0d1e-0000-4000-8000-0000000000e4"
)

type fakeGroup struct {
	id, name, path, parent string
	attrs                  map[string][]string
	realmRoles             []string
	clientRoles            map[string][]string
}

type fakeRole struct {
	id, name, desc, container string
	client                    bool
	composites                []string // role IDs
}

// fake is an in-memory Keycloak speaking the Admin REST API's shapes, as Keycloak's published API reference gives them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	groups  []*fakeGroup
	clients []map[string]any
	roles   []*fakeRole
	users   map[string]map[string]any
	members map[string][]string // group ID -> user IDs
	events  []map[string]any

	adminEvents bool
	// refuseAdminScope answers invalid_scope to a token request that asks for kc-admin-api, as Keycloak before that scope does.
	refuseAdminScope bool
	// fail makes a path answer with a status.
	fail map[string]int

	tokenScopes []string
	writes      []string
	requests    []string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, adminEvents: true}
	f.groups = []*fakeGroup{
		{id: gEng, name: "engineering", path: "/engineering", attrs: map[string][]string{"cost_centre": {"cc-1"}, "pager": {"secret-number"}}, realmRoles: []string{"data-reader", "offline_access"}},
		{id: gData, name: "data", path: "/engineering/data", parent: gEng, realmRoles: []string{"data-writer"}, clientRoles: map[string][]string{"orders-api": {"orders-admin"}}},
		{id: gOncall, name: "oncall", path: "/engineering/data/oncall", parent: gData},
		{id: gFinance, name: "finance", path: "/finance", clientRoles: map[string][]string{"orders-api": {"orders-reader"}, "account": {"view-profile"}}},
		{id: gLocked, name: "locked", path: "/locked"},
	}
	f.clients = []map[string]any{
		{"id": cOrders, "clientId": "orders-api", "name": "Orders API", "description": "Orders\nservice", "protocol": "openid-connect", "enabled": true,
			"publicClient": false, "secret": "**********", "rootUrl": "https://orders.example.com", "redirectUris": []string{"https://orders.example.com/b", "https://orders.example.com/a"},
			"attributes": map[string]string{"realm_client": "false"}},
		{"id": cWeb, "clientId": "orders-web", "name": "${client_web}", "protocol": "openid-connect", "enabled": false, "publicClient": true, "bearerOnly": false, "serviceAccountsEnabled": false},
		{"id": cAccount, "clientId": "account", "name": "${client_account}", "protocol": "openid-connect", "enabled": true, "publicClient": true},
	}
	f.roles = []*fakeRole{
		{id: rReader, name: "data-reader", desc: "Reads data", container: realmID},
		{id: rWriter, name: "data-writer", desc: "Writes data", container: realmID, composites: []string{rReader, rOrdersRd, rOffline}},
		{id: rOffline, name: "offline_access", desc: "${role_offline-access}", container: realmID},
		{id: rDefault, name: "default-roles-acme", desc: "${role_default-roles}", container: realmID, composites: []string{rOffline, rViewProf}},
		{id: rOrdersRd, name: "orders-reader", container: cOrders, client: true},
		{id: rOrdersAd, name: "orders-admin", container: cOrders, client: true, composites: []string{rOrdersRd}},
		{id: rViewProf, name: "view-profile", container: cAccount, client: true},
	}
	user := func(id, username, first, last, email string, enabled bool) map[string]any {
		return map[string]any{"id": id, "username": username, "firstName": first, "lastName": last, "email": email, "enabled": enabled,
			"attributes": map[string]any{"phoneNumber": []string{"+44 770000770077 900000"}}, "createdTimestamp": 1700000000000}
	}
	f.users = map[string]map[string]any{
		uAda:   user(uAda, "ada", "Ada", "Lovelace", "ada@example.com", true),
		uGrace: user(uGrace, "grace", "Grace", "Hopper", "grace@example.com", true),
		uBob:   user(uBob, "bob", "Bob", "Gone", "bob@example.com", false),
		uLinus: user(uLinus, "linus", "", "", "", true),
	}
	f.members = map[string][]string{gEng: {uGrace, uBob, uLinus}, gData: {uAda}, gFinance: {uGrace}}
	f.srv = httptest.NewServer(f.handler())
	t.Cleanup(f.srv.Close)
	pageSize = 2
	t.Cleanup(func() { pageSize = 100 })
	return f
}

func (f *fake) source() *Source { return &Source{} }

func (f *fake) config() map[string]any {
	return map[string]any{"url": f.srv.URL, "realm": "acme", "client_id": "marmot", "client_secret": "s3cret"}
}

func (f *fake) requested(prefix string) int {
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

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func errorJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = fmt.Fprint(w, body)
}

// page answers one first/max page of items.
func page[T any](w http.ResponseWriter, r *http.Request, items []T) {
	first, _ := strconv.Atoi(r.URL.Query().Get("first"))
	max, err := strconv.Atoi(r.URL.Query().Get("max"))
	if err != nil {
		max = 100
	}
	out := []T{}
	for i := first; i < len(items) && i < first+max; i++ {
		out = append(out, items[i])
	}
	writeJSON(w, out)
}

func (f *fake) groupJSON(g *fakeGroup, brief bool) map[string]any {
	count := 0
	for _, c := range f.groups {
		if c.parent == g.id {
			count++
		}
	}
	m := map[string]any{"id": g.id, "name": g.name, "path": g.path, "subGroupCount": count, "subGroups": []any{}}
	if g.parent != "" {
		m["parentId"] = g.parent
	}
	if !brief {
		m["attributes"] = g.attrs
		m["realmRoles"] = g.realmRoles
		m["clientRoles"] = g.clientRoles
	}
	return m
}

func (f *fake) roleJSON(r *fakeRole) map[string]any {
	m := map[string]any{"id": r.id, "name": r.name, "composite": len(r.composites) > 0, "clientRole": r.client, "containerId": r.container}
	if r.desc != "" {
		m["description"] = r.desc
	}
	return m
}

func (f *fake) userBrief(id string) map[string]any {
	u := f.users[id]
	out := map[string]any{}
	for k, v := range u {
		if k != "attributes" {
			out[k] = v
		}
	}
	return out
}

func (f *fake) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /realms/{realm}/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.tokenScopes = append(f.tokenScopes, r.Form.Get("scope"))
		ok := false
		switch r.Form.Get("grant_type") {
		case "client_credentials":
			// A client secret travels as HTTP basic auth (client_secret_basic).
			id, secret, _ := r.BasicAuth()
			ok = r.PathValue("realm") == "acme" && id == "marmot" && secret == "s3cret"
			if ok && f.refuseAdminScope && strings.Contains(r.Form.Get("scope"), adminAPIScope) {
				errorJSON(w, http.StatusBadRequest, `{"error":"invalid_scope","error_description":"Invalid scopes: openid kc-admin-api"}`)
				return
			}
		case "password":
			ok = r.Form.Get("client_id") == "admin-cli" && r.Form.Get("username") == "admin" && r.Form.Get("password") == "pw"
		}
		if !ok {
			errorJSON(w, http.StatusUnauthorized, `{"error":"unauthorized_client","error_description":"Invalid client or Invalid client credentials"}`)
			return
		}
		writeJSON(w, map[string]any{"access_token": "fake-access-token", "expires_in": 300, "token_type": "Bearer"})
	})
	admin := http.NewServeMux()
	mux.Handle("/admin/realms/acme/", http.StripPrefix("/admin/realms/acme", admin))
	mux.HandleFunc("GET /admin/realms/acme", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"id": realmID, "realm": "acme", "displayName": "Acme", "enabled": true, "ssoSessionIdleTimeout": 1800,
			"ssoSessionMaxLifespan": 36000, "adminEventsEnabled": f.adminEvents, "smtpServer": map[string]any{"password": "**********"}})
	})
	admin.HandleFunc("GET /identity-provider/instances", func(w http.ResponseWriter, r *http.Request) {
		page(w, r, []map[string]any{
			{"alias": "github", "enabled": true, "providerId": "github", "config": map[string]any{}},
			{"alias": "old-saml", "enabled": false},
			{"alias": "corp", "enabled": true},
		})
	})
	admin.HandleFunc("GET /groups", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, g := range f.groups {
			if g.parent == "" {
				out = append(out, f.groupJSON(g, r.URL.Query().Get("briefRepresentation") != "false"))
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("GET /groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		for _, g := range f.groups {
			if g.id == r.PathValue("id") {
				writeJSON(w, f.groupJSON(g, false))
				return
			}
		}
		errorJSON(w, http.StatusNotFound, `{"error":"Could not find group by id"}`)
	})
	admin.HandleFunc("GET /groups/{id}/children", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, g := range f.groups {
			if g.parent == r.PathValue("id") {
				out = append(out, f.groupJSON(g, r.URL.Query().Get("briefRepresentation") != "false"))
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("GET /groups/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, id := range f.members[r.PathValue("id")] {
			if r.URL.Query().Get("briefRepresentation") == "true" {
				out = append(out, f.userBrief(id))
			} else {
				out = append(out, f.users[id])
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("GET /clients", func(w http.ResponseWriter, r *http.Request) { page(w, r, f.clients) })
	admin.HandleFunc("GET /clients/{id}/roles", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, ro := range f.roles {
			if ro.client && ro.container == r.PathValue("id") {
				out = append(out, f.roleJSON(ro))
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("GET /roles", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, ro := range f.roles {
			if !ro.client {
				out = append(out, f.roleJSON(ro))
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("GET /roles-by-id/{id}/composites", func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{}
		for _, ro := range f.roles {
			if ro.id == r.PathValue("id") {
				for _, cid := range ro.composites {
					for _, c := range f.roles {
						if c.id == cid {
							out = append(out, f.roleJSON(c))
						}
					}
				}
			}
		}
		writeJSON(w, out)
	})
	admin.HandleFunc("GET /users", func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{}
		for id, u := range f.users {
			if u["username"] == r.URL.Query().Get("username") {
				out = append(out, f.userBrief(id))
			}
		}
		writeJSON(w, out)
	})
	admin.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := f.users[r.PathValue("id")]
		if !ok {
			errorJSON(w, http.StatusNotFound, `{"error":"User not found"}`)
			return
		}
		writeJSON(w, u)
	})
	admin.HandleFunc("GET /users/{id}/groups", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, g := range f.groups {
			if slices.Contains(f.members[g.id], r.PathValue("id")) {
				out = append(out, f.groupJSON(g, true))
			}
		}
		page(w, r, out)
	})
	admin.HandleFunc("PUT /users/{uid}/groups/{gid}", func(w http.ResponseWriter, r *http.Request) {
		gid, uid := r.PathValue("gid"), r.PathValue("uid")
		if !slices.Contains(f.members[gid], uid) {
			f.members[gid] = append(f.members[gid], uid)
		}
		f.writes = append(f.writes, "add "+gid+" "+uid+" "+r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusNoContent)
	})
	admin.HandleFunc("DELETE /users/{uid}/groups/{gid}", func(w http.ResponseWriter, r *http.Request) {
		gid, uid := r.PathValue("gid"), r.PathValue("uid")
		f.members[gid] = slices.DeleteFunc(f.members[gid], func(s string) bool { return s == uid })
		f.writes = append(f.writes, "remove "+gid+" "+uid)
		w.WriteHeader(http.StatusNoContent)
	})
	admin.HandleFunc("GET /admin-events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		from, _ := strconv.ParseInt(q.Get("dateFrom"), 10, 64)
		var out []map[string]any
		// Newest first, as Keycloak sends them.
		for i := len(f.events) - 1; i >= 0; i-- {
			ev := f.events[i]
			if ev["time"].(int64) >= from && ev["resourceType"] == q.Get("resourceTypes") && ev["operationType"] == q.Get("operationTypes") {
				out = append(out, ev)
			}
		}
		page(w, r, out)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		code, failing := f.fail[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if failing {
			errorJSON(w, code, `{"error":"HTTP 403 Forbidden"}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/admin/") && r.Header.Get("Authorization") != "Bearer fake-access-token" {
			errorJSON(w, http.StatusUnauthorized, `{"error":"HTTP 401 Unauthorized"}`)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// addEvent records a group membership event at a time.
func (f *fake) addEvent(id string, at time.Time, op, user, group string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, map[string]any{
		"id": id, "time": at.UnixMilli(), "realmId": realmID, "operationType": op, "resourceType": "GROUP_MEMBERSHIP",
		"resourcePath":   "users/" + user + "/groups/" + group,
		"authDetails":    map[string]any{"realmId": realmID, "clientId": cOrders, "userId": uAda, "ipAddress": "10.0.0.1"},
		"details":        map[string]any{"username": f.users[user]["username"], "email": f.users[user]["email"]},
		"representation": `{"id":"` + group + `"}`,
	})
}
