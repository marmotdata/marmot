package entraid

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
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
	testTenant = "6b1e0000-0000-4000-8000-00000000000a"
	testClient = "6b1e0000-0000-4000-8000-00000000000b"
	testSecret = "test-client-secret"

	gEng     = "0e000000-0000-4000-8000-000000000001"
	gPlat    = "0e000000-0000-4000-8000-000000000002"
	gAdmins  = "0e000000-0000-4000-8000-000000000003"
	gTeam    = "0e000000-0000-4000-8000-000000000004"
	gSynced  = "0e000000-0000-4000-8000-000000000005"
	gMailSec = "0e000000-0000-4000-8000-000000000006"
	gDL      = "0e000000-0000-4000-8000-000000000007"
	spSF     = "5b000000-0000-4000-8000-000000000001"
	spGraph  = "5b000000-0000-4000-8000-000000000002"
	spMI     = "5b000000-0000-4000-8000-000000000003"
	appSF    = "a0000000-0000-4000-8000-000000000001"
	auEMEA   = "ad000000-0000-4000-8000-000000000001"
	uAda     = "c0000000-0000-4000-8000-000000000001"
	uGrace   = "c0000000-0000-4000-8000-000000000002"
	uLinus   = "c0000000-0000-4000-8000-000000000003"
)

// fake is an in-memory Entra ID tenant speaking Microsoft Graph v1.0 and the Microsoft identity platform's shapes, as Microsoft's published Graph OpenAPI description and reference give them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	// graphHost and loginHost are the hosts the fake answers for.
	graphHost, loginHost string
	// pageSize is how many items the fake puts on a page, whatever $top asks for, so paging is exercised.
	pageSize int
	groups   []map[string]any
	users    map[string]map[string]any
	members  map[string][]string
	sps      []map[string]any
	assigned map[string][]map[string]any
	units    []map[string]any
	unitGrps map[string][]string
	audits   []map[string]any
	// fail makes a path answer with that status.
	fail map[string]int
	// writes records each membership change.
	writes   []string
	tokens   []url.Values
	requests []string
	unknown  []string
}

func groupObj(id, name, desc string, types []string, security, mail bool) map[string]any {
	return map[string]any{
		"id": id, "displayName": name, "description": desc, "groupTypes": types,
		"securityEnabled": security, "mailEnabled": mail, "mail": nil,
		"createdDateTime": "2025-01-02T03:04:05Z", "renewedDateTime": "2026-12-19T00:00:00Z",
		"onPremisesSyncEnabled": nil, "onPremisesLastSyncDateTime": nil, "visibility": nil,
		"membershipRule": nil, "membershipRuleProcessingState": nil,
	}
}

func userObj(id, name, upn, mail string) map[string]any {
	return map[string]any{
		"@odata.type": "#microsoft.graph.user",
		"id":          id, "displayName": name, "userPrincipalName": upn, "mail": mail,
		"mobilePhone": "+44 770000770077 900123", "businessPhones": []string{"+44 20 794600467946 0000"},
		"jobTitle": "Principal Engineer", "employeeId": "EMP-4711", "officeLocation": "Building 7",
		"manager": map[string]any{"id": uLinus, "displayName": "Linus Torvalds"},
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, graphHost: "graph.microsoft.com", loginHost: "login.microsoftonline.com", pageSize: 2, fail: map[string]int{}}
	admins := groupObj(gAdmins, "Tenant Admins", "Everyone with an admin role", []string{"DynamicMembership"}, true, false)
	admins["membershipRule"] = `user.department -eq "IT"`
	admins["membershipRuleProcessingState"] = "Paused"
	team := groupObj(gTeam, "Data Team", "The data team's Microsoft 365 group", []string{"Unified"}, false, true)
	team["mail"] = "data-team@contoso.com"
	team["visibility"] = "Private"
	synced := groupObj(gSynced, "AD Finance", "", []string{}, true, false)
	synced["onPremisesSyncEnabled"] = true
	synced["onPremisesSamAccountName"] = "FinanceGrp"
	mailSec := groupObj(gMailSec, "Payroll", "", []string{}, true, true)
	mailSec["mail"] = "payroll@contoso.com"
	f.groups = []map[string]any{
		groupObj(gEng, "Engineering", "Everyone who builds the product", []string{}, true, false),
		groupObj(gPlat, "Platform", "", []string{}, true, false),
		admins, team, synced, mailSec,
		groupObj(gDL, "All staff", "Distribution list", []string{}, false, true),
	}
	f.users = map[string]map[string]any{
		uAda:   userObj(uAda, "Ada Lovelace", "ada@contoso.com", "ada@contoso.com"),
		uGrace: userObj(uGrace, "Grace Hopper", "grace@contoso.onmicrosoft.com", ""),
		uLinus: userObj(uLinus, "Linus Torvalds", "linus@contoso.com", "linus.t@contoso.com"),
	}
	f.members = map[string][]string{
		gEng:    {uAda, uGrace, uLinus},
		gPlat:   {gEng, uLinus},
		gAdmins: {uAda, gPlat},
		gTeam:   {uGrace},
		gSynced: {},
	}
	secret := map[string]any{"keyId": "ee000000-0000-4000-8000-000000000001", "displayName": "prod", "secretText": "never-read-secret", "hint": "nev"}
	f.sps = []map[string]any{
		{"id": spSF, "appId": appSF, "displayName": "Salesforce", "description": "CRM", "appRoleAssignmentRequired": true, "signInAudience": "AzureADMyOrg",
			"servicePrincipalType": "Application", "tags": []string{"WindowsAzureActiveDirectoryIntegratedApp"},
			"passwordCredentials": []any{secret}, "keyCredentials": []any{map[string]any{"keyId": "ee000000-0000-4000-8000-000000000002", "key": "bmV2ZXItcmVhZC1rZXk="}},
			"tokenEncryptionKeyId": "ee000000-0000-4000-8000-000000000003", "preferredTokenSigningKeyThumbprint": "ABCDEF0123"},
		{"id": spGraph, "appId": "00000003-0000-0000-c000-000000000000", "displayName": "Microsoft Graph", "servicePrincipalType": "Application", "tags": []string{}},
		{"id": spMI, "appId": "a0000000-0000-4000-8000-000000000003", "displayName": "vm-identity", "servicePrincipalType": "ManagedIdentity", "tags": []string{"WindowsAzureActiveDirectoryIntegratedApp"}},
	}
	f.assigned = map[string][]map[string]any{
		spSF: {
			{"principalId": gEng, "principalType": "Group", "principalDisplayName": "Engineering"},
			{"principalId": uAda, "principalType": "User", "principalDisplayName": "Ada Lovelace"},
			{"principalId": gDL, "principalType": "Group", "principalDisplayName": "All staff"},
			{"principalId": gSynced, "principalType": "Group", "principalDisplayName": "AD Finance"},
		},
	}
	f.units = []map[string]any{{"id": auEMEA, "displayName": "EMEA", "description": "Europe", "membershipType": nil, "visibility": "HiddenMembership"}}
	f.unitGrps = map[string][]string{auEMEA: {gEng, uAda, gSynced}}
	f.srv = httptest.NewServer(f.handler())
	t.Cleanup(f.srv.Close)
	return f
}

// transport sends every request, whatever its host, to the fake, as an HTTPS proxy in front of Microsoft would.
type transport struct{ base *url.URL }

func (tr transport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("X-Original-Host", req.URL.Host)
	r.URL.Scheme = tr.base.Scheme
	r.URL.Host = tr.base.Host
	r.Host = ""
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fake) source() *Source {
	u, _ := url.Parse(f.srv.URL)
	return &Source{transport: transport{base: u}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func graphError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

func (f *fake) group(id string) map[string]any {
	for _, g := range f.groups {
		if strings.EqualFold(g["id"].(string), id) {
			return g
		}
	}
	return nil
}

func (f *fake) isGroup(id string) bool { return f.group(id) != nil }

// advanced refuses a cast or filter on members without the advanced query headers, as Graph does.
func advanced(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("ConsistencyLevel") != "eventual" {
		graphError(w, 400, "Request_UnsupportedQuery", "This query requires ConsistencyLevel: eventual")
		return false
	}
	return true
}

func (f *fake) handler() http.Handler {
	login := http.NewServeMux()
	login.HandleFunc("GET /{tenant}/v2.0/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		base := "https://" + f.loginHost + "/" + r.PathValue("tenant")
		writeJSON(w, 200, map[string]any{
			"token_endpoint":                        base + "/oauth2/v2.0/token",
			"authorization_endpoint":                base + "/oauth2/v2.0/authorize",
			"issuer":                                base + "/v2.0",
			"token_endpoint_auth_methods_supported": []string{"client_secret_post", "private_key_jwt", "client_secret_basic"},
		})
	})
	login.HandleFunc("GET /common/discovery/instance", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"tenant_discovery_endpoint": "https://" + f.loginHost + "/" + testTenant + "/v2.0/.well-known/openid-configuration",
			"api-version":               "1.1",
			"metadata":                  []any{map[string]any{"preferred_network": f.loginHost, "preferred_cache": f.loginHost, "aliases": []string{f.loginHost}}},
		})
	})
	login.HandleFunc("POST /{tenant}/oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.tokens = append(f.tokens, r.Form)
		ok := r.PathValue("tenant") == testTenant && r.Form.Get("grant_type") == "client_credentials" && r.Form.Get("client_id") == testClient &&
			slices.Contains(strings.Fields(r.Form.Get("scope")), "https://"+f.graphHost+"/.default") &&
			(r.Form.Get("client_secret") == testSecret || r.Form.Get("client_assertion") != "")
		if !ok {
			writeJSON(w, 401, map[string]any{"error": "invalid_client", "error_description": "AADSTS7000215: Invalid client secret provided."})
			return
		}
		writeJSON(w, 200, map[string]any{"token_type": "Bearer", "access_token": "fake-access-token", "expires_in": 3600})
	})

	graph := http.NewServeMux()
	graph.HandleFunc("GET /v1.0/groups", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.groups) })
	graph.HandleFunc("GET /v1.0/groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		if g := f.group(r.PathValue("id")); g != nil {
			writeJSON(w, 200, g)
			return
		}
		graphError(w, 404, "Request_ResourceNotFound", "Resource does not exist")
	})
	graph.HandleFunc("GET /v1.0/groups/{id}/members/graph.group", func(w http.ResponseWriter, r *http.Request) {
		if !advanced(w, r) {
			return
		}
		g := f.group(r.PathValue("id"))
		if g != nil && slices.Contains(g["groupTypes"].([]string), "Unified") {
			graphError(w, 400, "Request_UnsupportedQuery", "Unsupported cast on a Microsoft 365 group")
			return
		}
		var out []map[string]any
		for _, id := range f.members[r.PathValue("id")] {
			if m := f.group(id); m != nil {
				out = append(out, map[string]any{"@odata.type": "#microsoft.graph.group", "id": m["id"], "displayName": m["displayName"]})
			}
		}
		f.page(w, r, out)
	})
	graph.HandleFunc("GET /v1.0/groups/{id}/members/graph.user", func(w http.ResponseWriter, r *http.Request) {
		if !advanced(w, r) {
			return
		}
		var out []map[string]any
		filter := r.URL.Query().Get("$filter")
		for _, id := range f.members[r.PathValue("id")] {
			if u, ok := f.users[id]; ok {
				if filter != "" && filter != "id eq '"+id+"'" {
					continue
				}
				out = append(out, u)
			}
		}
		f.page(w, r, out)
	})
	graph.HandleFunc("POST /v1.0/groups/{id}/members/$ref", func(w http.ResponseWriter, r *http.Request) {
		var ref0 map[string]string
		// A client may compress request bodies, as Graph accepts.
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				graphError(w, 400, "Request_BadRequest", err.Error())
				return
			}
			body = zr
		}
		raw, _ := io.ReadAll(body)
		_ = json.Unmarshal(raw, &ref0)
		ref := ref0["@odata.id"]
		prefix := "https://" + f.graphHost + "/v1.0/directoryObjects/"
		if !strings.HasPrefix(ref, prefix) {
			graphError(w, 400, "Request_BadRequest", "Invalid object identifier "+ref)
			return
		}
		gid, uid := r.PathValue("id"), strings.TrimPrefix(ref, prefix)
		if slices.Contains(f.members[gid], uid) {
			graphError(w, 400, "Request_BadRequest", "One or more added object references already exist for the following modified properties: 'members'.")
			return
		}
		f.members[gid] = append(f.members[gid], uid)
		f.writes = append(f.writes, "add "+gid+" "+uid+" "+r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusNoContent)
	})
	graph.HandleFunc("DELETE /v1.0/groups/{gid}/members/{uid}/$ref", func(w http.ResponseWriter, r *http.Request) {
		gid, uid := r.PathValue("gid"), r.PathValue("uid")
		if !slices.Contains(f.members[gid], uid) {
			graphError(w, 404, "Request_ResourceNotFound", "Resource does not exist")
			return
		}
		f.members[gid] = slices.DeleteFunc(f.members[gid], func(s string) bool { return s == uid })
		f.writes = append(f.writes, "remove "+gid+" "+uid)
		w.WriteHeader(http.StatusNoContent)
	})
	graph.HandleFunc("GET /v1.0/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		for uid, u := range f.users {
			if uid == id || strings.EqualFold(u["userPrincipalName"].(string), id) {
				writeJSON(w, 200, u)
				return
			}
		}
		graphError(w, 404, "Request_ResourceNotFound", "Resource '"+id+"' does not exist")
	})
	graph.HandleFunc("GET /v1.0/servicePrincipals", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.sps) })
	graph.HandleFunc("GET /v1.0/servicePrincipals/{id}/appRoleAssignedTo", func(w http.ResponseWriter, r *http.Request) {
		f.page(w, r, f.assigned[r.PathValue("id")])
	})
	graph.HandleFunc("GET /v1.0/directory/administrativeUnits", func(w http.ResponseWriter, r *http.Request) { f.page(w, r, f.units) })
	graph.HandleFunc("GET /v1.0/directory/administrativeUnits/{id}/members/graph.group", func(w http.ResponseWriter, r *http.Request) {
		if !advanced(w, r) {
			return
		}
		var out []map[string]any
		for _, id := range f.unitGrps[r.PathValue("id")] {
			if f.isGroup(id) {
				out = append(out, map[string]any{"@odata.type": "#microsoft.graph.group", "id": id})
			}
		}
		f.page(w, r, out)
	})
	graph.HandleFunc("GET /v1.0/auditLogs/directoryAudits", func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("$filter")
		const prefix = "activityDisplayName eq 'Add member to group' and activityDateTime ge "
		if !strings.HasPrefix(filter, prefix) {
			graphError(w, 400, "BadRequest", "bad audit filter "+filter)
			return
		}
		since := strings.TrimPrefix(filter, prefix)
		var out []map[string]any
		for _, e := range f.audits {
			if e["activityDateTime"].(string) >= since {
				out = append(out, e)
			}
		}
		f.page(w, r, out)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		host := r.Header.Get("X-Original-Host")
		f.requests = append(f.requests, r.Method+" "+host+r.URL.Path)
		if code, ok := f.fail[r.URL.Path]; ok {
			graphError(w, code, "Authorization_RequestDenied", "Insufficient privileges to complete the operation.")
			return
		}
		mux := graph
		switch host {
		case f.loginHost:
			mux = login
		case f.graphHost:
			if r.Header.Get("Authorization") != "Bearer fake-access-token" {
				graphError(w, 401, "InvalidAuthenticationToken", "Access token is empty.")
				return
			}
		default:
			http.Error(w, "wrong host "+host, http.StatusMisdirectedRequest)
			return
		}
		if _, pattern := mux.Handler(r); pattern == "" {
			f.unknown = append(f.unknown, r.Method+" "+host+r.URL.String())
		}
		mux.ServeHTTP(w, r)
	})
}

// page serves items a page at a time with Graph's @odata.nextLink, the $skiptoken being the index of the next item.
func (f *fake) page(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	start := 0
	if s := r.URL.Query().Get("$skiptoken"); s != "" {
		start, _ = strconv.Atoi(s)
	} else if r.URL.Query().Get("$top") == "" && r.URL.Query().Get("$filter") == "" {
		http.Error(w, "no $top", http.StatusBadRequest)
		return
	}
	start = min(start, len(items))
	end := min(start+f.pageSize, len(items))
	out := map[string]any{"@odata.context": "https://" + f.graphHost + "/v1.0/$metadata#directoryObjects", "value": items[start:end]}
	if items[start:end] == nil {
		out["value"] = []any{}
	}
	if end < len(items) {
		q := r.URL.Query()
		q.Set("$skiptoken", strconv.Itoa(end))
		out["@odata.nextLink"] = "https://" + f.graphHost + r.URL.Path + "?" + q.Encode()
	}
	writeJSON(w, 200, out)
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

func (f *fake) String() string { return fmt.Sprint(f.requests) }
