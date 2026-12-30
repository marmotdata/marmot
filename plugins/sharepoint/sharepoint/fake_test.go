package sharepoint

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the Entra ID token endpoint and the Microsoft Graph routes the plugin calls, in the shapes the Graph v1.0 reference documents.

const (
	testTenant  = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient  = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret  = "s3cr3t-value"
	testToken   = "eyJ.fake.token"
	testSite    = "contoso.sharepoint.com,7a1b2c3d-0000-4000-8000-000000000001,7a1b2c3d-0000-4000-8000-000000000002"
	testTeamSit = "contoso.sharepoint.com,7a1b2c3d-0000-4000-8000-000000000003,7a1b2c3d-0000-4000-8000-000000000004"
	testDrive   = "b!FinanceDocs01"
	testTDrive  = "b!PlatformDocs01"
	testGroup   = "9c0d0000-0000-4000-8000-000000000020"
	testTeam    = "5e1f0000-0000-4000-8000-000000000010"
	testChannel = "19:a1b2c3d4e5f6@thread.tacv2"
	testList    = "11111111-2222-4333-8444-000000000001"
	testPage    = "22222222-3333-4444-8555-000000000001"
)

type route struct {
	status int
	body   string
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	routes   map[string]route
	requests []string
	agents   []string
	bodies   map[string]string
	headers  map[string]http.Header
	tokens   int
	// token is what a sign-in gives.
	token string
	// handle, when set, answers before the routes; it returns false to fall through.
	handle func(w http.ResponseWriter, r *http.Request, body string) bool
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, token: testToken, routes: map[string]route{}, bodies: map[string]string{}, headers: map[string]http.Header{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL + "/v1.0", watchInterval: 5 * time.Millisecond}
}

// on answers a request, written as "GET /sites/x" with the query when the plugin sends one.
func (f *fake) on(req string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[req] = route{status: status, body: strings.ReplaceAll(body, "{{base}}", f.srv.URL+"/v1.0")}
}

func secretConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body) //nolint:gosec // G705: a test fake writing its own fixtures
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		f.tokens++
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("client_id") != testClient ||
			r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != graphScope {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided. secret=`+r.PostForm.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+f.token+`"}`)
		return
	}
	key := r.Method + " " + strings.TrimPrefix(r.URL.EscapedPath(), "/v1.0")
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	f.requests = append(f.requests, key)
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	raw, _ := io.ReadAll(r.Body)
	f.bodies[key] = string(raw)
	f.headers[key] = r.Header.Clone()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		writeJSON(w, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"Access token is empty."}}`)
		return
	}
	if f.handle != nil && f.handle(w, r, string(raw)) {
		return
	}
	if rt, ok := f.routes[key]; ok {
		if rt.status == http.StatusNoContent {
			w.WriteHeader(rt.status)
			return
		}
		if strings.HasPrefix(rt.body, "raw:") {
			w.WriteHeader(rt.status)
			_, _ = io.WriteString(w, strings.TrimPrefix(rt.body, "raw:")) //nolint:gosec // G705: test fixture
			return
		}
		writeJSON(w, rt.status, rt.body)
		return
	}
	if body := f.permissions(key); body != "" {
		writeJSON(w, 200, body)
		return
	}
	writeJSON(w, 404, `{"error":{"code":"itemNotFound","message":"The resource could not be found."}}`)
}

const (
	testPagesList = "11111111-2222-4333-8444-0000000000aa"
	pagesDrive    = "b!Pages"
	itemPerms     = "/permissions"
	deltaQuery    = "/root/delta?$select=id,name,parentReference,root,shared,deleted"
	driveQuery    = "?$select=id,driveType,sharepointIds"
	ownersGrant   = `{"id":"o","roles":["owner"],"grantedToV2":{"siteGroup":{"id":"3","displayName":"Finance Owners"}}}`
	membersGrant  = `{"id":"m","roles":["write"],"grantedToV2":{"siteGroup":{"id":"5","displayName":"Finance Members"}}}`
	visitorsGrant = `{"id":"v","roles":["read"],"grantedToV2":{"siteGroup":{"id":"4","displayName":"Finance Visitors"}}}`
	everyoneGrant = `{"id":"e","roles":["read"],"grantedToV2":{"siteUser":{"id":"7","displayName":"Everyone except external users","loginName":"c:0-.f|rolemanager|spo-grid-all-users/0b1c2d3e-0000-4000-8000-000000000001"}}}`
	paulaGrant    = `{"id":"p","roles":["write"],"grantedToV2":{"user":{"id":"u9","displayName":"Paula"},"siteUser":{"id":"19","loginName":"paula"}}}`
	appGrant      = `{"id":"a","roles":["owner"],"grantedToIdentitiesV2":[{"application":{"id":"app","displayName":"Marmot"}}]}`
	orgLink       = `{"id":"l","roles":["read"],"link":{"scope":"organization","type":"view"}}`
)

// value is a collection of the given elements.
func value(elements ...string) string { return `{"value":[` + strings.Join(elements, ",") + `]}` }

// permissions answers what the plugin asks to learn who may see something, for whatever a test does not set: a site whose libraries, lists and pages are open to its owners, members and visitors.
func (f *fake) permissions(key string) string {
	path, get := strings.CutPrefix(key, "GET ")
	switch {
	case !get:
		return ""
	case strings.HasSuffix(path, itemPerms):
		return value(ownersGrant, membersGrant, visitorsGrant)
	case strings.HasSuffix(path, deltaQuery):
		return `{"value":[{"id":"01ROOT","name":"root","root":{},"shared":{}}],"@odata.deltaLink":"` + f.srv.URL + `/v1.0/drives/x/root/delta?token=d"}`
	case strings.HasSuffix(path, "/lists?$select=id,webUrl,system"):
		return value(`{"id":"` + testPagesList + `","webUrl":"https://contoso.sharepoint.com/sites/Finance/SitePages"}`)
	case strings.HasSuffix(path, "/lists/"+testPagesList+"/drive"):
		return `{"id":"` + pagesDrive + `"}`
	case strings.HasPrefix(path, "/drives/"+pagesDrive+"/root:/"):
		return `{"id":"01PAGEFILE01"}`
	case strings.HasPrefix(path, "/drives/") && strings.HasSuffix(path, driveQuery):
		return `{"driveType":"documentLibrary","sharepointIds":{"siteId":"7a1b2c3d-0000-4000-8000-000000000001","webId":"7a1b2c3d-0000-4000-8000-000000000002","siteUrl":"https://contoso.sharepoint.com/sites/Finance"}}`
	case path == "/sites/"+testSite+"/drives":
		return value(`{"id":"` + testDrive + `","driveType":"documentLibrary"}`)
	}
	return ""
}

func (f *fake) saw(req string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r == req {
			return true
		}
	}
	return false
}

// tenant loads the routes of a small tenant: the Finance site with a library holding a folder and two files, a list and a page, and the Data Platform team with two channels and its own site.
func (f *fake) tenant() {
	f.on("GET /sites/contoso.sharepoint.com:/sites/Finance", 200, `{
		"id": "`+testSite+`", "name": "Finance", "displayName": "Finance", "description": "Finance team site",
		"webUrl": "https://contoso.sharepoint.com/sites/Finance", "siteCollection": {"hostname": "contoso.sharepoint.com"},
		"lastModifiedDateTime": "2026-12-01T10:00:00Z"}`)
	f.on("GET /sites/"+testSite+"/drives", 200, `{"value": [{
		"id": "`+testDrive+`", "name": "Documents", "description": "Finance documents", "driveType": "documentLibrary",
		"webUrl": "https://contoso.sharepoint.com/sites/Finance/Shared%20Documents",
		"createdBy": {"user": {"displayName": "System Account"}},
		"owner": {"group": {"id": "`+testGroup+`", "displayName": "Finance"}},
		"quota": {"used": 123456}}]}`)
	f.on("GET /groups/"+testGroup+"/owners", 200, `{"value": [
		{"@odata.type": "#microsoft.graph.user", "id": "u1", "displayName": "Ana Lopez", "userPrincipalName": "ana@contoso.com"},
		{"@odata.type": "#microsoft.graph.user", "id": "u2", "displayName": "", "userPrincipalName": "ben@contoso.com"}]}`)
	f.on("GET /drives/"+testDrive+"/items/root/children?$top=200", 200, `{"value": [
		{"id": "01FOLDER0001", "name": "Reports", "webUrl": "https://contoso.sharepoint.com/sites/Finance/Shared%20Documents/Reports",
		 "folder": {"childCount": 1}, "createdBy": {"user": {"displayName": "Ana Lopez"}}, "size": 999},
		{"id": "01FILE000001", "name": "README.md", "webUrl": "https://contoso.sharepoint.com/sites/Finance/Shared%20Documents/README.md",
		 "file": {"mimeType": "text/markdown"}, "createdBy": {"user": {"displayName": "Ana Lopez"}}, "lastModifiedBy": {"user": {"displayName": "Ben Ode"}},
		 "createdDateTime": "2026-01-04T08:00:00Z", "lastModifiedDateTime": "2026-02-01T09:30:00Z", "size": 120}],
		"@odata.nextLink": "{{base}}/drives/`+testDrive+`/items/root/children?$top=200&$skiptoken=p2"}`)
	f.on("GET /drives/"+testDrive+"/items/root/children?$top=200&$skiptoken=p2", 200, `{"value": [
		{"id": "01GONE000001", "name": "old.txt", "deleted": {"state": "deleted"}}]}`)
	f.on("GET /drives/"+testDrive+"/items/01FOLDER0001/children?$top=200", 200, `{"value": [
		{"id": "01FILE000002", "name": "q4-summary.docx", "webUrl": "https://contoso.sharepoint.com/sites/Finance/Shared%20Documents/Reports/q4-summary.docx",
		 "file": {"mimeType": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		 "createdBy": {"user": {"displayName": "Ana Lopez"}}, "lastModifiedBy": {"user": {"displayName": "Ana Lopez"}},
		 "createdDateTime": "2026-01-10T08:00:00Z", "lastModifiedDateTime": "2026-01-11T08:00:00Z"}]}`)
	f.on("GET /sites/"+testSite+"/lists", 200, `{"value": [
		{"id": "`+testList+`", "name": "Datasets", "displayName": "Datasets", "description": "Datasets we publish",
		 "webUrl": "https://contoso.sharepoint.com/sites/Finance/Lists/Datasets", "createdBy": {"user": {"displayName": "Ana Lopez"}},
		 "list": {"hidden": false, "template": "genericList"}},
		{"id": "11111111-2222-4333-8444-000000000002", "name": "Shared Documents", "displayName": "Documents", "list": {"hidden": false, "template": "documentLibrary"}},
		{"id": "11111111-2222-4333-8444-000000000003", "name": "TaxonomyHiddenList", "displayName": "TaxonomyHiddenList", "list": {"hidden": true, "template": "genericList"}}]}`)
	f.on("GET /sites/"+testSite+"/lists/"+testList+"/columns", 200, `{"value": [
		{"name": "Title", "displayName": "Title", "required": true, "text": {}},
		{"name": "DatasetOwner", "displayName": "Owner", "description": "Who answers questions", "personOrGroup": {}},
		{"name": "Refresh", "displayName": "Refresh", "choice": {"choices": ["Daily", "Weekly"]}},
		{"name": "RowCount", "displayName": "Rows", "number": {}},
		{"name": "Modified", "displayName": "Modified", "readOnly": true, "dateTime": {}},
		{"name": "ContentType", "displayName": "Content Type", "hidden": true, "lookup": {}}]}`)
	f.on("GET /sites/"+testSite+"/pages/microsoft.graph.sitePage", 200, `{"value": [
		{"id": "`+testPage+`", "name": "Data-glossary.aspx", "title": "Data glossary", "description": "Terms we use",
		 "webUrl": "https://contoso.sharepoint.com/sites/Finance/SitePages/Data-glossary.aspx", "pageLayout": "article", "publishingState": {"level": "published", "versionId": "2.0"},
		 "createdBy": {"user": {"displayName": "Ana Lopez"}}, "lastModifiedBy": {"user": {"displayName": "Ben Ode"}}}]}`)
	f.on("GET /sites/"+testSite+"/pages/"+testPage+"/microsoft.graph.sitePage?$expand=canvasLayout", 200, `{
		"id": "`+testPage+`", "title": "Data glossary", "description": "Terms we use",
		"webUrl": "https://contoso.sharepoint.com/sites/Finance/SitePages/Data-glossary.aspx", "publishingState": {"level": "published", "versionId": "2.0"},
		"canvasLayout": {"horizontalSections": [{"columns": [{"webparts": [
			{"@odata.type": "#microsoft.graph.textWebPart", "innerHtml": "<h2>Revenue</h2><p>Money from <strong>orders</strong>, see <a href=\"https://contoso.example/rev\">the model</a>.</p>"},
			{"@odata.type": "#microsoft.graph.standardWebPart", "webPartType": "image"}]}]}],
		"verticalSection": {"webparts": [{"@odata.type": "#microsoft.graph.textWebPart", "innerHtml": "<ul><li>One</li><li>Two</li></ul>"}]}}}`)

	f.on("GET /teams/"+testTeam, 200, `{"id": "`+testTeam+`", "displayName": "Data Platform", "description": "Pipelines and models",
		"visibility": "private", "isArchived": false, "webUrl": "https://teams.microsoft.com/l/team/x", "summary": {"membersCount": 7}}`)
	f.on("GET /teams/"+testTeam+"/channels", 200, `{"value": [
		{"id": "`+testChannel+`", "displayName": "General", "description": "Everything", "membershipType": "standard",
		 "createdDateTime": "2025-05-01T09:00:00Z", "webUrl": "https://teams.microsoft.com/l/channel/general"},
		{"id": "19:ffeeddccbbaa@thread.tacv2", "displayName": "Incidents", "membershipType": "private",
		 "createdDateTime": "2025-06-01T09:00:00Z", "webUrl": "https://teams.microsoft.com/l/channel/incidents"}]}`)
	f.on("GET /groups/"+testTeam+"/owners", 200, `{"value": [{"@odata.type": "#microsoft.graph.user", "id": "u3", "displayName": "Chen Wu"}]}`)
	f.on("GET /groups/"+testTeam+"/sites/root", 200, `{"id": "`+testTeamSit+`", "name": "DataPlatform", "displayName": "Data Platform",
		"webUrl": "https://contoso.sharepoint.com/sites/DataPlatform", "siteCollection": {"hostname": "contoso.sharepoint.com"}}`)
	f.on("GET /sites/"+testTeamSit+"/drives", 200, `{"value": [{"id": "`+testTDrive+`", "name": "Documents", "driveType": "documentLibrary",
		"webUrl": "https://contoso.sharepoint.com/sites/DataPlatform/Shared%20Documents", "owner": {"group": {"id": "`+testTeam+`"}}}]}`)
	f.on("GET /drives/"+testTDrive+"/items/root/children?$top=200", 200, `{"value": []}`)
	f.on("GET /sites/"+testTeamSit+"/lists", 200, `{"value": []}`)
	f.on("GET /sites/"+testTeamSit+"/pages/microsoft.graph.sitePage", 200, `{"value": []}`)
}

func tenantConfig(extra map[string]any) pluginsdk.RawConfig {
	c := secretConfig(map[string]any{"sites": []any{"https://contoso.sharepoint.com/sites/Finance"}, "teams": []any{testTeam}, "tags": []any{"m365"}})
	for k, v := range extra {
		c[k] = v
	}
	return c
}
