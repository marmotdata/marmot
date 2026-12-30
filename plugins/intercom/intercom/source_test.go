package intercom

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(kind, id string) string {
	return "mrn://asset/" + kind + "/intercom/ws1abc." + id
}

func assetsByMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	got := assetsByMRN(res)

	hc := mrnOf("help-center", "11")
	billing := mrnOf("collection", "100")
	refunds := mrnOf("section", "101")
	timing := mrnOf("section", "102")
	howRefunds := mrnOf("article", "201")
	pricing := mrnOf("article", "202")
	loose := mrnOf("article", "204")

	want := []string{hc, billing, refunds, timing, howRefunds, pricing, loose,
		mrnOf("team", "7"), mrnOf("team", "8"), mrnOf("tag", "80"), mrnOf("tag", "81"),
		mrnOf("conversation-schema", "conversations"), mrnOf("ticket-type", "40")}
	for _, m := range want {
		assert.Contains(t, got, m)
	}
	assert.Len(t, got, len(want), "drafts, archived ticket types and collections outside a help center are left out")
	assert.NotContains(t, got, mrnOf("article", "203"), "a draft is not cataloged by default")
	assert.NotContains(t, got, mrnOf("collection", "190"))
	assert.NotContains(t, got, mrnOf("section", "190"))

	assert.ElementsMatch(t, []string{
		hc + " CONTAINS " + billing,
		billing + " CONTAINS " + refunds,
		refunds + " CONTAINS " + timing,
		timing + " CONTAINS " + howRefunds,
		billing + " CONTAINS " + pricing,
	}, edges(res))

	a := got[howRefunds]
	assert.Equal(t, "Article", a.Type)
	assert.Equal(t, "How refunds work", *a.Name)
	require.NotNil(t, a.Description)
	assert.Equal(t, "Refunds We refund within 5 days.", *a.Description, "an empty description falls back to the start of the text")
	assert.Equal(t, map[string]any{
		"article_id": "201", "state": "published", "collection_id": "102", "collection": "Refund timing",
		"help_center_id": "11", "help_center": "Acme Help", "default_locale": "en",
		"created_at": "2023-11-14T22:15:00Z", "updated_at": "2023-11-14T22:16:40Z",
		"url": "https://help.acme.test/en/articles/201", "labels": []string{"billing"},
		"owner": "Ada Admin", "owners": []string{"Ada Admin"}, "text_closed_reason": closedReason,
	}, a.Metadata)
	assert.Contains(t, a.Tags, "billing")
	require.Len(t, a.ExternalLinks, 1)

	assert.Equal(t, "Plans and prices", *got[pricing].Description)
	assert.NotContains(t, got[loose].Metadata, "collection_id")

	assert.Equal(t, map[string]any{
		"section_id": "101", "parent_collection_id": "100", "parent_collection": "Billing",
		"help_center_id": "11", "help_center": "Acme Help", "default_locale": "en",
		"url": "https://help.acme.test/en/collections/101",
	}, got[refunds].Metadata)

	assert.Equal(t, map[string]any{
		"team_id": "7", "members": []string{"Ada Admin", "Bo Writer"}, "distribution_method": "round_robin", "assignment_limit": 10,
	}, got[mrnOf("team", "7")].Metadata)
	assert.Equal(t, map[string]any{"team_id": "8"}, got[mrnOf("team", "8")].Metadata)

	var docs []string
	for _, d := range res.Documentation {
		docs = append(docs, d.MRN)
		if d.MRN == howRefunds {
			assert.Equal(t, "## Refunds\n\nWe refund within 5 days.", d.Content, "scripts are dropped")
		}
	}
	assert.ElementsMatch(t, []string{howRefunds, pricing, loose}, docs)

	schema := got[mrnOf("conversation-schema", "conversations")]
	require.NotEmpty(t, schema.Schema, "the conversation schema carries columns")
	raw, _ := json.Marshal(schema.Schema)
	assert.Contains(t, string(raw), "custom_attributes.order_id")
	assert.NotContains(t, string(raw), "legacy", "archived attributes are left out")

	ticket := got[mrnOf("ticket-type", "40")]
	raw, _ = json.Marshal(ticket.Schema)
	assert.Less(t, strings.Index(string(raw), "_default_title_"), strings.Index(string(raw), "Severity"), "attributes follow Intercom's order")

	all, _ := json.Marshal(res)
	for _, private := range []string{"ada@acme.test", "bo@acme.test", "grace@", "Lead"} {
		assert.NotContains(t, string(all), private, "teammate emails and job titles are never catalogued")
	}

	var paths []string
	for _, c := range f.recorded() {
		paths = append(paths, c.Path+"?"+c.Query)
		assert.NotContains(t, c.Path, "/conversations", "discovery never reads conversations")
		assert.NotContains(t, c.Path, "/contacts")
		assert.NotContains(t, c.Path, "/companies")
	}
	assert.Contains(t, paths, "/help_center/collections?page=2&per_page=50")
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	first, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	second, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		b, _ := json.Marshal(r)
		return string(b)
	}
	assert.Equal(t, strip(first), strip(second))
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_drafts"] = true
	cfg["include_archived"] = true
	cfg["include_owners"] = false
	cfg["include_content"] = false
	cfg["include_tags"] = false
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(res)
	assert.Contains(t, got, mrnOf("article", "203"))
	assert.Equal(t, "draft", got[mrnOf("article", "203")].Metadata["state"])
	assert.Contains(t, got, mrnOf("ticket-type", "41"))
	assert.NotContains(t, got, mrnOf("tag", "80"))
	assert.Empty(t, res.Documentation)
	assert.NotContains(t, got[mrnOf("article", "201")].Metadata, "owner")
	assert.NotContains(t, got[mrnOf("team", "7")].Metadata, "members")
	for _, c := range f.recorded() {
		assert.NotEqual(t, "/admins", c.Path, "without owners no teammate is read")
		if c.Path == "/data_attributes" {
			assert.Contains(t, c.Query, "include_archived=true")
		}
	}
}

func TestDiscoverHelpCenterFilter(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["help_centers"] = []any{"12"}
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	for _, a := range res.Assets {
		assert.NotContains(t, []string{"Help Center", "Collection", "Section", "Article"}, a.Type, "nothing of an unnamed help center, nor a loose article, is cataloged: %s", *a.MRN)
	}
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/me", "/help_center/help_centers", "/help_center/collections", "/articles", "/admins", "/teams", "/tags", "/data_attributes", "/ticket_types"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = 403
			_, err := f.source().Discover(context.Background(), baseConfig())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	f.fail["/tags"] = 429
	s := f.source()
	waits := 0
	s.sleep = func(context.Context, time.Duration) error {
		waits++
		if waits == 2 {
			f.mu.Lock()
			delete(f.fail, "/tags")
			f.mu.Unlock()
		}
		return nil
	}
	_, err := s.Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assert.Equal(t, 2, waits)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name string
		cfg  pluginsdk.RawConfig
		err  string
	}{
		{"token", pluginsdk.RawConfig{"token": "x"}, ""},
		{"eu", pluginsdk.RawConfig{"token": "x", "region": "eu"}, ""},
		{"au", pluginsdk.RawConfig{"token": "x", "region": "au"}, ""},
		{"bad region", pluginsdk.RawConfig{"token": "x", "region": "mars"}, "region"},
		{"bad help center", pluginsdk.RawConfig{"token": "x", "help_centers": []any{"abc"}}, "help_centers"},
		{"bad team", pluginsdk.RawConfig{"token": "x", "tools": map[string]any{"teams": []any{"7; drop"}}}, "tools.teams"},
		{"bad collection", pluginsdk.RawConfig{"token": "x", "tools": map[string]any{"collections": []any{"x"}}}, "tools.collections"},
		{"bad admin", pluginsdk.RawConfig{"token": "x", "tools": map[string]any{"admin_id": "me"}}, "tools.admin_id"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.Validate(c.cfg)
			if c.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.err)
		})
	}
}

func TestBoolDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"token": "x"})
	require.NoError(t, err)
	assert.True(t, c.IncludeHelpCenters && c.IncludeContent && c.IncludeOwners && c.IncludeTeams && c.IncludeTags && c.IncludeConversationAttributes && c.IncludeTicketTypes)
	assert.False(t, c.IncludeDrafts || c.IncludeArchived)
	assert.Equal(t, "us", c.Region)
	c, err = loadConfig(pluginsdk.RawConfig{"token": "x", "include_teams": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeTeams)
}

func TestCredential(t *testing.T) {
	_, err := (&Config{Connection: "conn"}).credential()
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	tok, err := (&Config{Connection: "conn", Token: "access"}).credential()
	require.NoError(t, err)
	assert.Equal(t, "access", tok)
	_, err = (&Config{}).credential()
	assert.Error(t, err)
}

func TestAPIBase(t *testing.T) {
	s := &Source{}
	assert.Equal(t, "https://api.intercom.io", s.apiBase(&Config{Region: "us"}))
	assert.Equal(t, "https://api.eu.intercom.io", s.apiBase(&Config{Region: "eu"}))
	assert.Equal(t, "https://api.au.intercom.io", s.apiBase(&Config{Region: "au"}))
}

func TestFlexID(t *testing.T) {
	var v struct {
		A, B, C flexID
	}
	require.NoError(t, json.Unmarshal([]byte(`{"A":"12","B":34,"C":null}`), &v))
	assert.Equal(t, flexID("12"), v.A)
	assert.Equal(t, flexID("34"), v.B)
	assert.Equal(t, flexID(""), v.C)
	assert.Error(t, json.Unmarshal([]byte(`{"A":{}}`), &v))
}

func TestRootOfStopsLoops(t *testing.T) {
	byID := map[flexID]collection{"1": {ID: "1", ParentID: "2"}, "2": {ID: "2", ParentID: "1"}}
	_, ok := rootOf(byID["1"], byID)
	assert.False(t, ok)
}
