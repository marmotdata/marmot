package freshdesk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(kind, n string) string {
	return "mrn://asset/" + kind + "/freshdesk/acme." + n
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) map[string]bool {
	edges := map[string]bool{}
	for _, e := range res.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = true
	}
	return edges
}

// privacyTraps are values the fake puts in fields the plugin must never read: people's contact details, customer addresses and companies, mailbox and webhook credentials, and the text of automation emails.
var privacyTraps = []string{
	"@acme.example", "@customer.example", "+44", "Engineer", "mailbox-secret", "webhook-secret", "webhook-api-key",
	"Dear customer", "424200424242", "991100119911", "hooks.acme.example", "meta_keywords",
}

func assertNoTraps(t *testing.T, res *pluginsdk.DiscoveryResult) {
	t.Helper()
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range privacyTraps {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"tags": []string{"freshdesk"}}))
	require.NoError(t, err)
	assets := byMRN(res)
	portal := f.base().String()

	want := []string{
		mrnOf("solution-category", "11"), mrnOf("solution-category", "12"),
		mrnOf("solution-folder", "21"), mrnOf("solution-folder", "22"), mrnOf("solution-folder", "23"),
		mrnOf("solution-article", "31"), mrnOf("solution-article", "33"),
		mrnOf("team", "41"), mrnOf("team", "42"),
		mrnOf("ticket-schema", "tickets"), mrnOf("product", "51"), mrnOf("sla-policy", "61"),
		mrnOf("automation", "71"), mrnOf("automation", "72"),
	}
	got := make([]string, 0, len(assets))
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got, "drafts, inactive policies and inactive rules are left out")

	art := assets[mrnOf("solution-article", "33")]
	assert.Equal(t, "Solution Article", art.Type)
	assert.Equal(t, "Reset your password", *art.Name)
	assert.Equal(t, "Steps Open [the reset page](https://acme.example/reset) & follow it.", *art.Description)
	assert.Equal(t, []string{"freshdesk", "password", "accounts"}, art.Tags)
	assert.Equal(t, map[string]any{
		"article_id": "33", "folder_id": "22", "folder": "Passwords", "category_id": "11", "category": "Getting started",
		"status": "published", "article_type": "workaround", "visibility": "logged_in_users", "tags": []string{"password", "accounts"},
		"created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-03-01T12:00:00Z", "url": portal + "/support/solutions/articles/33",
		"owner": "Grace Hopper", "owners": []string{"Grace Hopper"},
	}, art.Metadata)
	assert.Equal(t, "Ada Lovelace", assets[mrnOf("solution-article", "31")].Metadata["owner"])
	assert.Equal(t, "all_users", assets[mrnOf("solution-article", "31")].Metadata["visibility"])

	require.Len(t, res.Documentation, 2)
	docs := map[string]string{}
	for _, d := range res.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, "## Steps\n\nOpen [the reset page](https://acme.example/reset) & follow it.", docs[mrnOf("solution-article", "33")])

	folder := assets[mrnOf("solution-folder", "22")]
	assert.Equal(t, map[string]any{"folder_id": "22", "category_id": "11", "category": "Getting started", "parent_folder_id": "21", "visibility": "logged_in_users", "url": portal + "/support/solutions/folders/22"}, folder.Metadata)
	assert.Equal(t, "agents", assets[mrnOf("solution-folder", "23")].Metadata["visibility"])
	assert.Nil(t, assets[mrnOf("solution-category", "12")].Description)

	team := assets[mrnOf("team", "41")]
	assert.Equal(t, map[string]any{"group_id": "41", "escalate_after": "30m", "assignment": "round_robin"}, team.Metadata, "agent names are off by default")
	assert.Equal(t, map[string]any{"group_id": "42", "assignment": "disabled"}, assets[mrnOf("team", "42")].Metadata)

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(assets[mrnOf("ticket-schema", "tickets")].Schema["columns"]), &cols))
	require.Len(t, cols, 7)
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c["column_name"].(string)
	}
	assert.Equal(t, []string{"Search a requester", "Subject", "Status", "Priority", "Agent", "Plan", "Country"}, names, "in form order")
	assert.Equal(t, false, cols[1]["is_nullable"])
	assert.Equal(t, "default_subject", cols[1]["data_type"])
	assert.NotContains(t, cols[0], "choices", "the requester's choices are people")
	assert.NotContains(t, cols[4], "choices", "the agent's choices are people")
	assert.Equal(t, []any{"Open", "Pending"}, cols[2]["choices"])
	assert.Equal(t, []any{"Low", "Medium", "High", "Urgent"}, cols[3]["choices"])
	assert.Equal(t, []any{"Free", "Pro"}, cols[5]["choices"])
	assert.Equal(t, true, cols[5]["required_for_closure"])
	assert.Equal(t, []any{"usa", "india"}, cols[6]["choices"])

	assert.Equal(t, map[string]any{"policy_id": "61", "active": true, "default": false, "targets": []string{
		"urgent respond 15 min resolve 60 min (calendar hours)", "low respond 1440 min resolve 2880 min (business hours)",
	}}, assets[mrnOf("sla-policy", "61")].Metadata)
	assert.Equal(t, map[string]any{"rule_id": "71", "kind": "ticket_creation", "active": true}, assets[mrnOf("automation", "71")].Metadata)
	assert.Equal(t, map[string]any{"rule_id": "72", "kind": "ticket_updates", "active": true, "events": []string{"priority", "status"}}, assets[mrnOf("automation", "72")].Metadata)
	assert.Equal(t, "The hosted product", *assets[mrnOf("product", "51")].Description)

	assert.Equal(t, map[string]bool{
		mrnOf("solution-category", "11") + " CONTAINS " + mrnOf("solution-folder", "21"): true,
		mrnOf("solution-folder", "21") + " CONTAINS " + mrnOf("solution-folder", "22"):   true,
		mrnOf("solution-category", "12") + " CONTAINS " + mrnOf("solution-folder", "23"): true,
		mrnOf("solution-folder", "21") + " CONTAINS " + mrnOf("solution-article", "31"):  true,
		mrnOf("solution-folder", "22") + " CONTAINS " + mrnOf("solution-article", "33"):  true,
		mrnOf("product", "51") + " CONTAINS " + mrnOf("team", "41"):                      true,
		mrnOf("sla-policy", "61") + " FEEDS " + mrnOf("team", "41"):                      true,
	}, edgeSet(res))

	assertNoTraps(t, res)
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/tickets"), "tickets are never read")
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/contacts"), "contacts are never read")
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/groups/41"), "group members are read only when asked for")
}

func TestDiscoverGroupAgents(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_group_agents": true, "include_drafts": true}))
	require.NoError(t, err)
	assets := byMRN(res)
	assert.Equal(t, map[string]any{
		"group_id": "41", "escalate_after": "30m", "assignment": "round_robin",
		"escalate_to": "Alan Turing", "agents": []string{"Ada Lovelace", "Grace Hopper"},
	}, assets[mrnOf("team", "41")].Metadata)
	assert.NotContains(t, assets[mrnOf("team", "42")].Metadata, "agents")
	draft := assets[mrnOf("solution-article", "32")]
	require.NotNil(t, draft.MRN, "drafts are catalogued when asked for")
	assert.Equal(t, "draft", draft.Metadata["status"])
	assertNoTraps(t, res)
}

func TestGroupAgentsAreCapped(t *testing.T) {
	g := group{ID: 41, Name: "Big"}
	names := map[int64]string{}
	for i := int64(1); i <= maxGroupAgents+5; i++ {
		g.AgentIDs = append(g.AgentIDs, i)
		names[i] = "Agent " + id(1000+i)
	}
	b := newBuilder(&Config{IncludeGroupAgents: true}, account{domain: "acme"})
	b.addGroup(g, names)
	md := b.result.Assets[0].Metadata
	assert.Len(t, md["agents"], maxGroupAgents)
	assert.Equal(t, true, md["agents_truncated"])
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
		"categories": []string{"12"}, "include_content": false, "include_owners": false,
		"include_groups": false, "include_ticket_fields": false, "include_products": false,
		"include_sla_policies": false, "include_automations": false,
	}))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 2)
	assert.Contains(t, byMRN(res), mrnOf("solution-folder", "23"))
	assert.Empty(t, res.Documentation)
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/solutions/categories/11/folders"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/agents"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/groups"))
	assert.Empty(t, f.calls(http.MethodGet, "/api/v2/email/mailboxes"))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/api/v2/solutions/folders/22/articles", "/api/v2/agents", "/api/v2/sla_policies", "/api/v2/email/mailboxes", "/api/v2/automations/4/rules"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.override(route{Method: http.MethodGet, Path: path, Status: http.StatusForbidden, Body: obj{"code": "access_denied", "message": "You are not authorized to perform this action."}})
			_, err := f.source().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403 You are not authorized")
		})
	}
}

func TestDiscoverRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/products", Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "34"}})
	var waits []time.Duration
	s := f.source()
	s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	_, err := s.Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Len(t, f.calls(http.MethodGet, "/api/v2/products"), maxRetries+1)
	assert.Equal(t, 34*time.Second, waits[0])
}

func TestRetryAfterTooLongFails(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/products", Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "3600"}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Len(t, f.calls(http.MethodGet, "/api/v2/products"), 1)
}

func TestRateLimitWindowPauses(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/products", Query: firstPage, Header: map[string]string{
		"X-RateLimit-Remaining": "0.0", "X-RateLimit-Account-Remaining": "0", "X-RateLimit-Account-Window-End-At": "2026-12-20T10:00:20Z",
	}, Body: []obj{}})
	var waits []time.Duration
	s := f.source()
	s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	_, err := s.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	// The clock is fixed, so every call after the exhausted window waits for its end.
	require.NotEmpty(t, waits)
	assert.Equal(t, 20*time.Second, waits[0])
}

func TestPagingStaysOnTheAccount(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/products", Query: firstPage, Header: map[string]string{"Link": `<https://evil.example/api/v2/products?page=2>; rel="next"`}, Body: []obj{}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "points elsewhere")
}

func TestBadKey(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"domain": testDomain, "api_key": "wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401 You have to be logged in")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"domain": "acme", "api_key": testKey})
	require.NoError(t, err)

	cfg, acct, err := s.loadConfig(pluginsdk.RawConfig{"domain": "Acme.freshdesk.com", "api_key": testKey})
	require.NoError(t, err)
	assert.Equal(t, "acme", acct.domain)
	assert.Equal(t, "https://acme.freshdesk.com", acct.base.String())
	assert.True(t, cfg.IncludeSolutions && cfg.IncludeContent && cfg.IncludeOwners && cfg.IncludeAutomations)
	assert.False(t, cfg.IncludeGroupAgents || cfg.IncludeDrafts || cfg.IncludeInactive)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no domain":        {"api_key": testKey},
		"a host elsewhere": {"domain": "evil.example/x", "api_key": testKey},
		"no key":           {"domain": "acme"},
		"key with colon":   {"domain": "acme", "api_key": "a:b"},
		"bad category":     {"domain": "acme", "api_key": testKey, "categories": []string{"Getting started"}},
		"bad tool group":   {"domain": "acme", "api_key": testKey, "tools": map[string]any{"groups": []string{"Tier 1"}}},
		"bad tool folder":  {"domain": "acme", "api_key": testKey, "tools": map[string]any{"folders": []string{"x"}}},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
}

func TestChoices(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, choices("custom_dropdown", json.RawMessage(`["a","b","a"]`)))
	assert.Equal(t, []string{"Refund", "Repair"}, choices("custom_dropdown", json.RawMessage(`[{"id":1,"value":"Refund"},{"id":2,"value":"Repair"}]`)))
	assert.Nil(t, choices("custom_text", nil))
	long := make([]string, maxChoices+3)
	for i := range long {
		long[i] = `"c` + id(int64(100+i)) + `"`
	}
	col := column(ticketField{ID: 1, Label: "Big", Type: "custom_dropdown", Choices: json.RawMessage("[" + strings.Join(long, ",") + "]")})
	assert.Len(t, col.Choices, maxChoices)
	assert.True(t, col.ChoicesTruncated)
}

func TestExcerpt(t *testing.T) {
	e := excerpt(strings.Repeat("word ", 200))
	assert.LessOrEqual(t, len(e), maxExcerpt+len("…"))
	assert.True(t, strings.HasSuffix(e, "word…"))
}
