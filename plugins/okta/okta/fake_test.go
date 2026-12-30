package okta

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	testToken = "00TESTtokenTESTtokenTESTtokenTESTtoken00"
	testOrg   = "https://acme.okta.com"

	gEng     = "00gENG0000000000000a"
	gPlat    = "00gPLAT000000000000a"
	gAdmins  = "00gADMIN00000000000a"
	gAD      = "00gAD00000000000000a"
	gAll     = "00gALL0000000000000a"
	appSF    = "0oaSF00000000000000a"
	appGH    = "0oaGH00000000000000a"
	appOld   = "0oaOLD0000000000000a"
	appAD    = "0oaAD00000000000000a"
	uAda     = "00uADA0000000000000a"
	uGrace   = "00uGRACE00000000000a"
	uLinus   = "00uLINUS00000000000a"
	uRetired = "00uRETIRED000000000a"
)

// fake is an in-memory Okta org speaking the Management API's shapes, as Okta's published OpenAPI description gives them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	// pageSize is how many items the fake puts on a page, whatever limit asks for, so paging is exercised.
	pageSize int
	groups   []map[string]any
	apps     []map[string]any
	appGrps  map[string][]string
	rules    []map[string]any
	users    map[string]map[string]any
	members  map[string][]string
	logs     []map[string]any
	// fail makes a path answer 403.
	fail map[string]int
	// writes records each membership change.
	writes        []string
	tokenRequests int
	tokenScopes   []string
	requests      []string
}

func groupObj(id, typ, name, desc string) map[string]any {
	return map[string]any{
		"id": id, "type": typ, "created": "2025-01-02T03:04:05.000Z",
		"lastUpdated":           "2026-12-01T00:00:00.000Z",
		"lastMembershipUpdated": "2026-12-19T00:00:00.000Z",
		"objectClass":           []string{"okta:user_group"},
		"profile":               map[string]any{"name": name, "description": desc},
		"_links":                map[string]any{"self": map[string]any{"href": testOrg + "/api/v1/groups/" + id}},
	}
}

func userObj(id, status, email, first, last string) map[string]any {
	return map[string]any{
		"id": id, "status": status,
		"profile": map[string]any{
			"login": email, "email": email, "firstName": first, "lastName": last,
			"mobilePhone": "+44 770000770077 900000", "title": "Engineer", "employeeNumber": "123400432100",
		},
	}
}

func ruleObj(id, name, status, expression, target string) map[string]any {
	return map[string]any{
		"id": id, "type": "group_rule", "name": name, "status": status,
		"conditions": map[string]any{
			"expression": map[string]any{"type": "urn:okta:expression:1.0", "value": expression},
			"people":     map[string]any{"users": map[string]any{"exclude": []string{}}},
		},
		"actions": map[string]any{"assignUserToGroups": map[string]any{"groupIds": []string{target}}},
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, pageSize: 2, fail: map[string]int{}}
	ad := groupObj(gAD, groupApp, "AD Finance", "From Active Directory")
	ad["objectClass"] = []string{"okta:windows_security_principal"}
	ad["_links"].(map[string]any)["source"] = map[string]any{"href": testOrg + "/api/v1/apps/" + appAD}
	f.groups = []map[string]any{
		groupObj(gEng, groupOkta, "Engineering", "Everyone who builds the product"),
		groupObj(gPlat, groupOkta, "Platform", ""),
		groupObj(gAdmins, groupOkta, "Okta Admins", "Super admins"),
		ad,
		groupObj(gAll, groupBuiltIn, "Everyone", "All users in your organization"),
	}
	f.apps = []map[string]any{
		{"id": appSF, "name": "salesforce", "label": "Salesforce", "status": "ACTIVE", "signOnMode": "SAML_2_0", "created": "2024-05-01T00:00:00.000Z",
			"credentials": map[string]any{"userNameTemplate": map[string]any{"template": "${source.login}"}}},
		{"id": appGH, "name": "oidc_client", "label": "GitHub Enterprise", "status": "ACTIVE", "signOnMode": "OPENID_CONNECT", "created": "2024-06-01T00:00:00.000Z",
			"credentials": map[string]any{"oauthClient": map[string]any{"client_id": appGH, "client_secret": "never-read"}}},
		{"id": appOld, "name": "bookmark", "label": "Old wiki", "status": "INACTIVE", "signOnMode": "BOOKMARK", "created": "2020-01-01T00:00:00.000Z"},
		{"id": appAD, "name": "active_directory", "label": "acme.local", "status": "ACTIVE", "signOnMode": "MFA_AS_SERVICE", "created": "2023-01-01T00:00:00.000Z"},
	}
	f.appGrps = map[string][]string{appSF: {gEng, gAD}, appGH: {gEng, gPlat, gAll}, appOld: {gEng}, appAD: {}}
	f.rules = []map[string]any{
		ruleObj("0prENG", "Engineers to Platform", "ACTIVE", `isMemberOfAnyGroup("`+gEng+`", "00gUNKNOWN000000000a") && user.department == "Platform"`, gPlat),
		ruleObj("0prNAME", "Finance by name", "ACTIVE", `isMemberOfGroupName("AD Finance")`, gEng),
		ruleObj("0prOFF", "Switched off", "INACTIVE", `isMemberOfGroup("`+gAdmins+`")`, gEng),
		ruleObj("0prPRE", "Prefix match", "ACTIVE", `isMemberOfGroupNameStartsWith("Plat")`, gAdmins),
	}
	f.users = map[string]map[string]any{
		uAda:     userObj(uAda, "ACTIVE", "ada@acme.com", "Ada", "Lovelace"),
		uGrace:   userObj(uGrace, "ACTIVE", "grace@acme.com", "Grace", "Hopper"),
		uLinus:   userObj(uLinus, "ACTIVE", "linus@acme.com", "Linus", "Torvalds"),
		uRetired: userObj(uRetired, "DEPROVISIONED", "old@acme.com", "Old", "Timer"),
	}
	f.users[uGrace]["profile"].(map[string]any)["displayName"] = "Rear Admiral Hopper"
	f.members = map[string][]string{
		gEng:    {uAda, uGrace, uLinus, uRetired},
		gPlat:   {uLinus},
		gAdmins: {uAda},
		gAD:     {},
		gAll:    {uAda, uGrace, uLinus, uRetired},
	}
	f.srv = httptest.NewServer(f.handler())
	t.Cleanup(f.srv.Close)
	return f
}

// transport sends every request, whatever its host, to the fake, as an HTTPS proxy in front of the org would.
type transport struct{ base *url.URL }

func (tr transport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("X-Original-Host", req.URL.Host)
	r.URL.Scheme = tr.base.Scheme
	r.URL.Host = tr.base.Host
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fake) source() *Source {
	u, _ := url.Parse(f.srv.URL)
	return &Source{transport: transport{base: u}}
}

func (f *fake) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	return h == "SSWS "+testToken || h == "Bearer fake-access-token"
}

func (f *fake) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/v1/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.tokenRequests++
		f.tokenScopes = append(f.tokenScopes, r.Form.Get("scope"))
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" || r.Form.Get("client_assertion") == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":"invalid_client"}`)
			return
		}
		writeJSON(w, map[string]any{"token_type": "Bearer", "access_token": "fake-access-token", "expires_in": 3600, "scope": r.Form.Get("scope")})
	})
	mux.HandleFunc("GET /api/v1/groups", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.groups) })
	mux.HandleFunc("GET /api/v1/groups/rules", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.rules) })
	mux.HandleFunc("GET /api/v1/groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		for _, g := range f.groups {
			if g["id"] == r.PathValue("id") {
				writeJSON(w, g)
				return
			}
		}
		notFound(w)
	})
	mux.HandleFunc("GET /api/v1/groups/{id}/users", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, id := range f.members[r.PathValue("id")] {
			out = append(out, f.users[id])
		}
		f.page(w, r, out)
	})
	mux.HandleFunc("PUT /api/v1/groups/{gid}/users/{uid}", func(w http.ResponseWriter, r *http.Request) {
		gid, uid := r.PathValue("gid"), r.PathValue("uid")
		if !slices.Contains(f.members[gid], uid) {
			f.members[gid] = append(f.members[gid], uid)
		}
		f.writes = append(f.writes, "add "+gid+" "+uid+" "+r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /api/v1/groups/{gid}/users/{uid}", func(w http.ResponseWriter, r *http.Request) {
		gid, uid := r.PathValue("gid"), r.PathValue("uid")
		f.members[gid] = slices.DeleteFunc(f.members[gid], func(s string) bool { return s == uid })
		f.writes = append(f.writes, "remove "+gid+" "+uid)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		for uid, u := range f.users {
			if uid == id || u["profile"].(map[string]any)["login"] == id {
				writeJSON(w, u)
				return
			}
		}
		notFound(w)
	})
	mux.HandleFunc("GET /api/v1/users/{id}/groups", func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{}
		for _, g := range f.groups {
			if slices.Contains(f.members[g["id"].(string)], r.PathValue("id")) {
				out = append(out, g)
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/v1/apps", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.apps) })
	mux.HandleFunc("GET /api/v1/apps/{id}/groups", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for i, id := range f.appGrps[r.PathValue("id")] {
			out = append(out, map[string]any{"id": id, "priority": i, "profile": map[string]any{"role": "admin"}})
		}
		f.page(w, r, out)
	})
	mux.HandleFunc("GET /api/v1/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("filter") != `eventType eq "group.user_membership.add"` || q.Get("sortOrder") != "ASCENDING" || q.Get("since") == "" || q.Get("until") == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"errorCode":"E0000031","errorSummary":"bad log query"}`)
			return
		}
		var out []map[string]any
		for _, e := range f.logs {
			p := e["published"].(string)
			if p >= q.Get("since") && p <= q.Get("until") {
				out = append(out, e)
			}
		}
		f.page(w, r, out)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		if r.Header.Get("X-Original-Host") != "acme.okta.com" {
			http.Error(w, "wrong host "+r.Header.Get("X-Original-Host"), http.StatusMisdirectedRequest)
			return
		}
		if code, ok := f.fail[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, `{"errorCode":"E0000006","errorSummary":"You do not have permission to perform the requested action"}`)
			return
		}
		if r.URL.Path != "/oauth2/v1/token" && !f.authorized(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"errorCode":"E0000011","errorSummary":"Invalid token provided"}`)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// page serves items a page at a time with Okta's Link header, the cursor being the index of the next item.
func (f *fake) page(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	if r.URL.Query().Get("limit") == "" {
		http.Error(w, "no limit", http.StatusBadRequest)
		return
	}
	start := 0
	if a := r.URL.Query().Get("after"); a != "" {
		start, _ = strconv.Atoi(a)
	}
	start = min(start, len(items))
	end := min(start+f.pageSize, len(items))
	w.Header().Add("Link", "<"+testOrg+r.URL.Path+">; rel=\"self\"")
	if end < len(items) {
		q := r.URL.Query()
		q.Set("after", strconv.Itoa(end))
		w.Header().Add("Link", "<"+testOrg+r.URL.Path+"?"+q.Encode()+">; rel=\"next\"")
	}
	out := items[start:end]
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, out)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprint(w, `{"errorCode":"E0000007","errorSummary":"Not found: Resource not found"}`)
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
