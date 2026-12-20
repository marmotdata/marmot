package sentry

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetByMRN(t *testing.T, r *pluginsdk.DiscoveryResult, m string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == m {
			return a
		}
	}
	t.Fatalf("no asset %s", m)
	return pluginsdk.Asset{}
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.seedAccount()
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{"organizations": []any{"acme"}}))
	require.NoError(t, err)

	org := "mrn://asset/organization/sentry/acme"
	payments := "mrn://asset/team/sentry/acme.payments"
	platform := "mrn://asset/team/sentry/acme.platform"
	checkout := "mrn://asset/project/sentry/acme.checkout"
	storefront := "mrn://asset/project/sentry/acme.storefront"
	batch := "mrn://asset/project/sentry/acme.batch"
	nightly := "mrn://asset/cron-monitor/sentry/acme.checkout.nightly-settlement"
	hourly := "mrn://asset/cron-monitor/sentry/acme.batch.hourly-export"
	alert := "mrn://asset/alert/sentry/acme.401"
	github := "mrn://asset/repository/github/acme.checkout"
	gitlab := mrn.Asset("Repository", "GitLab", "gitlab.com", "acme", "web", "storefront").String()

	var got []string
	for _, a := range result.Assets {
		got = append(got, *a.MRN)
	}
	assert.ElementsMatch(t, []string{org, payments, platform, checkout, storefront, batch, nightly, hourly, alert}, got)

	want := []string{
		org + " CONTAINS " + payments,
		org + " CONTAINS " + platform,
		org + " CONTAINS " + batch,
		payments + " CONTAINS " + checkout,
		payments + " CONTAINS " + storefront,
		platform + " CONTAINS " + storefront,
		github + " DEPENDS_ON " + checkout,
		gitlab + " DEPENDS_ON " + storefront,
		nightly + " FEEDS " + checkout,
		hourly + " FEEDS " + batch,
		checkout + " FEEDS " + alert,
	}
	sort.Strings(want)
	assert.Equal(t, want, edges(result))

	o := assetByMRN(t, result, org)
	assert.Equal(t, "Acme Shop", *o.Name)
	assert.Equal(t, map[string]any{"organization_id": "1", "slug": "acme", "url": "https://acme.sentry.io", "created_at": "2021-03-01T10:00:00.000000Z"}, o.Metadata)

	p := assetByMRN(t, result, storefront)
	assert.Equal(t, map[string]any{
		"project_id": "102", "slug": "storefront", "organization": "acme", "url": "https://acme.sentry.io/projects/storefront/",
		"platform": "javascript-react", "created_at": "2021-05-03T10:00:00Z",
		"teams": []string{"payments", "platform"}, "owners": []string{"payments", "platform"},
		"environments": []string{"production"},
		"repositories": []string{"acme / web / storefront"}, "code_mappings": []string{"acme / web / storefront@main: / -> /"},
	}, p.Metadata)
	assert.Equal(t, "https://acme.sentry.io/projects/storefront/", p.ExternalLinks[0].URL)

	c := assetByMRN(t, result, checkout)
	assert.Equal(t, "payments", c.Metadata["owner"])
	assert.Equal(t, []string{"acme/checkout@main: checkout/ -> src/checkout/"}, c.Metadata["code_mappings"])
	bt := assetByMRN(t, result, batch)
	assert.Equal(t, []string{"acme/batch"}, bt.Metadata["repositories"], "a Bitbucket repository is named but not linked")
	assert.NotContains(t, bt.Metadata, "platform")

	m := assetByMRN(t, result, nightly)
	assert.Equal(t, map[string]any{
		"monitor_id": "m-1", "slug": "nightly-settlement", "organization": "acme", "project": "checkout", "enabled": true, "muted": false,
		"schedule_type": "crontab", "schedule": "0 2 * * *", "timezone": "Europe/London", "checkin_margin": 5, "max_runtime": 30,
		"failure_issue_threshold": 2, "recovery_threshold": 1, "owner": "payments", "created_at": "2023-01-01T00:00:00Z",
	}, m.Metadata, "no check-in times, which change with every run")
	h := assetByMRN(t, result, hourly)
	assert.Equal(t, "1 hour", h.Metadata["schedule"])
	assert.Equal(t, false, h.Metadata["enabled"])
	assert.NotContains(t, h.Metadata, "checkin_margin")

	a := assetByMRN(t, result, alert)
	assert.Equal(t, map[string]any{
		"alert_id": "401", "organization": "acme", "enabled": true, "environment": "production", "frequency": 30,
		"triggers": []string{"new_high_priority_issue", "existing_high_priority_issue"}, "conditions": []string{"event_frequency_count"},
		"actions": []string{"email", "slack"}, "projects": []string{"checkout"}, "owner": "payments", "created_at": "2025-03-18T20:48:55Z",
	}, a.Metadata, "no last triggered time")

	for _, r := range f.requests {
		assert.False(t, strings.Contains(r, "sandbox"), "an organization outside the config is never read: %s", r)
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	f.seedAccount()
	cfg := f.config(map[string]any{"organizations": []any{"acme"}})
	first, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	second, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	require.Len(t, second.Assets, len(first.Assets))
	for i := range first.Assets {
		assert.Equal(t, first.Assets[i].Metadata, second.Assets[i].Metadata)
	}
	assert.Equal(t, edges(first), edges(second))
}

func TestDiscoverProjectFilterAndZones(t *testing.T) {
	f := newFake(t)
	f.seedAccount()
	result, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"organizations": []any{"acme"}, "projects": []any{"checkout"}, "zone": "eu",
		"include_alerts": false, "repository_zones": map[string]any{"github.com": "corp"},
	}))
	require.NoError(t, err)
	var got []string
	for _, a := range result.Assets {
		got = append(got, *a.MRN)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/organization/sentry@eu/acme", "mrn://asset/team/sentry@eu/acme.payments", "mrn://asset/team/sentry@eu/acme.platform",
		"mrn://asset/project/sentry@eu/acme.checkout", "mrn://asset/cron-monitor/sentry@eu/acme.checkout.nightly-settlement",
	}, got, "the monitor of a project outside the run stays out")
	assert.Contains(t, edges(result), "mrn://asset/repository/github@corp/acme.checkout DEPENDS_ON mrn://asset/project/sentry@eu/acme.checkout")
	for _, r := range f.requests {
		assert.NotContains(t, r, "workflows")
	}
}

// Any read that fails fails the run: a denied list never reads as the removal of what it would have listed.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, path := range []string{"/organizations/acme/teams/", "/organizations/acme/projects/", "/organizations/acme/code-mappings/", "/organizations/acme/repos/", "/organizations/acme/monitors/", "/organizations/acme/workflows/", "/organizations/acme/detectors/"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.seedAccount()
			f.fail[path] = http.StatusForbidden
			_, err := f.source().Discover(context.Background(), f.config(map[string]any{"organizations": []any{"acme"}}))
			assert.Error(t, err)
		})
	}
}

func TestDiscoverMissingOrganization(t *testing.T) {
	f := newFake(t)
	f.seedAccount()
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"organizations": []any{"acme", "ghost"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ghost")
}

// A Connect to Sentry connection only works in a Marmot that exchanges it for a token; left alone, the plugin refuses before calling Sentry.
func TestConnectionWithoutToken(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "connection": "conn-grant"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.requests)

	f.seedAccount()
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "connection": "conn-grant", "token": fakeToken, "organizations": []any{"acme"}})
	require.NoError(t, err, "the token Marmot set from the connection is used")
}

func TestConnectionFieldIsHidden(t *testing.T) {
	spec := Meta().ConfigSpec
	i := slices.IndexFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == "connection" })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, spec[i].Sensitive)
	assert.True(t, spec[i].Hidden)
	j := slices.IndexFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == "token" })
	require.GreaterOrEqual(t, j, 0)
	assert.True(t, spec[j].Sensitive)
	require.NotNil(t, spec[j].ShowWhen)
	assert.Equal(t, &pluginsdk.ShowWhen{Field: "connection", Operator: pluginsdk.ShowWhenUnset}, spec[j].ShowWhen)
}

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"token": "x"})
	require.NoError(t, err)
	assert.Equal(t, "https://sentry.io", c.URL)
	assert.True(t, c.IncludeTeams && c.IncludeMonitors && c.IncludeAlerts && c.IncludeCodeMappings)

	c, err = loadConfig(pluginsdk.RawConfig{"token": "x", "url": "https://DE.sentry.io/api/0/", "include_alerts": false})
	require.NoError(t, err)
	assert.Equal(t, "https://de.sentry.io", c.URL)
	assert.False(t, c.IncludeAlerts)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"http":          {"url": "http://sentry.example.com"},
		"no host":       {"url": "https://"},
		"query":         {"url": "https://sentry.example.com/?x=1"},
		"bad org":       {"organizations": []any{"Acme Shop"}},
		"bad project":   {"projects": []any{"../x"}},
		"bad tool pair": {"tools": map[string]any{"projects": []any{"checkout"}}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(raw)
			assert.Error(t, err)
		})
	}
}

func TestRepositoryMRN(t *testing.T) {
	cases := []struct {
		name, provider, url string
		zones               map[string]string
		want                string
		ok                  bool
	}{
		{"github", "integrations:github", "https://github.com/acme/checkout", nil, "mrn://asset/repository/github/acme.checkout", true},
		{"github with .git", "integrations:github", "https://github.com/acme/checkout.git", nil, "mrn://asset/repository/github/acme.checkout", true},
		{"github zone", "integrations:github", "https://github.com/acme/checkout", map[string]string{"github.com": "corp"}, "mrn://asset/repository/github@corp/acme.checkout", true},
		{"github enterprise hint", "integrations:github_enterprise", "https://ghe.example.com/acme/checkout", nil, mrn.Asset("Repository", "GitHub", "acme", "checkout").WithHost("ghe.example.com").String(), true},
		{"github by host", "", "https://github.com/acme/checkout", nil, "mrn://asset/repository/github/acme.checkout", true},
		{"gitlab nested", "integrations:gitlab", "https://gitlab.com/acme/web/storefront", nil, mrn.Asset("Repository", "GitLab", "gitlab.com", "acme", "web", "storefront").String(), true},
		{"gitlab self-managed zone", "integrations:gitlab", "https://git.example.com:8443/acme/api", map[string]string{"git.example.com:8443": "onprem"}, mrn.Asset("Repository", "GitLab", "git.example.com:8443", "acme", "api").WithZone("onprem").String(), true},
		{"bitbucket", "integrations:bitbucket", "https://bitbucket.org/acme/batch", nil, "", false},
		{"github without repo", "integrations:github", "https://github.com/acme", nil, "", false},
		{"no url", "integrations:github", "", nil, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := repositoryMRN(c.provider, c.url, c.zones)
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestNextCursor(t *testing.T) {
	assert.Equal(t, "1:100:0", nextCursor(`<https://sentry.io/api/0/x/?&cursor=0:0:1>; rel="previous"; results="false"; cursor="0:0:1", <https://sentry.io/api/0/x/?&cursor=1:100:0>; rel="next"; results="true"; cursor="1:100:0"`))
	assert.Equal(t, "", nextCursor(`<https://sentry.io/api/0/x/>; rel="previous"; results="false"; cursor="0:0:1", <https://sentry.io/api/0/x/>; rel="next"; results="false"; cursor="0:100:0"`))
	assert.Equal(t, "", nextCursor(""))
}

func TestScheduleText(t *testing.T) {
	assert.Equal(t, "*/5 * * * *", scheduleText("*/5 * * * *"))
	assert.Equal(t, "1 day", scheduleText([]any{float64(1), "day"}))
	assert.Equal(t, "", scheduleText(nil))
}
