package zendesk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const z = "mrn://asset/%s/zendesk/acme.%s"

func mrnOf(kind, n string) string {
	return strings.Replace(strings.Replace(z, "%s", kind, 1), "%s", n, 1)
}

func byMRN(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"tags": []string{"zendesk"}}))
	require.NoError(t, err)
	assets := byMRN(t, res)

	want := []string{
		mrnOf("brand", "1001"), mrnOf("brand", "1002"), mrnOf("brand", "1004"),
		mrnOf("help-center", "1001"), mrnOf("help-center", "1002"),
		mrnOf("category", "11"), mrnOf("category", "12"),
		mrnOf("section", "21"), mrnOf("section", "22"), mrnOf("section", "23"),
		mrnOf("article", "31"), mrnOf("article", "33"), mrnOf("article", "34"),
		mrnOf("team", "41"), mrnOf("team", "42"),
		mrnOf("ticket-schema", "tickets"), mrnOf("ticket-form", "5001"),
		mrnOf("macro", "61"), mrnOf("macro", "63"),
		mrnOf("trigger", "71"), mrnOf("automation", "81"), mrnOf("view", "91"), mrnOf("sla-policy", "95"),
	}
	got := make([]string, 0, len(assets))
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got)

	// Drafts, deleted brands and groups, personal and inactive macros, inactive forms and fields are left out.
	for _, gone := range []string{mrnOf("article", "32"), mrnOf("brand", "1003"), mrnOf("team", "43"), mrnOf("macro", "62"), mrnOf("macro", "64"), mrnOf("ticket-form", "5002")} {
		assert.NotContains(t, assets, gone)
	}

	art := assets[mrnOf("article", "31")]
	assert.Equal(t, "Article", art.Type)
	assert.Equal(t, "Reset your password", *art.Name)
	assert.Equal(t, "Steps Open [the reset page](https://acme.example/reset) & follow it.", *art.Description)
	assert.Equal(t, []string{"zendesk", "password", "accounts"}, art.Tags)
	assert.Equal(t, map[string]any{
		"article_id": "31", "section_id": "22", "section": "Passwords", "category": "Getting started", "brand": "Acme",
		"locale": "en-us", "source_locale": "en-us", "promoted": true, "visibility": "everyone", "labels": []string{"password", "accounts"},
		"created_at": "2026-01-10T09:00:00Z", "edited_at": "2026-03-01T12:00:00Z", "url": "https://acme.zendesk.com/hc/en-us/articles/31",
		"owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"},
	}, art.Metadata)
	assert.NotContains(t, art.Metadata, "vote_sum")
	assert.Equal(t, "restricted", assets[mrnOf("article", "33")].Metadata["visibility"])
	assert.Equal(t, "Grace Hopper", assets[mrnOf("article", "33")].Metadata["owner"])

	require.Len(t, res.Documentation, 3)
	assert.Equal(t, mrnOf("article", "31"), res.Documentation[0].MRN)
	assert.Equal(t, "## Steps\n\nOpen [the reset page](https://acme.example/reset) & follow it.", res.Documentation[0].Content)
	assert.NotContains(t, res.Documentation[0].Content, "alert")

	hc := assets[mrnOf("help-center", "1002")]
	assert.Equal(t, "Acme Docs help center", *hc.Name)
	assert.Equal(t, "restricted", hc.Metadata["state"])

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(assets[mrnOf("ticket-form", "5001")].Schema["columns"]), &cols))
	require.Len(t, cols, 3, "the inactive field is left out")
	assert.Equal(t, "Subject", cols[0]["column_name"])
	assert.Equal(t, false, cols[0]["is_nullable"])
	assert.Equal(t, "tagger", cols[2]["data_type"])

	assert.Equal(t, "Billing", assets[mrnOf("macro", "63")].Metadata["owner"])
	assert.NotContains(t, assets[mrnOf("macro", "61")].Metadata, "owner")
	assert.Equal(t, "Tier 1", assets[mrnOf("view", "91")].Metadata["owner"])
	assert.Equal(t, "10026", assets[mrnOf("trigger", "71")].Metadata["category_id"])
	assert.Equal(t, []string{"urgent first_reply_time 10 min (calendar hours)", "high first_reply_time 60 min (business hours)"}, assets[mrnOf("sla-policy", "95")].Metadata["targets"])
	for _, a := range res.Assets {
		raw, _ := json.Marshal(a)
		assert.NotContains(t, string(raw), "@acme.example", "no email address is catalogued")
		assert.NotContains(t, string(raw), "Dear customer", "no macro action is catalogued")
	}

	edges := map[string]bool{}
	for _, e := range res.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = true
	}
	assert.Equal(t, map[string]bool{
		mrnOf("brand", "1001") + " CONTAINS " + mrnOf("help-center", "1001"):  true,
		mrnOf("brand", "1002") + " CONTAINS " + mrnOf("help-center", "1002"):  true,
		mrnOf("help-center", "1001") + " CONTAINS " + mrnOf("category", "11"): true,
		mrnOf("help-center", "1002") + " CONTAINS " + mrnOf("category", "12"): true,
		mrnOf("category", "11") + " CONTAINS " + mrnOf("section", "21"):       true,
		mrnOf("section", "21") + " CONTAINS " + mrnOf("section", "22"):        true,
		mrnOf("category", "12") + " CONTAINS " + mrnOf("section", "23"):       true,
		mrnOf("section", "22") + " CONTAINS " + mrnOf("article", "31"):        true,
		mrnOf("section", "21") + " CONTAINS " + mrnOf("article", "33"):        true,
		mrnOf("section", "23") + " CONTAINS " + mrnOf("article", "34"):        true,
		mrnOf("brand", "1001") + " CONTAINS " + mrnOf("ticket-form", "5001"):  true,
	}, edges)

	// The second brand's help center is read from its own subdomain.
	assert.NotEmpty(t, f.callsOn(subDocs, "/api/v2/help_center/articles"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/tickets"), "tickets are never read")
}

func (f *fakeZendesk) callsOn(host, path string) []call {
	var out []call
	for _, c := range f.calls(http.MethodGet, path) {
		if c.Host == host {
			out = append(out, c)
		}
	}
	return out
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(a), strip(b))
}

func TestDiscoverNarrowed(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"brands": []string{"acme"}, "include_content": false, "include_owners": false,
		"include_groups": false, "include_ticket_forms": false, "include_macros": false, "include_triggers": false,
		"include_automations": false, "include_sla_policies": false, "include_views": false,
	}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	assert.Len(t, assets, 7)
	assert.Contains(t, assets, mrnOf("article", "31"))
	assert.NotContains(t, assets[mrnOf("article", "31")].Metadata, "owner")
	assert.Empty(t, res.Documentation)
	assert.Empty(t, f.callsOn(subDocs, "/api/v2/help_center/articles"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/users/show_many"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/groups"))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/api/v2/help_center/sections", "/api/v2/users/show_many", "/api/v2/slas/policies", "/api/v2/macros"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.override(route{Method: http.MethodGet, Path: path, Status: http.StatusForbidden, Body: map[string]any{"error": "Forbidden", "description": "You do not have access to this page"}})
			_, err := f.source().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403 Forbidden You do not have access")
		})
	}
}

func TestDiscoverRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/automations", Status: http.StatusTooManyRequests, Body: map[string]any{"error": "TooManyRequests"}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Len(t, f.calls(http.MethodGet, "/api/v2/automations"), maxRetries+1)
}

func TestOffsetPagingFollowsNextPageOnSameHost(t *testing.T) {
	f := newFake(t)
	base := f.source().hostFor(subAcme)
	next := base.String() + "/api/v2/automations?page=2"
	f.override(route{Method: http.MethodGet, Path: "/api/v2/automations", Query: map[string]string{"page": "2"}, Body: map[string]any{"automations": []map[string]any{{"id": 82, "title": "Second page", "active": true}}, "next_page": nil}})
	f.override(route{Method: http.MethodGet, Path: "/api/v2/automations", Query: map[string]string{"page": ""}, Body: map[string]any{"automations": []map[string]any{{"id": 81, "title": "First page", "active": true}}, "next_page": next}})
	res, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Contains(t, byMRN(t, res), mrnOf("automation", "82"))

	f.override(route{Method: http.MethodGet, Path: "/api/v2/automations", Query: map[string]string{"page": ""}, Body: map[string]any{"automations": []map[string]any{}, "next_page": "https://evil.example/api/v2/automations?page=2"}})
	_, err = f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "points elsewhere")
}

func TestOAuthToken(t *testing.T) {
	f := newFake(t)
	f.bearer = "oauth-e2e"
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"subdomain": subAcme, "oauth_token": "oauth-e2e"})
	require.NoError(t, err)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	ok := pluginsdk.RawConfig{"subdomain": "acme", "email": testEmail, "api_token": testToken}
	_, err := s.Validate(ok)
	require.NoError(t, err)

	cfg, acct, err := s.loadConfig(pluginsdk.RawConfig{"subdomain": "Acme.zendesk.com", "oauth_token": "x"})
	require.NoError(t, err)
	assert.Equal(t, "acme", acct.subdomain)
	assert.Equal(t, "https://acme.zendesk.com", acct.base.String())
	assert.True(t, cfg.IncludeHelpCenter && cfg.IncludeContent && cfg.IncludeSLAPolicies)
	assert.False(t, cfg.IncludeInactive)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no subdomain":       {"email": testEmail, "api_token": testToken},
		"a host elsewhere":   {"subdomain": "evil.example/x", "email": testEmail, "api_token": testToken},
		"no credentials":     {"subdomain": "acme"},
		"token without mail": {"subdomain": "acme", "api_token": testToken},
		"both credentials":   {"subdomain": "acme", "email": testEmail, "api_token": testToken, "oauth_token": "x"},
		"bad email":          {"subdomain": "acme", "email": "a/b", "api_token": testToken},
		"bad brand":          {"subdomain": "acme", "oauth_token": "x", "brands": []string{"a.b"}},
		"bad tool group":     {"subdomain": "acme", "oauth_token": "x", "tools": map[string]any{"groups": []string{"Tier 1"}}},
		"bad tool brand hc":  {"subdomain": "acme", "oauth_token": "x", "tools": map[string]any{"help_center_brand": "x.y"}},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
}

func TestBrandURLStaysOnZendesk(t *testing.T) {
	s := &Source{}
	acct := account{subdomain: "acme", base: s.subdomainURL("acme")}
	u, err := s.brandURL(acct, "Acme-Docs")
	require.NoError(t, err)
	assert.Equal(t, "https://acme-docs.zendesk.com", u.String())
	_, err = s.brandURL(acct, "evil.example")
	assert.Error(t, err)
}

func TestExcerpt(t *testing.T) {
	long := strings.Repeat("word ", 200)
	e := excerpt(long)
	assert.LessOrEqual(t, len(e), maxExcerpt+len("…"))
	assert.True(t, strings.HasSuffix(e, "word…"))
	assert.Equal(t, "short text", excerpt("short\n text"))
}
