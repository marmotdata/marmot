package ga4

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

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"bigquery_projects": map[string]any{"987654321012": "kelp-analytics"},
		"bigquery_zone":     "warehouse",
		"tags":              []any{"ga"},
	}
}

func byMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	out := make([]string, 0, len(r.Lineage))
	for _, e := range r.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscoverCataloguesAccountPropertiesAndTheirConfiguration(t *testing.T) {
	f := seededFake(t)
	s := serve(t, f)
	res, err := s.Discover(context.Background(), baseConfig())
	require.NoError(t, err)

	assets := byMRN(res)
	const (
		account  = "mrn://asset/account/google-analytics/100"
		property = "mrn://asset/property/google-analytics/2001"
		sub      = "mrn://asset/property/google-analytics/2002"
		stream   = "mrn://asset/data-stream/google-analytics/2001.3001"
		purchase = "mrn://asset/event-type/google-analytics/2001.purchase"
		signUp   = "mrn://asset/event-type/google-analytics/2001.sign_up"
		buyers   = "mrn://asset/cohort/google-analytics/2001.41"
		readers  = "mrn://asset/cohort/google-analytics/2001.42"
		dataset  = "mrn://asset/dataset/bigquery@warehouse/kelp-analytics.analytics_2001"
	)
	keys := make([]string, 0, len(assets))
	for k := range assets {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{account, property, sub, stream, purchase, signUp, buyers, readers}, keys)

	acct := assets[account]
	assert.Equal(t, "Kelp Ltd", *acct.Name)
	assert.Equal(t, accountType, acct.Type)
	assert.Equal(t, []string{provider}, acct.Providers)
	assert.Equal(t, []string{"ga"}, []string(acct.Tags))
	assert.Equal(t, map[string]any{"account_id": "100", "region_code": "GB", "create_time": "2023-01-10T09:00:00Z"}, acct.Metadata)

	p := assets[property]
	assert.Equal(t, "Kelp web", *p.Name)
	assert.Equal(t, map[string]any{
		"property_id": "2001", "account_id": "100", "property_type": "ordinary", "time_zone": "Europe/London", "currency_code": "GBP",
		"industry_category": "SHOPPING", "service_level": "GOOGLE_ANALYTICS_STANDARD", "create_time": "2023-01-11T10:00:00Z",
		"firebase_project": "555000111", "google_ads_customer_ids": []string{"1234567890", "9876543210"},
		"bigquery_project_number": "987654321012", "bigquery_project": "kelp-analytics", "bigquery_dataset": "analytics_2001",
		"bigquery_dataset_location": "EU", "bigquery_daily_export": true, "bigquery_fresh_daily_export": false, "bigquery_streaming_export": true,
	}, p.Metadata)
	cols, ok := p.Schema["columns"]
	require.True(t, ok, "columns are stored as JSON")
	assert.JSONEq(t, `[
		{"column_name":"article_id","data_type":"string","display_name":"Article","kind":"dimension","scope":"EVENT"},
		{"column_name":"plan_tier","data_type":"string","description":"Subscription plan of the visitor","display_name":"Plan tier","kind":"dimension","scope":"USER","disallow_ads_personalization":true},
		{"column_name":"basket_value","data_type":"number","description":"Value of the basket at checkout","display_name":"Basket value","kind":"metric","scope":"EVENT","measurement_unit":"CURRENCY","restricted_metric_types":["REVENUE_DATA"]}
	]`, cols)

	sp := assets[sub]
	assert.Equal(t, map[string]any{
		"property_id": "2002", "account_id": "100", "property_type": "subproperty", "parent_property_id": "2001",
		"time_zone": "Europe/Paris", "currency_code": "EUR", "service_level": "GOOGLE_ANALYTICS_360", "create_time": "2024-05-01T00:00:00Z",
	}, sp.Metadata)
	assert.Nil(t, sp.Schema)

	assert.Equal(t, map[string]any{"stream_id": "3001", "property_id": "2001", "stream_type": "web", "measurement_id": "G-KELP12345", "default_uri": "https://kelp.example", "create_time": "2023-01-11T10:05:00Z"}, assets[stream].Metadata)
	assert.Equal(t, "kelp.example", *assets[stream].Name)

	assert.Equal(t, eventTypeType, assets[signUp].Type)
	assert.Equal(t, map[string]any{"property_id": "2001", "event_name": "sign_up", "key_event_id": "12", "custom": true, "counting_method": "ONCE_PER_SESSION", "create_time": "2023-02-01T00:00:00Z", "default_value": float64(5), "default_currency": "GBP"}, assets[signUp].Metadata)
	assert.Equal(t, map[string]any{"property_id": "2001", "event_name": "purchase", "key_event_id": "11", "custom": false, "counting_method": "ONCE_PER_EVENT", "create_time": "2023-01-11T10:00:00Z"}, assets[purchase].Metadata)

	assert.Equal(t, cohortType, assets[readers].Type)
	assert.Equal(t, "Read three articles in a week", *assets[readers].Description)
	assert.Equal(t, map[string]any{"audience_id": "42", "property_id": "2001", "ads_personalization_enabled": false, "membership_duration_days": int64(30), "exclusion_duration_mode": "EXCLUDE_TEMPORARILY", "trigger_event": "engaged_reader", "create_time": "2024-02-02T00:00:00Z"}, assets[readers].Metadata)

	assert.ElementsMatch(t, []string{
		account + " CONTAINS " + property,
		account + " CONTAINS " + sub,
		property + " PRODUCES " + dataset,
		property + " CONTAINS " + stream,
		property + " CONTAINS " + purchase,
		property + " CONTAINS " + signUp,
		property + " CONTAINS " + buyers,
		property + " CONTAINS " + readers,
	}, edges(res))

	// Nothing a trap holds reaches the result, and no forbidden endpoint was called.
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), trapEmail)
	assert.NotContains(t, string(raw), trapSecret)
	assert.NotContains(t, string(raw), "debug_ping")
	assertNothingForbidden(t, f)

	// Every call asks only for the fields it keeps, and the property list covers subproperties.
	assert.Equal(t, []string{"ancestor:accounts/100"}, f.query("/v1beta/properties")["filter"])
	assert.Equal(t, []string{string(adsLinkFields)}, f.query("/v1beta/properties/2001/googleAdsLinks")["fields"])
	assert.NotContains(t, string(adsLinkFields), "creatorEmailAddress")
	assert.NotContains(t, string(audiencesFields), "filterClauses")
	assert.Equal(t, []string{"200"}, f.query("/v1beta/accounts")["pageSize"])
}

func TestDiscoverIsDeterministic(t *testing.T) {
	first, err := serve(t, seededFake(t)).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	second, err := serve(t, seededFake(t)).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assert.Equal(t, first, second)
}

func TestDiscoverReadsOnlyTheConfiguredAccountAndProperty(t *testing.T) {
	f := seededFake(t)
	cfg := baseConfig()
	cfg["account_ids"] = []any{"accounts/100"}
	cfg["property_ids"] = []any{"2002"}
	res, err := serve(t, f).Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, res.Assets, 2)
	assert.NotContains(t, f.paths(), "/v1beta/accounts")
	assert.Contains(t, f.paths(), "/v1beta/accounts/100")
	for _, p := range f.paths() {
		assert.NotContains(t, p, "properties/2001/", "property 2001 is not configured")
	}
}

func TestDiscoverFailsWhenAConfiguredPropertyIsMissing(t *testing.T) {
	cfg := baseConfig()
	cfg["property_ids"] = []any{"9999"}
	_, err := serve(t, seededFake(t)).Discover(context.Background(), cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "property 9999")
}

// A denied read fails the run instead of sending the property without what it could not read (R-PLUGIN-8).
func TestDiscoverFailsOnAnyDeniedRead(t *testing.T) {
	for _, path := range []string{
		"/v1beta/accounts",
		"/v1beta/properties",
		"/v1beta/properties/2001/customDimensions",
		"/v1beta/properties/2001/customMetrics",
		"/v1beta/properties/2001/dataStreams",
		"/v1beta/properties/2001/keyEvents",
		"/v1beta/properties/2001/firebaseLinks",
		"/v1beta/properties/2001/googleAdsLinks",
		"/v1alpha/properties/2001/audiences",
		"/v1alpha/properties/2001/bigQueryLinks",
	} {
		t.Run(path, func(t *testing.T) {
			f := seededFake(t)
			f.status[path] = http.StatusForbidden
			_, err := serve(t, f).Discover(context.Background(), baseConfig())
			require.Error(t, err)
		})
	}
}

func TestDiscoverSkipsTurnedOffReads(t *testing.T) {
	f := seededFake(t)
	cfg := baseConfig()
	cfg["include_audiences"] = false
	cfg["include_bigquery_links"] = false
	cfg["include_product_links"] = false
	res, err := serve(t, f).Discover(context.Background(), cfg)
	require.NoError(t, err)
	for _, p := range f.paths() {
		for _, off := range []string{"audiences", "bigQueryLinks", "firebaseLinks", "googleAdsLinks"} {
			assert.NotContains(t, p, off)
		}
	}
	for _, a := range res.Assets {
		assert.NotEqual(t, cohortType, a.Type)
		for k := range a.Metadata {
			assert.False(t, strings.HasPrefix(k, "bigquery_") || strings.HasPrefix(k, "firebase") || strings.HasPrefix(k, "google_ads"), k)
		}
	}
	for _, e := range res.Lineage {
		assert.NotEqual(t, producesEdge, e.Type)
	}
}

func TestBigQueryLinkToAnUnmappedProjectDrawsNoLineage(t *testing.T) {
	cfg := baseConfig()
	delete(cfg, "bigquery_projects")
	res, err := serve(t, seededFake(t)).Discover(context.Background(), cfg)
	require.NoError(t, err)
	for _, e := range res.Lineage {
		assert.NotEqual(t, producesEdge, e.Type)
	}
	p := byMRN(res)["mrn://asset/property/google-analytics/2001"]
	assert.Equal(t, "987654321012", p.Metadata["bigquery_project_number"])
	assert.NotContains(t, p.Metadata, "bigquery_project")
	assert.Equal(t, "analytics_2001", p.Metadata["bigquery_dataset"])
}

func TestKeyEventNamesThatFoldTogetherGetDistinctMRNs(t *testing.T) {
	got := eventMRNs(pluginsdk.BaseConfig{}, "1", []string{"Sign_Up", "sign_up", "purchase"})
	assert.Equal(t, "mrn://asset/event-type/google-analytics/1.purchase", got["purchase"])
	assert.NotEqual(t, got["Sign_Up"], got["sign_up"])
	assert.Contains(t, got["Sign_Up"], "~")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name string
		cfg  pluginsdk.RawConfig
		err  string
	}{
		{name: "empty uses default credentials", cfg: pluginsdk.RawConfig{}},
		{name: "prefixed ids", cfg: pluginsdk.RawConfig{"account_ids": []any{"accounts/1"}, "property_ids": []any{" properties/2 "}}},
		{name: "non-numeric account", cfg: pluginsdk.RawConfig{"account_ids": []any{"kelp"}}, err: "account_ids"},
		{name: "non-numeric property", cfg: pluginsdk.RawConfig{"property_ids": []any{"G-123"}}, err: "property_ids"},
		{name: "project id as key", cfg: pluginsdk.RawConfig{"bigquery_projects": map[string]any{"kelp-analytics": "kelp-analytics"}}, err: "bigquery_projects"},
		{name: "empty project id", cfg: pluginsdk.RawConfig{"bigquery_projects": map[string]any{"123": " "}}, err: "bigquery_projects"},
		{name: "federation with key", cfg: pluginsdk.RawConfig{"credentials": map[string]any{"credentials_json": "{}", "workload_identity_provider": "projects/1/locations/global/workloadIdentityPools/p/providers/m"}}, err: "provider"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Validate(tc.cfg)
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}

func TestBoolDefaultsAreOnUnlessSetOff(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{})
	require.NoError(t, err)
	assert.True(t, c.IncludeAudiences)
	assert.True(t, c.IncludeBigQueryLinks)
	assert.True(t, c.IncludeProductLinks)
	c, err = loadConfig(pluginsdk.RawConfig{"include_audiences": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeAudiences)
	assert.True(t, c.IncludeBigQueryLinks)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "ga4", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.Equal(t, pluginsdk.IdentityScopeAccount, m.IdentityScope)
	assert.Len(t, m.AssetSchemas, 5)
	own := map[string]bool{"account_ids": true, "property_ids": true, "include_audiences": true, "include_bigquery_links": true, "include_product_links": true, "bigquery_projects": true, "bigquery_zone": true}
	seen := 0
	for _, f := range m.ConfigSpec {
		if own[f.Name] {
			seen++
			assert.NotEmpty(t, f.Description, f.Name)
			assert.NotEmpty(t, f.Label, f.Name)
		}
	}
	assert.Equal(t, len(own), seen)
}
