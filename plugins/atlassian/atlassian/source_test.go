package atlassian

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testEmail    = "catalog@example.com"
	testAPIToken = "atl-api-token-never-logged"
	testOAuth    = "atl-oauth-token"
	testCloudID  = "cloud-1"
)

// fakeAtlassian serves a site's Jira and Confluence APIs both directly,
// for an email and API token, and under the gateway's /ex/<product>/<cloud
// id> prefix, for an OAuth token.
type fakeAtlassian struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	requests []string
	// sites is what accessible-resources lists, beyond this site.
	extraSites []map[string]any
	noUsers    bool
	limited    int
	// answers holds what is answered on the paths that tell who may see a space or project, which are not found otherwise: a status, or a body.
	answers map[string]any
	// states holds the restriction states other than OPEN, by kind and id, such as pages/p-run.
	states map[string]string
}

func newFake(t *testing.T) *fakeAtlassian {
	f := &fakeAtlassian{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func adf(text string) map[string]any {
	return map[string]any{"type": "doc", "version": 1, "content": []any{
		map[string]any{"type": "heading", "attrs": map[string]any{"level": 2}, "content": []any{map[string]any{"type": "text", "text": "Context"}}},
		map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "text", "text": text + " "},
			map[string]any{"type": "text", "text": "docs", "marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": "https://example.com"}}}},
		}},
		map[string]any{"type": "bulletList", "content": []any{
			map[string]any{"type": "listItem", "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "one", "marks": []any{map[string]any{"type": "strong"}}}}}}},
		}},
	}}
}

func (f *fakeAtlassian) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	limited := f.limited > 0
	if limited {
		f.limited--
	}
	f.mu.Unlock()

	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	path := r.URL.Path
	auth := r.Header.Get("Authorization")
	gateway := strings.HasPrefix(path, "/ex/") || strings.HasPrefix(path, "/oauth/")
	if gateway && auth != "Bearer "+testOAuth || !gateway && auth != basicAuth(testEmail, testAPIToken) {
		w.WriteHeader(http.StatusUnauthorized)
		write(map[string]any{"errorMessages": []string{"Client must be authenticated to access this resource."}, "errors": map[string]any{}})
		return
	}
	if limited {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	path = strings.TrimPrefix(path, "/ex/jira/"+testCloudID)
	path = strings.TrimPrefix(path, "/ex/confluence/"+testCloudID)
	q := r.URL.Query()

	if content, ok := strings.CutSuffix(path, "/restriction-state"); ok {
		state := f.states[strings.TrimPrefix(content, "/wiki/api/v2/")]
		if state == "" {
			state = "OPEN"
		}
		write(map[string]any{"state": state})
		return
	}

	key := path
	if id := q.Get("id"); id != "" {
		key += "?" + id
	}
	if a, ok := f.answers[key]; ok {
		if status, ok := a.(int); ok {
			w.WriteHeader(status)
			a = map[string]any{}
		}
		write(a)
		return
	}

	switch path {
	case "/wiki/api/v2/folders/f-1":
		write(map[string]any{"id": "f-1", "type": "folder", "title": "Drafts", "parentId": "p-home", "parentType": "page"})
	case "/oauth/token/accessible-resources":
		write(append([]map[string]any{{"id": testCloudID, "name": "acme", "url": f.srv.URL, "scopes": []string{"read:jira-work"}}}, f.extraSites...))
	case "/rest/api/3/project/search":
		assert.Equal(f.t, "description,lead,url", q.Get("expand"))
		if q.Get("startAt") == "0" {
			write(map[string]any{"isLast": false, "values": []any{map[string]any{
				"id": "10000", "key": "ENG", "name": "Engineering", "description": "Builds things", "projectTypeKey": "software", "style": "next-gen",
				"lead": map[string]any{"accountId": "a-1", "displayName": "Alice Smith"}, "projectCategory": map[string]any{"name": "Core"},
			}}})
			return
		}
		write(map[string]any{"isLast": true, "values": []any{map[string]any{"id": "10001", "key": "OPS", "name": "Operations"}}})
	case "/rest/api/3/search/jql":
		jql := q.Get("jql")
		require.Contains(f.t, jql, `project = "`)
		if !strings.Contains(jql, `"ENG"`) {
			write(map[string]any{"issues": []any{}, "isLast": true})
			return
		}
		issue := func(key, summary, cat string) map[string]any {
			return map[string]any{"id": key, "key": key, "fields": map[string]any{
				"summary": summary, "description": adf("Details of " + key),
				"status":    map[string]any{"name": "In Progress", "statusCategory": map[string]any{"key": cat}},
				"issuetype": map[string]any{"name": "Bug"}, "priority": map[string]any{"name": "High"},
				"assignee": map[string]any{"displayName": "Bob Jones"}, "reporter": map[string]any{"displayName": "Alice Smith"},
				"labels": []string{"ops"}, "created": "2026-11-01T10:00:00.000+0000", "updated": "2026-11-20T10:00:00.000+0000",
				"parent": map[string]any{"key": "ENG-1"},
			}}
		}
		if q.Get("nextPageToken") == "" {
			write(map[string]any{"issues": []any{issue("ENG-2", "Flaky deploys", "indeterminate")}, "nextPageToken": "tok-2"})
			return
		}
		write(map[string]any{"issues": []any{issue("ENG-3", "Slow builds", "new")}, "isLast": true})
	case "/wiki/api/v2/spaces":
		assert.Equal(f.t, "current", q.Get("status"))
		write(map[string]any{"results": []any{
			map[string]any{"id": "s1", "key": "ENG", "name": "Engineering", "type": "global", "spaceOwnerId": "a-1", "homepageId": "p-home",
				"description": map[string]any{"plain": map[string]any{"value": "Team space", "representation": "plain"}},
				"_links":      map[string]any{"webui": "/spaces/ENG"}},
			map[string]any{"id": "s2", "key": "~alice", "name": "Alice", "type": "personal", "authorId": "a-1"},
		}, "_links": map[string]any{}})
	case "/wiki/api/v2/spaces/s1/pages":
		page := func(id, title, parentID, parentType string) map[string]any {
			p := map[string]any{"id": id, "title": title, "status": "current", "spaceId": "s1", "ownerId": "a-2",
				"createdAt": "2026-10-01T10:00:00.000Z", "version": map[string]any{"number": 3, "createdAt": "2026-11-01T10:00:00.000Z"},
				"_links": map[string]any{"webui": "/spaces/ENG/pages/" + id}}
			if parentID != "" {
				p["parentId"], p["parentType"] = parentID, parentType
			}
			if q.Get("body-format") == "atlas_doc_format" {
				raw, _ := json.Marshal(adf("Body of " + id))
				p["body"] = map[string]any{"atlas_doc_format": map[string]any{"representation": "atlas_doc_format", "value": string(raw)}}
			}
			return p
		}
		if q.Get("cursor") == "" {
			write(map[string]any{"results": []any{page("p-home", "Engineering home", "", ""), page("p-run", "Runbook", "p-home", "page")},
				"_links": map[string]any{"next": "/wiki/api/v2/spaces/s1/pages?cursor=c2&limit=50", "base": f.srv.URL + "/wiki"}})
			return
		}
		write(map[string]any{"results": []any{page("p-folder", "In a folder", "f-1", "folder")}, "_links": map[string]any{}})
	case "/wiki/api/v2/users-bulk":
		if f.noUsers {
			w.WriteHeader(http.StatusForbidden)
			write(map[string]any{"errors": []any{map[string]any{"status": 403, "title": "Forbidden"}}})
			return
		}
		var body struct {
			AccountIDs []string `json:"accountIds"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		names := map[string]string{"a-1": "Alice Smith", "a-2": "Carol King"}
		var results []any
		for _, id := range body.AccountIDs {
			results = append(results, map[string]any{"accountId": id, "displayName": names[id]})
		}
		write(map[string]any{"results": results})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeAtlassian) discover(t *testing.T, raw pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{gatewayURL: f.srv.URL}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	return result
}

func (f *fakeAtlassian) tokenConfig(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"site_url": f.srv.URL, "email": testEmail, "token": testAPIToken}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -> "+e.Target)
	}
	return out
}

func docs(result *pluginsdk.DiscoveryResult) map[string]string {
	out := map[string]string{}
	for _, d := range result.Documentation {
		out[d.MRN] = d.Content
	}
	return out
}

func TestDiscoverWithAPIToken(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, f.tokenConfig(map[string]any{"tags": []string{"atlassian"}}))

	var names []string
	for _, a := range result.Assets {
		names = append(names, a.Type+":"+*a.Name)
	}
	assert.ElementsMatch(t, []string{
		"Project:Engineering", "Project:Operations", "Issue:ENG-2", "Issue:ENG-3",
		"Space:Engineering", "Page:Engineering home", "Page:Runbook", "Page:In a folder",
	}, names, "personal spaces are left out by default")

	assets := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		assets[a.Type+":"+*a.Name] = a
	}
	eng := assets["Project:Engineering"]
	assert.Equal(t, []string{"Jira"}, eng.Providers)
	assert.Equal(t, "Alice Smith", eng.Metadata["owner"])
	assert.Equal(t, "Core", eng.Metadata["category"])
	assert.Equal(t, f.srv.URL+"/browse/ENG", eng.ExternalLinks[0].URL)

	issue := assets["Issue:ENG-2"]
	assert.Equal(t, "Flaky deploys", *issue.Description)
	assert.Equal(t, "Bob Jones", issue.Metadata["owner"])
	assert.Equal(t, "ENG-1", issue.Metadata["parent"])
	assert.Equal(t, []string{"atlassian", "ops"}, issue.Tags)

	space := assets["Space:Engineering"]
	assert.Equal(t, []string{"Confluence"}, space.Providers)
	assert.Equal(t, "Team space", *space.Description)
	assert.Equal(t, "Alice Smith", space.Metadata["owner"])
	assert.Equal(t, f.srv.URL+"/wiki/spaces/ENG", space.ExternalLinks[0].URL)

	run := assets["Page:Runbook"]
	assert.Equal(t, "Carol King", run.Metadata["owner"])
	assert.Equal(t, f.srv.URL+"/wiki/spaces/ENG/pages/p-run", run.Metadata["url"])

	mrn := func(key string) string { return *assets[key].MRN }
	assert.ElementsMatch(t, []string{
		mrn("Project:Engineering") + " -> " + mrn("Issue:ENG-2"),
		mrn("Project:Engineering") + " -> " + mrn("Issue:ENG-3"),
		mrn("Space:Engineering") + " -> " + mrn("Page:Engineering home"),
		mrn("Page:Engineering home") + " -> " + mrn("Page:Runbook"),
		mrn("Space:Engineering") + " -> " + mrn("Page:In a folder"),
	}, edges(result))

	d := docs(result)
	assert.Equal(t, "## Context\n\nDetails of ENG-2 [docs](https://example.com)\n\n- **one**\n", d[mrn("Issue:ENG-2")])
	assert.Contains(t, d[mrn("Page:Runbook")], "Body of p-run")

	for _, r := range f.requests {
		assert.NotContains(t, r, "/ex/", "an email and API token call the site itself")
	}
}

func TestDiscoverConnected(t *testing.T) {
	f := newFake(t)
	f.limited = 1
	result := f.discover(t, pluginsdk.RawConfig{
		"connection": "conn_123", "token": testOAuth, "include_jira": false, "include_content": false,
	})
	assert.Len(t, result.Assets, 4, "one space and three pages")
	assert.Empty(t, result.Documentation)
	for _, r := range f.requests[2:] {
		assert.True(t, strings.HasPrefix(r, "POST /ex/confluence/"+testCloudID+"/") || strings.HasPrefix(r, "GET /ex/confluence/"+testCloudID+"/"), r)
		assert.NotContains(t, r, "body-format", "content is not read when turned off")
	}
}

func TestConnectedSiteChoice(t *testing.T) {
	f := newFake(t)
	f.extraSites = []map[string]any{{"id": "cloud-2", "name": "other", "url": "https://other.atlassian.net"}}
	s := &Source{gatewayURL: f.srv.URL}

	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_123", "token": testOAuth})
	assert.ErrorContains(t, err, "several Atlassian sites", "a token reaching two sites needs the site named")

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_123", "token": testOAuth, "site_url": "https://third.atlassian.net"})
	assert.ErrorContains(t, err, "cannot reach https://third.atlassian.net")

	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_123", "token": testOAuth, "site_url": f.srv.URL, "include_confluence": false, "include_issues": false})
	require.NoError(t, err)
	assert.Len(t, result.Assets, 2)
}

func TestOwnersLeftOutWithoutUserScope(t *testing.T) {
	f := newFake(t)
	f.noUsers = true
	result := f.discover(t, f.tokenConfig(map[string]any{"include_jira": false}))
	for _, a := range result.Assets {
		assert.NotContains(t, a.Metadata, "owner", *a.Name)
	}
}

func TestFilters(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, f.tokenConfig(map[string]any{"projects": []string{"OPS"}, "spaces": []string{"~alice"}}))
	var names []string
	for _, a := range result.Assets {
		names = append(names, a.Type+":"+*a.Name)
	}
	assert.ElementsMatch(t, []string{"Project:Operations", "Space:Alice"}, names, "a personal space named in spaces is catalogued")
}

func TestValidateAndCredentials(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"email": testEmail, "token": testAPIToken})
	assert.ErrorContains(t, err, "site_url is required")
	_, err = s.Validate(pluginsdk.RawConfig{"site_url": "http://acme.atlassian.net"})
	assert.ErrorContains(t, err, "must use https")
	_, err = s.Validate(pluginsdk.RawConfig{"site_url": "https://acme.atlassian.net", "projects": []string{`ENG" OR project != "X`}})
	assert.ErrorContains(t, err, "not a Jira project key", "a key cannot inject JQL")
	_, err = s.Validate(pluginsdk.RawConfig{"include_jira": false, "include_confluence": false})
	assert.ErrorContains(t, err, "nothing to catalogue")

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_123"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)

	f := newFake(t)
	_, err = (&Source{gatewayURL: f.srv.URL}).Discover(context.Background(), pluginsdk.RawConfig{"site_url": f.srv.URL, "email": testEmail, "token": "wrong-secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestConfigSpec(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	for _, name := range []string{"token", "email"} {
		require.NotNil(t, fields[name].ShowWhen, name)
		assert.Equal(t, pluginsdk.ShowWhenUnset, fields[name].ShowWhen.Operator)
	}
	assert.True(t, fields["token"].Sensitive)
	assert.Nil(t, fields["site_url"].ShowWhen, "a connected pipeline may still name its site")
}

func TestADFToMarkdown(t *testing.T) {
	raw := `{"type":"doc","content":[
	  {"type":"orderedList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"first"}]}]}]},
	  {"type":"codeBlock","attrs":{"language":"sql"},"content":[{"type":"text","text":"select 1"}]},
	  {"type":"table","content":[
	    {"type":"tableRow","content":[{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"a|b"}]}]}]},
	    {"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"mention","attrs":{"text":"@Alice"}}]}]}]}]},
	  {"type":"taskList","content":[{"type":"taskItem","attrs":{"state":"DONE"},"content":[{"type":"text","text":"ship"}]}]},
	  {"type":"panel","content":[{"type":"paragraph","content":[{"type":"text","text":"note","marks":[{"type":"code"}]}]}]},
	  {"type":"mysteryNode","content":[{"type":"paragraph","content":[{"type":"text","text":"kept"}]}]}
	]}`
	assert.Equal(t, "1. first\n\n```sql\nselect 1\n```\n\n| a\\|b |\n| --- |\n| @Alice |\n\n- [x] ship\n\n> `note`\n\nkept\n", adfToMarkdown(json.RawMessage(raw)))
	assert.Equal(t, "", adfToMarkdown(nil))
	assert.Equal(t, "", adfStringToMarkdown("not json"))
}
