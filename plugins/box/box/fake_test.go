package box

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

// The fake answers the Box Platform API routes the plugin calls, in the shapes Box's OpenAPI description (github.com/box/box-openapi) documents. Its answers carry what the plugin must never catalogue: owners' logins, shared link URLs, collaborating people and comment counts.

const (
	testClientID   = "ly1nj6n11vionaie65emwzk575hnnmrk"
	testSecret     = "s3cr3t-value"
	testEnterprise = "1234567"
	testToken      = "box-access-token"
	testDevToken   = "box-developer-token"

	trapEmail    = "ana.lopez@example.com"
	trapLink     = "https://app.box.com/s/trapsharedlink0001"
	trapPerson   = "Dana Private"
	trapPersonID = "dana.private@example.com"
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
	// handle, when set, answers before the routes; it returns false to fall through.
	handle func(w http.ResponseWriter, r *http.Request, body string) bool
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]route{}, bodies: map[string]string{}, headers: map[string]http.Header{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{apiBase: f.srv.URL, watchInterval: 5 * time.Millisecond}
}

// on answers a request, written as "GET /2.0/folders/1?fields=..." with the query as the plugin sends it.
func (f *fake) on(req string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[req] = route{status: status, body: strings.ReplaceAll(body, "{{base}}", f.srv.URL)}
}

func ccgConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"client_id": testClientID, "client_secret": testSecret, "enterprise_id": testEnterprise}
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
	if r.URL.Path == "/oauth2/token" {
		f.tokens++
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("client_id") != testClientID ||
			r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("box_subject_type") != "enterprise" || r.PostForm.Get("box_subject_id") != testEnterprise {
			writeJSON(w, 400, `{"error":"invalid_client","error_description":"The client credentials are invalid: `+r.PostForm.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"access_token":"`+testToken+`","expires_in":3600,"token_type":"bearer","restricted_to":[]}`)
		return
	}
	key := r.Method + " " + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	f.requests = append(f.requests, key)
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	raw, _ := io.ReadAll(r.Body)
	f.bodies[key] = string(raw)
	f.headers[key] = r.Header.Clone()
	if a := r.Header.Get("Authorization"); a != "Bearer "+testToken && a != "Bearer "+testDevToken {
		writeJSON(w, 401, `{"type":"error","status":401,"code":"unauthorized","message":"Unauthorized"}`)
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
	writeJSON(w, 404, `{"type":"error","status":404,"code":"not_found","message":"Not Found"}`)
}

func (f *fake) saw(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

// escapedFields is itemFields as it appears in a request's query.
var escapedFields = itemFields

func itemsPath(folder string) string {
	return "GET /2.0/folders/" + folder + "/items?usemarker=true&limit=1000&fields=" + escapedFields
}

// enterprise loads a small enterprise: a contract template, two classification labels, and the Finance folder holding the Contracts folder and two files, with a classified, annotated contract inside Contracts.
func (f *fake) enterprise() {
	f.on("GET /2.0/metadata_templates/enterprise?limit=1000", 200, `{"limit":1000,"next_marker":"m2","entries":[
		{"id":"58063d82-4128-7b43-bba9-92f706befcdf","type":"metadata_template","scope":"enterprise_1234567","templateKey":"contractInfo","displayName":"Contract Info","hidden":false,"copyInstanceOnItemCopy":true,
		 "fields":[
			{"id":"f1","type":"enum","key":"status","displayName":"Status","description":"Where the contract stands","options":[{"id":"o1","key":"Draft"},{"id":"o2","key":"Signed"}]},
			{"id":"f2","type":"float","key":"amount","displayName":"Amount"},
			{"id":"f3","type":"date","key":"signedOn","displayName":"Signed on"},
			{"id":"f4","type":"multiSelect","key":"regions","displayName":"Regions","options":[{"id":"o3","key":"EMEA"},{"id":"o4","key":"APAC"}]},
			{"id":"f5","type":"string","key":"internalRef","displayName":"internalRef","hidden":true}]},
		{"id":"8120731a-41e4-11ea-b77f-2e728ce88125","type":"metadata_template","scope":"enterprise_1234567","templateKey":"securityClassification-6VMVochwUWo","displayName":"Classification","fields":[]}]}`)
	f.on("GET /2.0/metadata_templates/enterprise?limit=1000&marker=m2", 200, `{"limit":1000,"next_marker":"","entries":[
		{"id":"7c3e1f4a-0000-4000-8000-000000000002","type":"metadata_template","scope":"enterprise_1234567","templateKey":"retention","displayName":"Retention","hidden":true,"fields":[]}]}`)
	f.on("GET /2.0/metadata_templates/enterprise/securityClassification-6VMVochwUWo/schema", 200, `{
		"id":"8120731a-41e4-11ea-b77f-2e728ce88125","type":"metadata_template","scope":"enterprise_1234567","templateKey":"securityClassification-6VMVochwUWo","displayName":"Classification",
		"fields":[{"id":"822227e0-47a5-921b-88a8-494760b2e6d2","type":"enum","key":"Box__Security__Classification__Key","displayName":"Classification","options":[
			{"id":"46aea176-3483-4431-856c-6b5b13d1cc50","key":"Public","staticConfig":{"classification":{"classificationDefinition":"Anyone may see it","colorID":4}}},
			{"id":"5f3e9a4b-1111-4222-8333-444455556666","key":"Confidential","staticConfig":{"classification":{"classificationDefinition":"Finance and legal only","colorID":1}}}]}]}`)
	f.on("GET /2.0/metadata_templates/enterprise/contractInfo/schema", 200, `{"id":"58063d82-4128-7b43-bba9-92f706befcdf","type":"metadata_template","scope":"enterprise_1234567","templateKey":"contractInfo","displayName":"Contract Info",
		"fields":[
			{"id":"f1","type":"enum","key":"status","displayName":"Status","options":[{"id":"o1","key":"Draft"},{"id":"o2","key":"Signed"}]},
			{"id":"f2","type":"float","key":"amount","displayName":"Amount"},
			{"id":"f3","type":"date","key":"signedOn","displayName":"Signed on"},
			{"id":"f4","type":"multiSelect","key":"regions","displayName":"Regions","options":[{"id":"o3","key":"EMEA"},{"id":"o4","key":"APAC"}]},
			{"id":"f6","type":"taxonomy","key":"office","displayName":"Office"}]}`)

	f.on("GET /2.0/folders/100?fields="+escapedFields, 200, `{"type":"folder","id":"100","etag":"3","name":"Finance","description":"Finance team files",
		"path_collection":{"total_count":1,"entries":[{"type":"folder","id":"0","name":"All Files"}]},
		"owned_by":{"type":"user","id":"11","name":"Ana Lopez","login":"`+trapEmail+`"},
		"shared_link":{"url":"`+trapLink+`","access":"company","effective_access":"company","download_count":3},
		"classification":{"name":"Public","definition":"Anyone may see it","color":"#00FF00"},"item_status":"active"}`)
	f.on(itemsPath("100"), 200, `{"limit":1000,"next_marker":"p2","entries":[
		{"type":"folder","id":"200","etag":"1","name":"Contracts","owned_by":{"type":"user","id":"11","name":"Ana Lopez","login":"`+trapEmail+`"},"item_status":"active","size":5000},
		{"type":"file","id":"300","etag":"2","name":"policy.docx","extension":"docx","description":"Expense policy","owned_by":{"type":"user","id":"11","name":"Ana Lopez","login":"`+trapEmail+`"},
		 "shared_link":{"url":"`+trapLink+`","access":"open"},"item_status":"active","size":1234,"comment_count":4}]}`)
	f.on(itemsPath("100")+"&marker=p2", 200, `{"limit":1000,"entries":[
		{"type":"file","id":"301","etag":"1","name":"ledger.csv","extension":"csv","owned_by":{"type":"user","id":"12","name":"Ben Ode","login":"ben@example.com"},"item_status":"active"},
		{"type":"web_link","id":"302","name":"Wiki","url":"https://wiki.example.com"},
		{"type":"file","id":"303","name":"old.txt","extension":"txt","item_status":"trashed"}]}`)
	f.on(itemsPath("200"), 200, `{"limit":1000,"entries":[
		{"type":"file","id":"400","etag":"5","name":"acme-msa.pdf","extension":"pdf","owned_by":{"type":"user","id":"11","name":"Ana Lopez","login":"`+trapEmail+`"},
		 "classification":{"name":"Confidential","definition":"Finance and legal only"},"item_status":"active","comment_count":2}]}`)

	f.on("GET /2.0/folders/100/metadata", 200, `{"entries":[],"limit":100}`)
	f.on("GET /2.0/folders/200/metadata", 200, `{"entries":[{"$parent":"folder_200","$template":"contractInfo","$scope":"enterprise_1234567","$version":1,"$id":"i1","status":"Draft"}],"limit":100}`)
	f.on("GET /2.0/files/300/metadata", 200, `{"entries":[],"limit":100}`)
	f.on("GET /2.0/files/301/metadata", 200, `{"entries":[],"limit":100}`)
	f.on("GET /2.0/files/400/metadata", 200, `{"entries":[
		{"$parent":"file_400","$template":"contractInfo","$scope":"enterprise_1234567","$version":3,"$id":"i2","$canEdit":true,"status":"Signed","amount":1200,"signedOn":"2026-03-01T00:00:00.000Z","regions":["EMEA"]},
		{"$parent":"file_400","$template":"securityClassification-6VMVochwUWo","$scope":"enterprise_1234567","$version":0,"Box__Security__Classification__Key":"Confidential"},
		{"$parent":"file_400","$template":"properties","$scope":"global","$version":0,"reviewer":"`+trapPersonID+`"}],"limit":100}`)

	f.on("GET /2.0/folders/100/collaborations?fields=accessible_by,status", 200, `{"entries":[
		{"type":"collaboration","id":"c1","role":"editor","status":"accepted","accessible_by":{"type":"user","id":"13","name":"`+trapPerson+`","login":"`+trapPersonID+`"}},
		{"type":"collaboration","id":"c2","role":"viewer","status":"accepted","accessible_by":{"type":"group","id":"g1","name":"Finance Team","group_type":"managed_group"}},
		{"type":"collaboration","id":"c3","role":"viewer","status":"pending","accessible_by":{"type":"group","id":"g2","name":"Invited Group"}}]}`)
	f.on("GET /2.0/folders/200/collaborations?fields=accessible_by,status", 200, `{"entries":[]}`)

	f.on("GET /2.0/files/300?fields=representations", 200, `{"type":"file","id":"300","etag":"2","representations":{"entries":[
		{"representation":"extracted_text","properties":{},"status":{"state":"success"},"info":{"url":"{{base}}/2.0/internal_files/300/versions/9/representations/extracted_text"},
		 "content":{"url_template":"{{base}}/content/300/extracted_text/{+asset_path}"}}]}}`)
	f.on("GET /content/300/extracted_text/", 200, "raw:Expense policy\n\n\n  Claims over 500 need approval.\u0007")
	f.on("GET /2.0/files/400?fields=representations", 200, `{"type":"file","id":"400","etag":"5","representations":{"entries":[
		{"representation":"extracted_text","status":{"state":"pending"},"content":{"url_template":"{{base}}/content/400/{+asset_path}"}}]}}`)
}

func enterpriseConfig(extra map[string]any) pluginsdk.RawConfig {
	c := ccgConfig(map[string]any{"folders": []any{"100"}, "tags": []any{"box"}})
	for k, v := range extra {
		c[k] = v
	}
	return c
}
