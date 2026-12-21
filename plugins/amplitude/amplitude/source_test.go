package amplitude

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	projectMRN   = "mrn://asset/project/amplitude/424242"
	signUpMRN    = "mrn://asset/event-type/amplitude/424242.sign-up"
	checkoutMRN  = "mrn://asset/event-type/amplitude/424242.checkout-completed"
	songMRN      = "mrn://asset/event-type/amplitude/424242.song-played"
	userPropsMRN = "mrn://asset/user-properties/amplitude/424242"
	chartA1MRN   = "mrn://asset/chart/amplitude/424242.ch-a1"
	chartB2MRN   = "mrn://asset/chart/amplitude/424242.ch-b2"
	chartD4MRN   = "mrn://asset/chart/amplitude/424242.ch-d4"
	cohort1MRN   = "mrn://asset/cohort/amplitude/424242.coh1"
	cohort2MRN   = "mrn://asset/cohort/amplitude/424242.coh2"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func columns(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func TestDiscoverCataloguesTheProject(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	assets := byMRN(res)
	mrns := make([]string, 0, len(assets))
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{projectMRN, signUpMRN, checkoutMRN, songMRN, userPropsMRN, chartA1MRN, chartB2MRN, chartD4MRN, cohort1MRN, cohort2MRN}, mrns)

	assert.ElementsMatch(t, []string{
		checkoutMRN + " -DEPENDS_ON-> " + chartB2MRN,
		projectMRN + " -CONTAINS-> " + chartA1MRN,
		projectMRN + " -CONTAINS-> " + chartB2MRN,
		projectMRN + " -CONTAINS-> " + chartD4MRN,
		projectMRN + " -CONTAINS-> " + cohort1MRN,
		projectMRN + " -CONTAINS-> " + cohort2MRN,
		projectMRN + " -CONTAINS-> " + checkoutMRN,
		projectMRN + " -CONTAINS-> " + signUpMRN,
		projectMRN + " -CONTAINS-> " + songMRN,
		projectMRN + " -CONTAINS-> " + userPropsMRN,
		signUpMRN + " -DEPENDS_ON-> " + chartA1MRN,
		signUpMRN + " -DEPENDS_ON-> " + chartB2MRN,
		signUpMRN + " -DEPENDS_ON-> " + cohort1MRN,
		songMRN + " -DEPENDS_ON-> " + chartD4MRN,
		songMRN + " -DEPENDS_ON-> " + cohort2MRN,
	}, edges(res))

	project := assets[projectMRN]
	assert.Equal(t, "Kelp web", *project.Name)
	assert.Equal(t, map[string]any{"project_id": "424242", "region": "us"}, project.Metadata)
	assert.Equal(t, []string{"e2e"}, project.Tags)

	signUp := assets[signUpMRN]
	assert.Equal(t, "Event Type", signUp.Type)
	assert.Equal(t, "Sign Up", *signUp.Name)
	assert.Equal(t, "A visitor creates an account.", *signUp.Description)
	assert.Equal(t, []string{"e2e", "growth"}, signUp.Tags)
	assert.Equal(t, map[string]any{"project_id": "424242", "event_type": "Sign Up", "display_name": "Signed up", "category": "Onboarding", "active": true, "hidden": false, "owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"}}, signUp.Metadata)
	assert.Equal(t, []map[string]any{
		{"column_name": "email", "data_type": "string", "is_nullable": true, "pii": true},
		{"column_name": "plan", "data_type": "string", "is_nullable": false, "description": "Plan chosen at sign-up.", "enum_values": []any{"Free", "Standard", "Premium"}},
		{"column_name": "referrer", "data_type": "any", "is_nullable": true, "pattern": "^https?://", "hidden": true},
	}, columns(t, signUp))

	checkout := assets[checkoutMRN]
	assert.NotContains(t, checkout.Metadata, "owner", "an owner given as an email address is dropped")
	cols := columns(t, checkout)
	require.Len(t, cols, 4)
	assert.Equal(t, []any{"REVENUE"}, cols[0]["classifications"])
	assert.Len(t, cols[1]["enum_values"], maxEnumValues)
	assert.Equal(t, true, cols[2]["is_array"])
	assert.Equal(t, "userPhone", cols[3]["column_name"])
	assert.Equal(t, true, cols[3]["pii"])

	song := assets[songMRN]
	assert.Nil(t, song.Description)
	assert.Empty(t, song.Schema, "an event with no planned properties has no schema")
	assert.Equal(t, map[string]any{"project_id": "424242", "event_type": "Song Played", "active": false, "hidden": true}, song.Metadata)

	props := columns(t, assets[userPropsMRN])
	assert.Equal(t, []map[string]any{
		{"column_name": "device_id", "data_type": "any", "is_nullable": true, "classifications": []any{"PII"}, "pii": true},
		{"column_name": "gp:ip_address", "data_type": "string", "is_nullable": true, "pii": true},
		{"column_name": "gp:plan", "data_type": "string", "is_nullable": true, "description": "Current plan.", "enum_values": []any{"Free", "Standard", "Premium"}},
		{"column_name": "location_lat", "data_type": "any", "is_nullable": true},
	}, props)

	a1 := assets[chartA1MRN]
	assert.Equal(t, "Weekly sign-ups", *a1.Name)
	assert.Equal(t, map[string]any{"chart_id": "ch-a1", "project_id": "424242", "chart_type": "event_segmentation", "url": "https://app.amplitude.com/analytics/kelp/chart/ch-a1", "created_at": "2026-03-02T10:00:00Z", "events": []string{"Sign Up"}, "owner": "ada", "owners": []string{"ada"}}, a1.Metadata)
	assert.Equal(t, []string{"Checkout Completed", "Sign Up"}, assets[chartB2MRN].Metadata["events"])
	assert.NotContains(t, assets[chartB2MRN].Metadata, "owner")
	assert.Equal(t, []string{"Song Played", "Unplanned Event"}, assets[chartD4MRN].Metadata["events"])

	c1 := assets[cohort1MRN]
	assert.Equal(t, map[string]any{"cohort_id": "coh1", "project_id": "424242", "published": true, "cohort_type": "UNIQUES", "definition_summary": `performed "Sign Up" >= 1 times in the last 30 days and user property condition`, "events": []string{"Sign Up"}, "created_at": "2023-03-21T22:21:28Z"}, c1.Metadata)
	c2 := assets[cohort2MRN]
	assert.Equal(t, `not (performed "Song Played" >= 5 times in the last 7 days or performed any active event >= 1 times in the last 7 days)`, c2.Metadata["definition_summary"])
	assert.Equal(t, []string{"ada"}, c2.Metadata["owners"])

	assert.ElementsMatch(t, []pluginsdk.Statistic{{AssetMRN: cohort1MRN, MetricName: "size", Value: 111}, {AssetMRN: cohort2MRN, MetricName: "size", Value: 42}}, res.Statistics)
}

func TestDiscoverKeepsPeopleDataOut(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range traps {
		assert.NotContains(t, string(raw), trap)
	}
	for _, p := range f.paths() {
		assert.NotContains(t, p, "/api/2/user", "user search and activity are never called")
		assert.NotContains(t, p, "/query", "chart results are never read")
		assert.NotContains(t, p, "/api/5/cohorts", "cohorts are never downloaded")
		assert.NotContains(t, p, "includeSyncInfo")
	}
}

func TestDiscoverRequestsEachEventsPropertiesByName(t *testing.T) {
	f := newFake(t)
	discover(t, f, nil)
	var got []string
	for _, p := range f.paths() {
		if strings.HasPrefix(p, "GET /api/2/taxonomy/event-property") {
			got = append(got, p)
		}
	}
	assert.Equal(t, []string{
		"GET /api/2/taxonomy/event-property event_type=Checkout+Completed",
		"GET /api/2/taxonomy/event-property event_type=Sign+Up",
		"GET /api/2/taxonomy/event-property event_type=Song+Played",
	}, got)
}

func TestDiscoverSkipsWhatIsTurnedOff(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"access_token": "", "include_event_properties": false, "include_user_properties": false, "include_cohorts": false})
	assets := byMRN(res)
	assert.Len(t, assets, 4)
	assert.Empty(t, assets[signUpMRN].Schema)
	for _, p := range f.paths() {
		assert.NotContains(t, p, "event-property")
		assert.NotContains(t, p, "user-property")
		assert.NotContains(t, p, "cohorts")
		assert.NotContains(t, p, "/v1/")
	}

	f = newFake(t)
	res = discover(t, f, map[string]any{"include_charts": false})
	assert.Len(t, res.Assets, 7)
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"GET /api/2/taxonomy/event", "GET /api/2/taxonomy/event-property", "GET /api/2/taxonomy/user-property", "GET /api/3/cohorts", "GET /v1/projects/424242/charts", "GET /v1/projects/424242/charts/ch-a1"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.override[path] = func(w http.ResponseWriter) {
				writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "errors": []any{map[string]any{"message": "Forbidden"}}, "detail": "Forbidden"})
			}
			_, err := f.source().Discover(context.Background(), f.config(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}

	f := newFake(t)
	f.override["GET /api/2/taxonomy/event"] = func(w http.ResponseWriter) {
		writeJSON(w, 200, map[string]any{"success": false, "errors": []any{map[string]any{"message": "Not found"}}})
	}
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Not found")
}

func TestDiscoverRetriesARateLimit(t *testing.T) {
	f := newFake(t)
	calls := 0
	f.override["GET /api/2/taxonomy/user-property"] = func(w http.ResponseWriter) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "2")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"success": false})
			return
		}
		writeJSON(w, 200, map[string]any{"success": true, "data": userPropertiesFixture()})
	}
	res := discover(t, f, nil)
	assert.Equal(t, 2, calls)
	assert.Contains(t, byMRN(res), userPropsMRN)

	f = newFake(t)
	f.override["GET /api/3/cohorts"] = func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{})
	}
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate limited")
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	first, err := json.Marshal(discover(t, f, nil))
	require.NoError(t, err)
	second, err := json.Marshal(discover(t, f, nil))
	require.NoError(t, err)
	assert.JSONEq(t, string(first), string(second))
}

func TestLoadConfig(t *testing.T) {
	base := func() pluginsdk.RawConfig {
		return pluginsdk.RawConfig{"project_id": "123", "api_key": "k", "secret_key": "s"}
	}
	c, err := loadConfig(base())
	require.NoError(t, err)
	assert.Equal(t, "us", c.Region)
	assert.True(t, c.IncludeEventProperties && c.IncludeUserProperties && c.IncludeCharts && c.IncludeCohorts)

	raw := base()
	raw["region"] = "EU"
	raw["include_cohorts"] = false
	c, err = loadConfig(raw)
	require.NoError(t, err)
	assert.Equal(t, "eu", c.Region)
	assert.False(t, c.IncludeCohorts)

	for name, change := range map[string]func(pluginsdk.RawConfig){
		"bad region":         func(r pluginsdk.RawConfig) { r["region"] = "apac" },
		"project not number": func(r pluginsdk.RawConfig) { r["project_id"] = "../424242" },
		"no secret":          func(r pluginsdk.RawConfig) { delete(r, "secret_key") },
		"no api key":         func(r pluginsdk.RawConfig) { delete(r, "api_key") },
		"no project":         func(r pluginsdk.RawConfig) { delete(r, "project_id") },
	} {
		t.Run(name, func(t *testing.T) {
			r := base()
			change(r)
			_, err := loadConfig(r)
			assert.Error(t, err)
		})
	}
}

func TestEUHosts(t *testing.T) {
	c, err := (&Source{}).client(context.Background(), &Config{Region: "eu"})
	require.NoError(t, err)
	assert.Equal(t, "https://analytics.eu.amplitude.com", c.analytics.String())
	assert.Equal(t, "https://developer-api.eu.amplitude.com", c.developer.String())
}

func TestEventMRNsSeparateNamesThatFoldTogether(t *testing.T) {
	got := eventMRNs(pluginsdk.BaseConfig{}, "1", []string{"Sign Up", "sign up", "Play"})
	assert.Equal(t, "mrn://asset/event-type/amplitude/1.play", got["Play"])
	assert.NotEqual(t, got["Sign Up"], got["sign up"])
	assert.True(t, strings.HasPrefix(got["Sign Up"], "mrn://asset/event-type/amplitude/1.sign-up~"))
	again := eventMRNs(pluginsdk.BaseConfig{}, "1", []string{"sign up", "Play", "Sign Up"})
	assert.Equal(t, got, again)
}

func TestLooksPersonal(t *testing.T) {
	for name, want := range map[string]bool{
		"email": true, "user_email": true, "userEmail": true, "E-Mail": true, "gp:email_address": true, "emailAddress": true,
		"phone": true, "phone_number": true, "mobileNumber": true, "$ip": true, "ip_address": true, "ipAddress": true, "IPAddress": true,
		"plan": false, "zip": false, "shipping": false, "mailing_list": false, "description": false, "tip_amount": false,
	} {
		assert.Equal(t, want, looksPersonal(name), name)
	}
}

func TestDefinitionEventsReadsAnyShape(t *testing.T) {
	assert.Equal(t, []string{"A", "B"}, definitionEvents(json.RawMessage(`{"x":[{"event_type":"B"},{"nested":{"event_type":"A"}},{"event_type":"_active"},{"event_type":"A"}]}`)))
	assert.Empty(t, definitionEvents(nil))
	assert.Empty(t, definitionEvents(json.RawMessage(`not json`)))
}
