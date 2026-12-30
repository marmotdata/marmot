package notion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "ntn_test-secret-never-logged"

// fakeNotion serves the handful of endpoints discovery reads, from a
// fixed workspace: a top-level wiki page, a child page, a page inside a
// column block, a database under the wiki with two rows, and a trashed
// page.
type fakeNotion struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	requests []string
	// pageSize forces search to page through results.
	pageSize int
	// noUsers answers the users endpoint 403, as for an integration
	// without the user information capability.
	noUsers bool
	// limited answers the next n requests 429.
	limited int
	// owner is the kind of owner the token has, and meStatus answers for it when set.
	owner    string
	meStatus int
}

func page(id, title, parentType, parentID, createdBy string) map[string]any {
	p := map[string]any{"type": parentType}
	if parentType == "workspace" {
		p["workspace"] = true
	} else {
		p[parentType] = parentID
	}
	return map[string]any{
		"object": "page", "id": id, "url": "https://www.notion.so/" + strings.ReplaceAll(id, "-", ""),
		"created_time": "2026-11-01T10:00:00.000Z", "last_edited_time": "2026-11-20T10:00:00.000Z",
		"created_by": map[string]any{"id": createdBy}, "last_edited_by": map[string]any{"id": "u-bob"},
		"parent": p, "in_trash": false,
		"properties": map[string]any{"title": map[string]any{"id": "title", "type": "title", "title": []any{map[string]any{"plain_text": title}}}},
	}
}

var fakePages = []map[string]any{
	page("p-wiki", "Engineering wiki", "workspace", "", "u-alice"),
	page("p-runbook", "On-call\nrunbook", "page_id", "p-wiki", "u-alice"),
	page("p-column", "Glossary", "block_id", "b-column", "u-bob"),
	page("r-1", "Deploys", "data_source_id", "ds-docs", "u-alice"),
	page("r-2", "Backups", "data_source_id", "ds-docs", "u-nameless"),
	func() map[string]any {
		p := page("p-trash", "Old", "workspace", "", "u-alice")
		p["in_trash"] = true
		return p
	}(),
}

var fakeSources = []map[string]any{{
	"object": "data_source", "id": "ds-docs",
	"title":           []any{map[string]any{"plain_text": "Docs"}},
	"description":     []any{map[string]any{"plain_text": "Team documents"}},
	"parent":          map[string]any{"type": "database_id", "database_id": "db-docs-1"},
	"database_parent": map[string]any{"type": "page_id", "page_id": "p-wiki"},
	"created_by":      map[string]any{"id": "u-alice"}, "last_edited_by": map[string]any{"id": "u-alice"},
	"created_time": "2026-10-01T10:00:00.000Z", "last_edited_time": "2026-11-01T10:00:00.000Z",
	"properties": map[string]any{
		"Name":  map[string]any{"id": "title", "name": "Name", "type": "title"},
		"Owner": map[string]any{"id": "abc", "name": "Owner", "type": "people"},
	},
}}

func newFake(t *testing.T) *fakeNotion {
	f := &fakeNotion{t: t, pageSize: 100, owner: "workspace"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNotion) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	limited := f.limited > 0
	if limited {
		f.limited--
	}
	f.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, `{"code":"unauthorized","message":"API token is invalid."}`, http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Notion-Version") != apiVersion {
		http.Error(w, `{"code":"missing_version"}`, http.StatusBadRequest)
		return
	}
	if limited {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"rate_limited","message":"slow down"}`))
		return
	}
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/search":
		var body struct {
			Filter      struct{ Value string } `json:"filter"`
			StartCursor string                 `json:"start_cursor"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		all := fakePages
		if body.Filter.Value == "data_source" {
			all = fakeSources
		}
		start := 0
		if body.StartCursor != "" {
			start, _ = strconv.Atoi(strings.TrimPrefix(body.StartCursor, "c"))
		}
		end := min(start+f.pageSize, len(all))
		resp := map[string]any{"object": "list", "results": all[start:end], "has_more": end < len(all), "next_cursor": nil}
		if end < len(all) {
			resp["next_cursor"] = "c" + strconv.Itoa(end)
		}
		write(resp)
	case r.URL.Path == "/v1/users/me":
		if f.meStatus != 0 {
			http.Error(w, `{"code":"bad","message":"no"}`, f.meStatus)
			return
		}
		write(map[string]any{"object": "user", "id": "u-bot", "type": "bot", "bot": map[string]any{"owner": map[string]any{"type": f.owner, "user": map[string]any{"id": "u-alice", "person": map[string]any{"email": "alice@example.com"}}}}})
	case r.URL.Path == "/v1/users":
		if f.noUsers {
			http.Error(w, `{"code":"restricted_resource","message":"Insufficient permissions"}`, http.StatusForbidden)
			return
		}
		write(map[string]any{"results": []any{
			map[string]any{"id": "u-alice", "type": "person", "name": "Alice Smith", "person": map[string]any{"email": "alice@example.com"}},
			map[string]any{"id": "u-bob", "type": "person", "name": "Bob Jones"},
			map[string]any{"id": "u-nameless", "type": "person", "name": nil, "person": map[string]any{"email": "nameless@example.com"}},
			map[string]any{"id": "u-bot", "type": "bot", "name": "Marmot"},
		}, "has_more": false})
	case r.URL.Path == "/v1/blocks/b-column":
		write(map[string]any{"object": "block", "id": "b-column", "parent": map[string]any{"type": "block_id", "block_id": "b-list"}})
	case r.URL.Path == "/v1/blocks/b-list":
		write(map[string]any{"object": "block", "id": "b-list", "parent": map[string]any{"type": "page_id", "page_id": "p-wiki"}})
	case strings.HasPrefix(r.URL.Path, "/v1/pages/") && strings.HasSuffix(r.URL.Path, "/markdown"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/pages/"), "/markdown")
		if id == "r-2" {
			http.Error(w, `{"code":"object_not_found","message":"Could not find page"}`, http.StatusNotFound)
			return
		}
		write(map[string]any{"object": "page_markdown", "id": id, "markdown": "# " + id + "\n\nBody of " + id, "truncated": false, "unknown_block_ids": []string{}})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeNotion) discover(t *testing.T, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	raw := pluginsdk.RawConfig{"token": testToken}
	for k, v := range extra {
		raw[k] = v
	}
	s := &Source{baseURL: f.srv.URL}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	return result
}

func byName(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.Name] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -> "+e.Target)
	}
	return out
}

func TestDiscoverWorkspace(t *testing.T) {
	f := newFake(t)
	f.pageSize = 2 // page through search
	result := f.discover(t, map[string]any{"tags": []string{"notion"}})

	assets := byName(result)
	assert.ElementsMatch(t, []string{"Engineering wiki", "On-call runbook", "Glossary", "Docs"}, keys(assets), "rows are left out by default, trashed pages always")

	wiki := assets["Engineering wiki"]
	assert.Equal(t, "Page", wiki.Type)
	assert.Equal(t, []string{"Notion"}, wiki.Providers)
	assert.Equal(t, "mrn://asset/page/notion/p-wiki", *wiki.MRN)
	assert.Equal(t, "Alice Smith", wiki.Metadata["owner"])
	assert.Equal(t, []string{"Alice Smith"}, wiki.Metadata["owners"])
	assert.Equal(t, "Bob Jones", wiki.Metadata["last_edited_by"])
	assert.Equal(t, []string{"notion"}, wiki.Tags)
	require.Len(t, wiki.ExternalLinks, 1)
	assert.Equal(t, "https://www.notion.so/pwiki", wiki.ExternalLinks[0].URL)

	docs := assets["Docs"]
	assert.Equal(t, "Database", docs.Type)
	assert.Equal(t, "Team documents", *docs.Description)
	assert.Equal(t, []string{"Name (title)", "Owner (people)"}, docs.Metadata["properties"])
	assert.Equal(t, "https://www.notion.so/dbdocs1", docs.Metadata["url"])

	assert.ElementsMatch(t, []string{
		"mrn://asset/page/notion/p-wiki -> mrn://asset/database/notion/ds-docs",
		"mrn://asset/page/notion/p-wiki -> mrn://asset/page/notion/p-runbook",
		"mrn://asset/page/notion/p-wiki -> mrn://asset/page/notion/p-column",
	}, edges(result), "a page in a column block belongs to the page holding the block")

	require.Len(t, result.Documentation, 3)
	for _, d := range result.Documentation {
		assert.Equal(t, "Notion", d.Source)
		assert.Contains(t, d.Content, "Body of ")
	}
}

func TestDiscoverDatabaseRows(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"include_database_rows": true, "include_pages": false})

	assets := byName(result)
	assert.ElementsMatch(t, []string{"Docs", "Deploys", "Backups"}, keys(assets))
	assert.Equal(t, true, assets["Deploys"].Metadata["database_row"])
	assert.Equal(t, "nameless@example.com", assets["Backups"].Metadata["owner"], "a person without a name is named by email")
	assert.ElementsMatch(t, []string{
		"mrn://asset/database/notion/ds-docs -> mrn://asset/page/notion/r-1",
		"mrn://asset/database/notion/ds-docs -> mrn://asset/page/notion/r-2",
	}, edges(result), "the database's own parent page is not catalogued, so it has no edge")
	assert.Len(t, result.Documentation, 1, "a page whose content cannot be read is still catalogued")
}

func TestDiscoverWithoutUserCapability(t *testing.T) {
	f := newFake(t)
	f.noUsers = true
	result := f.discover(t, map[string]any{"include_content": false})
	wiki := byName(result)["Engineering wiki"]
	assert.NotContains(t, wiki.Metadata, "owner")
	assert.Empty(t, result.Documentation)
	for _, r := range f.requests {
		assert.NotContains(t, r, "/markdown", "content is not read when turned off")
	}
}

func TestDiscoverWaitsOutRateLimit(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	s := &Source{baseURL: f.srv.URL}
	raw := pluginsdk.RawConfig{"token": testToken, "include_content": false, "include_owners": false}
	start := time.Now()
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
	assert.GreaterOrEqual(t, time.Since(start), 2*time.Second, "Retry-After is honoured")
}

func TestMaxPages(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"max_pages": 2, "include_databases": false, "include_content": false})
	assert.Len(t, result.Assets, 2)
}

func TestCredential(t *testing.T) {
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_123"})
	assert.ErrorIs(t, err, errConnectionNotExchanged, "a connection Marmot did not exchange is refused")

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{})
	assert.ErrorContains(t, err, "no Notion integration secret")
}

func TestErrorsDoNotCarryToken(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": "wrong-token-value"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong-token-value")
}

func TestConfigSpec(t *testing.T) {
	spec := Meta().ConfigSpec
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range spec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	assert.True(t, fields["connection"].Sensitive)
	assert.True(t, fields["token"].Sensitive)
	require.NotNil(t, fields["token"].ShowWhen)
	assert.Equal(t, "connection", fields["token"].ShowWhen.Field)
	assert.Equal(t, pluginsdk.ShowWhenUnset, fields["token"].ShowWhen.Operator)
	assert.Equal(t, "What to include", fields["include_content"].Group)
	assert.Equal(t, "Page content as documentation", fields["include_content"].Label)
}

func keys(m map[string]pluginsdk.Asset) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
