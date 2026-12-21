package dropbox

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the Dropbox API v2 routes the plugin calls, in the shapes Dropbox's API spec (github.com/dropbox/dropbox-api-spec, files.stone, sharing.stone, users.stone and common.stone) documents. Its answers carry what the plugin must never catalogue: member email addresses and account IDs, invitees, the account that last changed a file and the account's own email.

const (
	testToken   = "dropbox-access-token"
	testRefresh = "dropbox-refresh-token"
	testAppKey  = "app-key-1"
	testSecret  = "app-secret-value"

	trapEmail     = "ana.lopez@example.com"
	trapAccountID = "dbid:AAH4f99T0taONIb-OurWxbNQ6ywGRopQngc"
	trapInvitee   = "invitee.private@example.com"
	trapModifier  = "dbid:AAEufNrMPSPe0dMQijRP0N_aZtBJRm26W4Q"
	trapTeamLink  = "https://www.dropbox.com/scl/fi/teamonly0001/notes.txt"
	publicLink    = "https://www.dropbox.com/scl/fi/public0001/guide.md?dl=0"
	rootNamespace = "3000"
)

type reply struct {
	status  int
	body    string
	headers map[string]string
}

type call struct {
	route   string
	body    string
	headers http.Header
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	routes map[string]reply
	calls  []call
	tokens int
	// handle, when set, answers before the routes; it returns false to fall through.
	handle func(w http.ResponseWriter, route, body string, h http.Header) bool
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]reply{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{apiBase: f.srv.URL, contentBase: f.srv.URL + "/content", watchInterval: 5 * time.Millisecond}
}

// on answers a route, keyed by its path and, for a JSON route, its argument in compact form, such as `files/get_metadata {"path":"/Policies"}`. A content route is keyed by its Dropbox-API-Arg.
func (f *fake) on(key string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	route, arg, _ := strings.Cut(key, " ")
	f.routes[route+" "+compact(arg)] = reply{status: status, body: body}
}

func compact(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/oauth2/token" {
		f.tokens++
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != testRefresh || r.PostForm.Get("client_id") != testAppKey || r.PostForm.Get("client_secret") != testSecret {
			writeJSON(w, 400, `{"error":"invalid_grant","error_description":"refresh token is malformed: `+r.PostForm.Get("refresh_token")+`"}`)
			return
		}
		writeJSON(w, 200, `{"access_token":"`+testToken+`","expires_in":14400,"token_type":"bearer"}`)
		return
	}
	route := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/content"), "/2/")
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	if strings.HasPrefix(r.URL.Path, "/content/") {
		body = r.Header.Get("Dropbox-API-Arg")
	}
	f.calls = append(f.calls, call{route: route, body: body, headers: r.Header.Clone()})
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 401, `{"error_summary":"invalid_access_token/","error":{".tag":"invalid_access_token"}}`)
		return
	}
	if f.handle != nil && f.handle(w, route, body, r.Header) {
		return
	}
	if rp, ok := f.routes[route+" "+compact(body)]; ok {
		for k, v := range rp.headers {
			w.Header().Set(k, v)
		}
		if strings.HasPrefix(r.URL.Path, "/content/") {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(rp.status)
			_, _ = io.WriteString(w, rp.body) //nolint:gosec // G705: a test fake writing its own fixtures
			return
		}
		writeJSON(w, rp.status, rp.body)
		return
	}
	writeJSON(w, 409, `{"error_summary":"path/not_found/...","error":{".tag":"path","path":{".tag":"not_found"}}}`)
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body) //nolint:gosec // G705: a test fake writing its own fixtures
}

func (f *fake) callsTo(route string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.route == route {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) routesCalled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.route)
	}
	return out
}

func tokenConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func refreshConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"refresh_token": testRefresh, "app_key": testAppKey, "app_secret": testSecret}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

const listArg = `,"recursive":true,"include_deleted":false,"include_mounted_folders":true,"include_non_downloadable_files":true,"limit":2000}`

// account loads a team account with a team space: the Policies folder holding guide.md, notes.txt, a CSV and the shared Legal folder with a Paper document, a PDF and an Archive folder; and the Handbook team folder with welcome.md.
func (f *fake) account() {
	f.on(`users/get_current_account null`, 200, `{"account_id":"`+trapAccountID+`","name":{"display_name":"Ana Lopez"},"email":"`+trapEmail+`","email_verified":true,"disabled":false,"locale":"en","referral_link":"https://db.tt/trap","is_paired":false,"account_type":{".tag":"business"},
		"root_info":{".tag":"team","root_namespace_id":"`+rootNamespace+`","home_namespace_id":"3001","home_path":"/Ana Lopez"}}`)
	f.on(`sharing/list_folders {"limit":1000}`, 200, `{"entries":[
		{"access_type":{".tag":"owner"},"is_inside_team_folder":false,"is_team_folder":false,"owner_display_names":["Ana Lopez"],"owner_team":{"id":"dbtid:trapteam","name":"Acme"},
		 "path_lower":"/policies/legal","path_display":"/Policies/Legal","name":"Legal","policy":{"acl_update_policy":{".tag":"owner"},"shared_link_policy":{".tag":"anyone"}},
		 "preview_url":"https://www.dropbox.com/scl/fo/trappreview","shared_folder_id":"84528192421","time_invited":"2026-01-20T00:00:00Z","access_inheritance":{".tag":"inherit"},"folder_id":"id:legal0000000000000001"}],
		"cursor":"sf2"}`)
	f.on(`sharing/list_folders/continue {"cursor":"sf2"}`, 200, `{"entries":[
		{"access_type":{".tag":"editor"},"is_inside_team_folder":false,"is_team_folder":true,"owner_display_names":["Ben Ode","Ana Lopez"],
		 "path_lower":"/handbook","path_display":"/Handbook","name":"Handbook","policy":{},"preview_url":"https://www.dropbox.com/scl/fo/trap2","shared_folder_id":"84528192500","time_invited":"2026-02-01T00:00:00Z","folder_id":"id:hb00000000000000000001"},
		{"access_type":{".tag":"viewer"},"is_inside_team_folder":false,"is_team_folder":false,"owner_display_names":["Cara Unmounted"],"name":"Unmounted","policy":{},"preview_url":"https://www.dropbox.com/scl/fo/trap3","shared_folder_id":"84528192600","time_invited":"2026-02-01T00:00:00Z"}]}`)
	f.on(`sharing/list_shared_links {}`, 200, `{"links":[
		{".tag":"file","url":"`+publicLink+`","id":"id:guide00000000000000001","name":"guide.md","path_lower":"/policies/guide.md","link_permissions":{"resolved_visibility":{".tag":"public"},"can_revoke":true,"visibility_policies":[]},
		 "team_member_info":{"team_info":{"id":"dbtid:trap","name":"Acme"},"display_name":"Ana Lopez","member_id":"dbmid:trapmember"}}],"has_more":true,"cursor":"sl2"}`)
	f.on(`sharing/list_shared_links {"cursor":"sl2"}`, 200, `{"links":[
		{".tag":"file","url":"`+trapTeamLink+`","id":"id:notes00000000000000001","name":"notes.txt","path_lower":"/policies/notes.txt","link_permissions":{"resolved_visibility":{".tag":"team_only"},"can_revoke":true,"visibility_policies":[]}},
		{".tag":"folder","url":"https://www.dropbox.com/scl/fo/trapfolderlink","id":"id:pol000000000000000001","name":"Policies","path_lower":"/policies","link_permissions":{"resolved_visibility":{".tag":"public"},"can_revoke":true,"visibility_policies":[]}}],"has_more":false}`)

	f.on(`files/get_metadata {"path":"/Policies"}`, 200, `{".tag":"folder","name":"Policies","path_lower":"/policies","path_display":"/Policies","id":"id:pol000000000000000001"}`)
	f.on(`files/list_folder {"path":"/Policies"`+listArg, 200, `{"entries":[
		{".tag":"folder","name":"Policies","path_lower":"/policies","path_display":"/Policies","id":"id:pol000000000000000001"},
		{".tag":"file","name":"guide.md","path_lower":"/policies/guide.md","path_display":"/Policies/guide.md","id":"id:guide00000000000000001","client_modified":"2026-03-01T09:00:00Z","server_modified":"2026-03-01T09:00:05Z","rev":"a1c10ce0dd78","size":64,"is_downloadable":true,"content_hash":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{".tag":"folder","name":"Legal","path_lower":"/policies/legal","path_display":"/Policies/Legal","id":"id:legal0000000000000001","sharing_info":{"read_only":false,"shared_folder_id":"84528192421","traverse_only":false,"no_access":false}},
		{".tag":"file","name":"notes.txt","path_lower":"/policies/notes.txt","path_display":"/Policies/notes.txt","id":"id:notes00000000000000001","client_modified":"2026-03-02T09:00:00Z","server_modified":"2026-03-02T09:00:00Z","rev":"a1c10ce0dd79","size":20,"is_downloadable":true,"content_hash":"aa"},
		{".tag":"file","name":"ledger.csv","path_lower":"/policies/ledger.csv","path_display":"/Policies/ledger.csv","id":"id:ledger0000000000000001","client_modified":"2026-03-02T09:00:00Z","server_modified":"2026-03-02T09:00:00Z","rev":"a1c10ce0dd7a","size":2000,"is_downloadable":true}],
		"cursor":"lf2","has_more":true}`)
	f.on(`files/list_folder/continue {"cursor":"lf2"}`, 200, `{"entries":[
		{".tag":"file","name":"Terms.paper","path_lower":"/policies/legal/terms.paper","path_display":"/Policies/Legal/Terms.paper","id":"id:terms00000000000000001","client_modified":"2026-03-03T09:00:00Z","server_modified":"2026-03-03T09:00:00Z","rev":"015f","size":900,"is_downloadable":false,
		 "export_info":{"export_as":"html","export_options":["html","markdown","plain_text"]},"sharing_info":{"read_only":false,"parent_shared_folder_id":"84528192421","modified_by":"`+trapModifier+`"},"content_hash":"bb"},
		{".tag":"file","name":"contract.pdf","path_lower":"/policies/legal/contract.pdf","path_display":"/Policies/Legal/contract.pdf","id":"id:contract0000000000001","client_modified":"2026-03-04T09:00:00Z","server_modified":"2026-03-04T09:00:00Z","rev":"0160","size":40960,"is_downloadable":true,
		 "sharing_info":{"read_only":false,"parent_shared_folder_id":"84528192421","modified_by":"`+trapModifier+`"},"content_hash":"cc"},
		{".tag":"deleted","name":"gone.md","path_lower":"/policies/gone.md","path_display":"/Policies/gone.md"},
		{".tag":"folder","name":"Archive","path_lower":"/policies/legal/archive","path_display":"/Policies/Legal/Archive","id":"id:archive00000000000001","sharing_info":{"read_only":false,"parent_shared_folder_id":"84528192421","traverse_only":false,"no_access":false}},
		{".tag":"file","name":"old.docx","path_lower":"/policies/legal/archive/old.docx","path_display":"/Policies/Legal/Archive/old.docx","id":"id:old0000000000000000001","client_modified":"2026-01-04T09:00:00Z","server_modified":"2026-01-04T09:00:00Z","rev":"0161","size":1024,"is_downloadable":true,"content_hash":"dd"}],
		"cursor":"lf3","has_more":false}`)

	f.on(`files/get_metadata {"path":"/policies/legal"}`, 200, `{".tag":"folder","name":"Legal","path_lower":"/policies/legal","path_display":"/Policies/Legal","id":"id:legal0000000000000001","sharing_info":{"read_only":false,"shared_folder_id":"84528192421","traverse_only":false,"no_access":false}}`)
	f.on(`files/get_metadata {"path":"/handbook"}`, 200, `{".tag":"folder","name":"Handbook","path_lower":"/handbook","path_display":"/Handbook","id":"id:hb00000000000000000001","sharing_info":{"read_only":false,"shared_folder_id":"84528192500","traverse_only":false,"no_access":false}}`)
	f.on(`files/list_folder {"path":"/handbook"`+listArg, 200, `{"entries":[
		{".tag":"file","name":"welcome.md","path_lower":"/handbook/welcome.md","path_display":"/Handbook/welcome.md","id":"id:welcome000000000000001","client_modified":"2026-03-05T09:00:00Z","server_modified":"2026-03-05T09:00:00Z","rev":"0170","size":30,"is_downloadable":true,"sharing_info":{"read_only":false,"parent_shared_folder_id":"84528192500","modified_by":"`+trapModifier+`"},"content_hash":"ee"}],
		"cursor":"hb2","has_more":false}`)

	f.on(`files/download {"path":"id:guide00000000000000001"}`, 200, "# Expense guide\r\n\r\n  Claims over 500 need approval from a manager.\u0007\n")
	f.on(`files/download {"path":"id:notes00000000000000001"}`, 200, "Office notes\n")
	f.on(`files/download {"path":"id:welcome000000000000001"}`, 200, "Welcome to Acme\n")
	f.on(`files/export {"path":"id:terms00000000000000001","export_format":"markdown"}`, 200, "# Terms\n\n- Payment within 30 days\n")

	f.on(`sharing/list_folder_members {"shared_folder_id":"84528192421","limit":1000}`, 200, `{"users":[
		{"access_type":{".tag":"owner"},"user":{"account_id":"`+trapAccountID+`","email":"`+trapEmail+`","display_name":"Ana Lopez","same_team":true,"team_member_id":"dbmid:trapmember"},"permissions":[],"is_inherited":false}],
		"groups":[{"access_type":{".tag":"editor"},"group":{"group_name":"Legal Team","group_id":"g:trapgroup","group_management_type":{".tag":"company_managed"},"group_type":{".tag":"team"},"is_member":true,"is_owner":false,"same_team":true,"member_count":4},"permissions":[],"is_inherited":false}],
		"invitees":[{"access_type":{".tag":"viewer"},"invitee":{".tag":"email","email":"`+trapInvitee+`"},"permissions":[],"is_inherited":false}],"cursor":"m2"}`)
	f.on(`sharing/list_folder_members/continue {"cursor":"m2"}`, 200, `{"users":[
		{"access_type":{".tag":"viewer"},"user":{"account_id":"dbid:AAAother","email":"ben.ode@example.com","display_name":"Ben Ode","same_team":true},"permissions":[],"is_inherited":false}],"groups":[],"invitees":[]}`)
	f.on(`sharing/list_folder_members {"shared_folder_id":"84528192500","limit":1000}`, 200, `{"users":[],"groups":[{"access_type":{".tag":"viewer"},"group":{"group_name":"Everyone at Acme","group_id":"g:all","group_management_type":{".tag":"company_managed"},"group_type":{".tag":"team"},"is_member":true,"is_owner":false,"same_team":true}}],"invitees":[]}`)
}

func runDiscover(t *testing.T, f *fake, config pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	return f.source().Discover(context.Background(), config)
}
