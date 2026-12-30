package googleworkspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
)

const (
	testToken = "ya29.test-token"

	gEng    = "01eng000000001"
	gData   = "01data00000001"
	gAdmins = "01admins000001"
	gOther  = "01other0000001"
	ouRoot  = "03root00000001"
	ouEng   = "03eng000000001"
	ouData  = "03data00000001"
	drvEng  = "0AEngDrive0001"
	drvFin  = "0AFinDrive0001"
)

// fake is an in-memory Google Workspace account speaking the Directory, Drive and Reports APIs' shapes, as Google's discovery documents give them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	// pageSize is how many items the fake puts on a page, whatever maxResults asks for, so paging is exercised.
	pageSize int
	groups   []map[string]any
	members  map[string][]map[string]any
	users    map[string]map[string]any
	units    []map[string]any
	drives   []map[string]any
	perms    map[string][]map[string]any
	folders  map[string][]map[string]any
	activity []map[string]any
	// fail makes a path prefix answer with a status.
	fail     map[string]int
	writes   []string
	requests []string
}

func groupObj(id, email, name, desc string, aliases ...string) map[string]any {
	g := map[string]any{
		"kind": "admin#directory#group", "id": id, "etag": "\"e\"", "email": email, "name": name, "description": desc,
		"adminCreated": true, "directMembersCount": "3", "nonEditableAliases": []string{email + ".test-google-a.com"},
	}
	if len(aliases) > 0 {
		g["aliases"] = aliases
	}
	return g
}

func memberObj(id, email, typ, role, status string) map[string]any {
	return map[string]any{"kind": "admin#directory#member", "id": id, "email": email, "type": typ, "role": role, "status": status, "delivery_settings": "ALL_MAIL"}
}

// userObj is a full user record, privacy traps included: a fake that ignores the field mask still sends them, and none may reach the catalog.
func userObj(email, fullName string) map[string]any {
	return map[string]any{
		"kind": "admin#directory#user", "id": "1" + strings.Repeat("0", 10), "primaryEmail": email,
		"name":          map[string]any{"fullName": fullName, "givenName": strings.Fields(fullName)[0]},
		"phones":        []map[string]any{{"value": "+44 770000770077 900123", "type": "mobile"}},
		"addresses":     []map[string]any{{"formatted": "1 Secret Lane, London", "type": "home"}},
		"relations":     []map[string]any{{"value": "boss@example.com", "type": "manager"}},
		"organizations": []map[string]any{{"title": "Staff Engineer", "department": "Platform"}},
		"externalIds":   []map[string]any{{"value": "EMP-4242", "type": "organization"}},
		"customSchemas": map[string]any{"HR": map[string]any{"salary_band": "L7-SECRET"}},
	}
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		t:        t,
		pageSize: 2,
		groups: []map[string]any{
			groupObj(gEng, "eng@example.com", "Engineering", "Everyone who builds the product", "engineering@example.com"),
			groupObj(gData, "data@example.com", "Data", "Data platform team"),
			groupObj(gAdmins, "admins@example.com", "Admins", ""),
		},
		members: map[string][]map[string]any{
			gEng: {
				memberObj("u1", "ada@example.com", "USER", "OWNER", "ACTIVE"),
				memberObj("u2", "old@example.com", "USER", "MEMBER", "SUSPENDED"),
				memberObj(gData, "data@example.com", "GROUP", "MEMBER", ""),
				memberObj("u9", "friend@gmail.com", "USER", "MEMBER", "ACTIVE"),
			},
			gData: {
				memberObj("u3", "grace@example.com", "USER", "MEMBER", "ACTIVE"),
				memberObj("u4", "linus@example.com", "USER", "MEMBER", "ACTIVE"),
			},
			gAdmins: {},
		},
		users: map[string]map[string]any{
			"ada@example.com":   userObj("ada@example.com", "Ada Lovelace"),
			"grace@example.com": userObj("grace@example.com", "Grace Hopper"),
			"linus@example.com": userObj("linus@example.com", "Linus Torvalds"),
			"old@example.com":   userObj("old@example.com", "Old Timer"),
		},
		units: []map[string]any{
			{"kind": "admin#directory#orgUnit", "orgUnitId": "id:" + ouData, "orgUnitPath": "/Engineering/Data", "name": "Data", "description": "", "parentOrgUnitId": "id:" + ouEng, "parentOrgUnitPath": "/Engineering", "blockInheritance": false},
			{"kind": "admin#directory#orgUnit", "orgUnitId": "id:" + ouEng, "orgUnitPath": "/Engineering", "name": "Engineering", "description": "Engineering staff", "parentOrgUnitId": "id:" + ouRoot, "parentOrgUnitPath": "/"},
		},
		drives: []map[string]any{
			{"kind": "drive#drive", "id": drvEng, "name": "Engineering", "createdTime": "2024-03-01T10:00:00.000Z", "hidden": false, "colorRgb": "#ffffff",
				"restrictions": map[string]any{"domainUsersOnly": true, "copyRequiresWriterPermission": false, "downloadRestriction": map[string]any{"restrictedForReaders": true}}},
			{"kind": "drive#drive", "id": drvFin, "name": "Finance", "createdTime": "2024-04-01T10:00:00.000Z", "hidden": true},
		},
		perms: map[string][]map[string]any{
			drvEng: {
				{"kind": "drive#permission", "id": "p1", "type": "group", "emailAddress": "eng@example.com", "role": "organizer", "displayName": "Engineering"},
				{"kind": "drive#permission", "id": "p2", "type": "group", "emailAddress": "Data@example.com", "role": "writer"},
				{"kind": "drive#permission", "id": "p3", "type": "user", "emailAddress": "ada@example.com", "role": "organizer", "displayName": "Ada Lovelace"},
				{"kind": "drive#permission", "id": "p4", "type": "domain", "domain": "example.com", "role": "reader"},
				{"kind": "drive#permission", "id": "p5", "type": "group", "emailAddress": "outside@partner.test", "role": "reader"},
			},
			drvFin: {
				{"kind": "drive#permission", "id": "p6", "type": "user", "emailAddress": "cfo@example.com", "role": "organizer"},
			},
		},
		folders: map[string][]map[string]any{
			drvEng: {{"kind": "drive#file", "id": "1RFCsFolder", "name": "RFCs"}},
		},
		fail: map[string]int{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// source is a Source that reaches the fake with a fixed token.
func (f *fake) source() *Source {
	return &Source{endpoint: f.srv.URL, tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: testToken, TokenType: "Bearer"})}
}

func testConfig(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{
		"admin_email": "it-admin@example.com",
		"credentials": map[string]any{"credentials_json": "{}"},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func (f *fake) write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fake) errorf(w http.ResponseWriter, status int, msg string) {
	f.write(w, status, map[string]any{"error": map[string]any{"code": status, "message": msg, "errors": []map[string]any{{"message": msg, "reason": "x"}}}})
}

// page returns items[from:from+pageSize] and the next token.
func (f *fake) page(r *http.Request, n int) (int, int, string) {
	from, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
	to := min(from+f.pageSize, n)
	next := ""
	if to < n {
		next = strconv.Itoa(to)
	}
	return from, to, next
}

func (f *fake) groupByKey(key string) map[string]any {
	key = strings.ToLower(key)
	for _, g := range f.groups {
		if g["id"] == key || strings.ToLower(g["email"].(string)) == key {
			return g
		}
		if as, ok := g["aliases"].([]string); ok && slices.Contains(as, key) {
			return g
		}
	}
	return nil
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		f.errorf(w, http.StatusUnauthorized, "no token")
		return
	}
	for prefix, status := range f.fail {
		if strings.HasPrefix(r.URL.Path, prefix) {
			f.errorf(w, status, "refused")
			return
		}
	}
	p := r.URL.Path
	q := r.URL.Query()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/admin/directory/v1/groups" && r.Method == http.MethodGet:
		if q.Get("customer") == "" {
			f.errorf(w, http.StatusBadRequest, "customer missing")
			return
		}
		from, to, next := f.page(r, len(f.groups))
		f.write(w, 200, map[string]any{"kind": "admin#directory#groups", "groups": f.groups[from:to], "nextPageToken": next})
	case strings.HasPrefix(p, "/admin/directory/v1/groups/") && len(parts) == 5:
		g := f.groupByKey(parts[4])
		if g == nil {
			f.errorf(w, 404, "Resource Not Found: groupKey")
			return
		}
		f.write(w, 200, g)
	case strings.HasPrefix(p, "/admin/directory/v1/groups/") && len(parts) == 6 && parts[5] == "members":
		id := parts[4]
		if r.Method == http.MethodPost {
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			f.writes = append(f.writes, "add "+id+" "+m["email"].(string)+" "+m["role"].(string))
			nm := memberObj("u"+strconv.Itoa(len(f.writes)+10), m["email"].(string), "USER", m["role"].(string), "ACTIVE")
			f.members[id] = append(f.members[id], nm)
			f.write(w, 200, nm)
			return
		}
		ms := f.members[id]
		from, to, next := f.page(r, len(ms))
		f.write(w, 200, map[string]any{"kind": "admin#directory#members", "members": ms[from:to], "nextPageToken": next})
	case strings.HasPrefix(p, "/admin/directory/v1/groups/") && len(parts) == 7 && parts[5] == "members":
		id, key := parts[4], strings.ToLower(parts[6])
		for i, m := range f.members[id] {
			if m["email"] == key || m["id"] == key {
				if r.Method == http.MethodDelete {
					f.writes = append(f.writes, "remove "+id+" "+key)
					f.members[id] = slices.Delete(f.members[id], i, i+1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				f.write(w, 200, m)
				return
			}
		}
		f.errorf(w, 404, "Resource Not Found: memberKey")
	case strings.HasPrefix(p, "/admin/directory/v1/users/"):
		if q.Get("viewType") != "domain_public" || q.Get("fields") != userFields {
			f.errorf(w, 400, "the plugin must ask for the public view with a field mask")
			return
		}
		u, ok := f.users[strings.ToLower(parts[4])]
		if !ok {
			f.errorf(w, 404, "Resource Not Found: userKey")
			return
		}
		f.write(w, 200, u)
	case strings.HasPrefix(p, "/admin/directory/v1/customer/") && strings.HasSuffix(p, "/orgunits"):
		f.write(w, 200, map[string]any{"kind": "admin#directory#org_units", "organizationUnits": f.units})
	case p == "/drive/v3/drives":
		if q.Get("useDomainAdminAccess") != "true" {
			f.errorf(w, 400, "admin access needed")
			return
		}
		from, to, next := f.page(r, len(f.drives))
		f.write(w, 200, map[string]any{"kind": "drive#driveList", "drives": f.drives[from:to], "nextPageToken": next})
	case strings.HasPrefix(p, "/drive/v3/files/") && strings.HasSuffix(p, "/permissions"):
		ps := f.perms[parts[3]]
		from, to, next := f.page(r, len(ps))
		f.write(w, 200, map[string]any{"kind": "drive#permissionList", "permissions": ps[from:to], "nextPageToken": next})
	case p == "/drive/v3/files":
		id := q.Get("driveId")
		fs, ok := f.folders[id]
		if !ok {
			f.errorf(w, 404, "Shared drive not found: "+id)
			return
		}
		f.write(w, 200, map[string]any{"kind": "drive#fileList", "files": fs})
	case p == "/admin/reports/v1/activity/users/all/applications/admin":
		f.write(w, 200, map[string]any{"kind": "admin#reports#activities", "items": f.activity})
	default:
		f.errorf(w, 404, "no such path "+p)
	}
}
