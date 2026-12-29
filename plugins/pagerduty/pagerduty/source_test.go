package pagerduty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.pages = 1
	s := &Source{baseURL: f.srv.URL}
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": testKey, "tags": []string{"pagerduty"}})
	require.NoError(t, err)

	assets := byMRN(result)
	assert.Len(t, assets, 9)

	svc := assets["mrn://asset/service/pagerduty/psvc001"]
	assert.Equal(t, "Service", svc.Type)
	assert.Equal(t, "Checkout API", *svc.Name)
	assert.Equal(t, "Public checkout endpoints", *svc.Description)
	assert.Equal(t, []string{"pagerduty"}, svc.Tags)
	assert.Equal(t, map[string]any{
		"service_id": "PSVC001", "enabled": true, "url": "https://example.pagerduty.com/service-directory/PSVC001",
		"created_at": "2025-03-01T10:00:00Z", "alert_creation": "create_alerts_and_incidents",
		"escalation_policy": "Payments on-call", "escalation_policy_id": "PEP0001", "urgency": "high",
		"acknowledgement_timeout": 1800, "teams": []string{"Payments"}, "owners": []string{"Payments"}, "owner": "Payments",
	}, svc.Metadata, "status and the last incident time move with incidents, so they stay out")
	require.Len(t, svc.ExternalLinks, 1)
	assert.Equal(t, "https://example.pagerduty.com/service-directory/PSVC001", svc.ExternalLinks[0].URL)

	db := assets["mrn://asset/service/pagerduty/psvc002"]
	assert.Nil(t, db.Description)
	assert.Equal(t, "use_support_hours", db.Metadata["urgency"])
	assert.Equal(t, 14400, db.Metadata["auto_resolve_timeout"])
	assert.NotContains(t, db.Metadata, "acknowledgement_timeout")
	assert.NotContains(t, db.Metadata, "owner", "two teams make no single owner")
	assert.Equal(t, []string{"Payments", "Platform"}, db.Metadata["owners"])

	in := assets["mrn://asset/integration/pagerduty/psvc001.pint001"]
	assert.Equal(t, "Integration", in.Type)
	assert.Equal(t, "Datadog", *in.Name)
	assert.Equal(t, "events_api_v2_inbound_integration", in.Metadata["integration_type"])
	assert.Equal(t, "Datadog", in.Metadata["vendor"])
	assert.Equal(t, "Checkout API", in.Metadata["service"])

	policy := assets["mrn://asset/escalation-policy/pagerduty/pep0001"]
	assert.Equal(t, "Escalation Policy", policy.Type)
	assert.Equal(t, []string{"Payments primary", "Ada Lovelace"}, policy.Metadata["targets"])
	assert.Equal(t, 2, policy.Metadata["levels"])
	assert.Equal(t, 2, policy.Metadata["num_loops"])

	sched := assets["mrn://asset/schedule/pagerduty/psched1"]
	assert.Equal(t, []string{"Ada Lovelace", "Grace Hopper"}, sched.Metadata["members"])
	assert.Equal(t, "Europe/London", sched.Metadata["time_zone"])

	biz := assets["mrn://asset/business-service/pagerduty/pbiz001"]
	assert.Equal(t, "Business Service", biz.Type)
	assert.Equal(t, "#store-ops", biz.Metadata["point_of_contact"])
	assert.Equal(t, "Payments", biz.Metadata["owner"])

	team := assets["mrn://asset/team/pagerduty/pteam02"]
	assert.Nil(t, team.Description)

	assert.ElementsMatch(t, []string{
		"mrn://asset/team/pagerduty/pteam01 -CONTAINS-> mrn://asset/escalation-policy/pagerduty/pep0001",
		"mrn://asset/team/pagerduty/pteam01 -CONTAINS-> mrn://asset/schedule/pagerduty/psched1",
		"mrn://asset/team/pagerduty/pteam01 -CONTAINS-> mrn://asset/service/pagerduty/psvc001",
		"mrn://asset/team/pagerduty/pteam01 -CONTAINS-> mrn://asset/service/pagerduty/psvc002",
		"mrn://asset/team/pagerduty/pteam02 -CONTAINS-> mrn://asset/service/pagerduty/psvc002",
		"mrn://asset/team/pagerduty/pteam01 -CONTAINS-> mrn://asset/business-service/pagerduty/pbiz001",
		"mrn://asset/integration/pagerduty/psvc001.pint001 -FEEDS-> mrn://asset/service/pagerduty/psvc001",
		"mrn://asset/integration/pagerduty/psvc002.pint002 -FEEDS-> mrn://asset/service/pagerduty/psvc002",
		"mrn://asset/service/pagerduty/psvc002 -DEPENDS_ON-> mrn://asset/service/pagerduty/psvc001",
		"mrn://asset/service/pagerduty/psvc001 -DEPENDS_ON-> mrn://asset/business-service/pagerduty/pbiz001",
	}, edges(result), "a dependency on a service outside the run is left out, and one seen from both ends is sent once")

	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, secret := range []string{"secret-routing-key", "secret-inbox", "Grace Hopper\",\"start"} {
		assert.NotContains(t, string(raw), secret)
	}
	assert.Len(t, f.reqs(http.MethodGet, "/teams"), 2, "two teams, one per page, the second saying there is no more")
	for _, r := range f.reqs(http.MethodGet, "/services") {
		assert.Contains(t, r.Query, "include%5B%5D=integrations")
		assert.Equal(t, "Token token="+testKey, r.Auth)
	}
}

func TestDiscoverIncludesOff(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"token": testKey, "include_business_services": false, "include_teams": false, "include_escalation_policies": false,
		"include_schedules": false, "include_integrations": false, "include_dependencies": false,
	})
	require.NoError(t, err)
	assert.Len(t, result.Assets, 2)
	assert.Empty(t, result.Lineage)
	assert.Empty(t, f.reqs(http.MethodGet, "/service_dependencies"))
	assert.Len(t, f.reqs(http.MethodGet, "/teams"), 1, "read to tell what is private, though not catalogued")
	assert.NotContains(t, f.reqs(http.MethodGet, "/services")[0].Query, "include")
}

func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, path := range []string{"/service_dependencies/technical_services/PSVC002", "/schedules", "/business_services"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = http.StatusForbidden
			s := &Source{baseURL: f.srv.URL}
			_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": testKey})
			require.Error(t, err, "R-PLUGIN-8: a denied read fails the run")
			assert.Contains(t, err.Error(), "403")
			assert.NotContains(t, err.Error(), testKey)
		})
	}
}

func TestConnection(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": testOAuth, "connection": "conn_abc"})
	require.NoError(t, err, "connected, Marmot sets the token to an OAuth access token")
	for _, r := range f.requests {
		assert.Equal(t, "Bearer "+testOAuth, r.Auth)
	}

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_abc"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{})
	assert.ErrorContains(t, err, "no PagerDuty API key")

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"token": "wrong-secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestValidate(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"token": testKey, "include_teams": false})
	require.NoError(t, err)
	assert.Equal(t, regionUS, config.Region)
	assert.True(t, config.IncludeSchedules, "R-PLUGIN-3: an absent include is on")
	assert.False(t, config.IncludeTeams)
	assert.Equal(t, usBaseURL, (&Source{}).apiBase(config))

	config, err = loadConfig(pluginsdk.RawConfig{"token": testKey, "region": "eu"})
	require.NoError(t, err)
	assert.Equal(t, euBaseURL, (&Source{}).apiBase(config))

	s := &Source{}
	for name, raw := range map[string]pluginsdk.RawConfig{
		"region":     {"token": testKey, "region": "ap"},
		"service id": {"token": testKey, "tools": map[string]any{"services": []string{"not an id"}}},
		"from email": {"token": testKey, "tools": map[string]any{"from_email": "bot@example.com\r\nX-Evil: 1"}},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
	_, err = s.Validate(pluginsdk.RawConfig{"token": testKey, "tools": map[string]any{"services": []string{"PSVC001"}, "from_email": testFrom}})
	assert.NoError(t, err)
}

func TestConfigSpec(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	assert.True(t, fields["connection"].Sensitive)
	assert.True(t, fields["token"].Sensitive)
	require.NotNil(t, fields["token"].ShowWhen)
	assert.Equal(t, pluginsdk.ShowWhenUnset, fields["token"].ShowWhen.Operator)
	assert.Equal(t, "Discovery", fields["include_schedules"].Group)
	assert.Equal(t, "Tools", fields["tools"].Group)
	assert.Equal(t, "Advanced", fields["zone"].Group)
	assert.NoError(t, pluginsdk.ValidateConfigSpec(Meta().ConfigSpec))
}

func TestClientRetriesRateLimit(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Ratelimit-Reset", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"teams":[],"more":false}`))
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testKey, "test")
	var waited time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	var out map[string]any
	require.NoError(t, c.get(context.Background(), "/teams", nil, &out))
	assert.Equal(t, 2, calls)
	assert.Equal(t, 3*time.Second, waited)

	// A write is never retried, and needs an acting user.
	err := c.write(context.Background(), http.MethodPut, "/incidents/X", map[string]any{}, nil)
	assert.ErrorContains(t, err, "no acting user")
}

func TestClientRefusesUnreadableList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"teams":[],"more":true}`))
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testKey, "test")
	err := c.list(context.Background(), "/teams", "teams", nil, func(json.RawMessage) error { return nil })
	assert.ErrorContains(t, err, "empty page")
}

func TestMetaAndManifests(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	assert.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	assert.False(t, strings.Contains(m.Description, "."), "a description is one plain sentence without a full stop")
}
