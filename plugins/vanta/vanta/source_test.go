package vanta

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(assetType, id string) string {
	return (&Config{}).AssetMRN(assetType, provider, testOrg, id)
}

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	assets := byMRN(t, r)
	require.Len(t, assets, 10)

	fw := assets[mrnOf(frameworkType, "soc2")]
	assert.Equal(t, "SOC 2", *fw.Name)
	assert.Equal(t, "AICPA framework.", *fw.Description)
	assert.Equal(t, map[string]any{"framework_id": "soc2", "shorthand_name": "SOC 2", "status": "ACTIVE", "active_variants": []string{"Security"}}, fw.Metadata)
	assert.NotContains(t, assets, mrnOf(frameworkType, "iso27001"), "a framework outside the program is left out")

	enc := assets[mrnOf(controlType, "ctl-enc")]
	assert.Equal(t, "mrn://asset/control/vanta/"+testOrg+".ctl-enc", *enc.MRN)
	assert.Equal(t, "Data encryption utilized", *enc.Name)
	assert.Equal(t, map[string]any{"control_id": "ctl-enc", "text_closed_reason": closedReason, "external_id": "CRY-104", "source": "Vanta", "domains": []string{"CRYPTOGRAPHIC_PROTECTIONS"},
		"frameworks": []string{"SOC 2"}, "role": "CONTROLLER", "owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"}}, enc.Metadata)
	assert.Equal(t, []string{"vanta"}, enc.Tags)
	access := assets[mrnOf(controlType, "ctl-access")]
	assert.Equal(t, map[string]any{"control_id": "ctl-access", "source": "Custom", "domains": []string{"CRYPTOGRAPHIC_PROTECTIONS"}, "frameworks": []string{"SOC 2"},
		"created_at": "2026-01-02T00:00:00.000Z", "updated_at": "2026-02-02T00:00:00.000Z"}, access.Metadata)

	failing := assets[mrnOf(testType, "access-reviewed")]
	assert.Equal(t, "Verifies Access reviewed quarterly.", *failing.Description)
	assert.Equal(t, map[string]any{"test_id": "access-reviewed", "text_closed_reason": closedReason, "status": "NEEDS_ATTENTION", "category": "Account security", "integrations": []string{"aws", "okta"},
		"version": "1.2", "latest_flip_date": "2026-12-01T00:00:00.000Z", "owner": "Grace Hopper", "owners": []string{"Grace Hopper"}}, failing.Metadata)
	assert.NotContains(t, assets, mrnOf(testType, "old-test"), "a deactivated test is left out")

	pol := assets[mrnOf(policyType, "code-of-conduct")]
	assert.Equal(t, map[string]any{"policy_id": "code-of-conduct", "status": "OK", "approved_at": "2026-01-15T10:30:00.000Z", "latest_version_status": "APPROVED",
		"latest_approved_version_id": "65f1a8b2", "url": "https://app.vanta.com/c/acme/doc/Policy-en1"}, pol.Metadata)
	require.Len(t, pol.ExternalLinks, 1)
	assert.Equal(t, "https://app.vanta.com/c/acme/doc/Policy-en1", pol.ExternalLinks[0].URL)
	draft := assets[mrnOf(policyType, "draft-policy")]
	assert.Nil(t, draft.Description)
	assert.Equal(t, map[string]any{"policy_id": "draft-policy", "status": "NEEDS_REMEDIATION", "latest_version_status": "DRAFT"}, draft.Metadata)

	s3 := assets[mrnOf(vendorType, "v-s3")]
	assert.Equal(t, "Cloud hosting", *s3.Description)
	assert.Equal(t, map[string]any{"vendor_id": "v-s3", "website_url": "https://amazons3.example/", "status": "MANAGED", "inherent_risk_level": "HIGH",
		"residual_risk_level": "MEDIUM", "decision": "APPROVED", "headquarters": "USA", "last_security_review": "2026-01-01T00:00:00.000Z",
		"next_security_review_due": "2027-01-01T00:00:00.000Z", "parent_vendor": "Amazon"}, s3.Metadata)
	assert.NotContains(t, assets, mrnOf(vendorType, "v-old"), "an archived vendor is left out")

	aws := assets[mrnOf(integrationType, "aws")]
	assert.Equal(t, map[string]any{"integration_id": "aws", "connections": 2, "disabled_connections": 1, "resource_kinds": []string{"AwsAccount", "S3Bucket"}}, aws.Metadata)

	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: mrnOf(frameworkType, "soc2"), Target: mrnOf(controlType, "ctl-enc"), Type: "CONTAINS"},
		{Source: mrnOf(frameworkType, "soc2"), Target: mrnOf(controlType, "ctl-access"), Type: "CONTAINS"},
		{Source: mrnOf(testType, "aws-encryption"), Target: mrnOf(controlType, "ctl-enc"), Type: "REFERENCES"},
		{Source: mrnOf(testType, "access-reviewed"), Target: mrnOf(controlType, "ctl-access"), Type: "REFERENCES"},
		{Source: mrnOf(testType, "aws-encryption"), Target: mrnOf(integrationType, "aws"), Type: "DEPENDS_ON"},
		{Source: mrnOf(testType, "access-reviewed"), Target: mrnOf(integrationType, "aws"), Type: "DEPENDS_ON"},
		{Source: mrnOf(vendorType, "v-aws"), Target: mrnOf(vendorType, "v-s3"), Type: "CONTAINS"},
	}, r.Lineage)

	docs := map[string]string{}
	for _, d := range r.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, map[string]string{
		mrnOf(controlType, "ctl-enc"):      "## Implementation\n\nEncryption is enforced\n\n for data at rest.",
		mrnOf(testType, "aws-encryption"):  "## When it fails\n\nSome resources fail.\n\n## How to fix it\n\nFix them.",
		mrnOf(testType, "access-reviewed"): "## When it fails\n\nSome resources fail.\n\n## How to fix it\n\nFix them.",
	}, docs)

	stats := map[string]float64{}
	for _, s := range r.Statistics {
		assert.Equal(t, mrnOf(frameworkType, "soc2"), s.AssetMRN)
		stats[s.MetricName] = s.Value
	}
	assert.Equal(t, map[string]float64{metricControlsCompleted: 43, metricControlsTotal: 86, metricCompletion: 50, metricTestsPassing: 21, metricTestsTotal: 46,
		metricDocumentsPassing: 7, metricDocumentsTotal: 16}, stats)

	// Privacy: nothing about people, vendors' contacts or contracts, or custom fields reaches the result.
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{"@acme.example", "@vendor.example", "John Doe", "secret notes", "custom-field-value", "1000000", "O_AUTH", "123456789012", "cloudMonitoring"} {
		assert.NotContains(t, string(raw), trap)
	}
	assert.NotContains(t, f.paths(), "/v1/people")
	assert.Len(t, f.calls(http.MethodPost, "/oauth/token"), 1, "one token serves the whole run")
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"include_owners": false, "link_tests": false, "include_deactivated_tests": true, "include_archived_vendors": true,
		"include_policies": false, "include_integrations": false,
	}))
	require.NoError(t, err)
	assets := byMRN(t, r)
	assert.Len(t, assets, 9, "a framework, two controls, three tests and three vendors")
	assert.NotContains(t, assets[mrnOf(controlType, "ctl-enc")].Metadata, "owner")
	assert.Contains(t, assets, mrnOf(testType, "old-test"))
	assert.Contains(t, assets, mrnOf(vendorType, "v-old"))
	for _, e := range r.Lineage {
		assert.NotEqual(t, "REFERENCES", e.Type, "tests are not linked to controls")
		assert.NotEqual(t, "DEPENDS_ON", e.Type, "integrations are not catalogued")
	}
	assert.Empty(t, f.calls(http.MethodGet, "/v1/controls/ctl-enc/tests"))
	assert.Empty(t, f.calls(http.MethodGet, "/v1/policies"))

	f2 := newFake(t)
	r, err = f2.source().Discover(context.Background(), f2.config(map[string]any{"include_controls": false, "include_tests": false}))
	require.NoError(t, err)
	assert.Len(t, r.Assets, 6, "a framework, an integration, two policies and two vendors")
	assert.Empty(t, f2.calls(http.MethodGet, "/v1/frameworks/soc2/controls"))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/vendors", Status: http.StatusForbidden, Body: obj{"name": "ForbiddenError", "message": "Missing scope"}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing Vanta vendors")
	assert.Contains(t, err.Error(), "403 Missing scope")
}

func TestDiscoverBadCredentials(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"client_secret": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestClientSignsInAgainWhenTokenRevoked(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg, err := s.loadConfig(f.config(nil))
	require.NoError(t, err)
	c := s.newAPIClient(context.Background(), cfg, "test")
	var org organization
	require.NoError(t, c.get(context.Background(), "/organization", nil, &org))
	f.mu.Lock()
	f.revoke = true
	f.mu.Unlock()
	require.NoError(t, c.get(context.Background(), "/organization", nil, &org))
	assert.Equal(t, testOrg, org.ID)
	assert.Len(t, f.calls(http.MethodPost, "/oauth/token"), 2)
}

func TestClientRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	s := f.source()
	var waits []time.Duration
	s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	cfg, err := s.loadConfig(f.config(nil))
	require.NoError(t, err)
	c := s.newAPIClient(context.Background(), cfg, "test")
	f.override(route{Method: http.MethodGet, Path: "/organization", Status: http.StatusTooManyRequests, Body: obj{"message": "Too many requests"}})
	err = c.get(context.Background(), "/organization", nil, &organization{})
	require.Error(t, err)
	assert.Equal(t, http.StatusTooManyRequests, statusOf(err))
	assert.Equal(t, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}, waits)
}

func TestClientKeepsUnderRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var waited time.Duration
	c := &client{now: func() time.Time { return now }, sleep: func(_ context.Context, d time.Duration) error { waited += d; now = now.Add(d); return nil }}
	for range perMinute {
		require.NoError(t, c.pace(context.Background()))
		now = now.Add(100 * time.Millisecond)
	}
	assert.Zero(t, waited)
	require.NoError(t, c.pace(context.Background()))
	assert.Equal(t, time.Minute-perMinute*100*time.Millisecond, waited, "the 51st call waits until the first is a minute old")
}

func TestListStopsOnRepeatedCursor(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/policies", Query: map[string]string{"pageCursor": "same"}, Body: pageOf(nil, "same")})
	f.override(route{Method: http.MethodGet, Path: "/policies", Query: firstPage, Body: pageOf(nil, "same")})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no new cursor")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"client_id": "vci_1", "client_secret": "x"})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"client_id": "vci_1"})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"client_id": "has space", "client_secret": "x"})
	assert.Error(t, err)

	cfg, err := s.loadConfig(pluginsdk.RawConfig{"client_id": "vci_1", "client_secret": "x"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeFrameworks && cfg.IncludeControls && cfg.IncludeTests && cfg.LinkTests && cfg.IncludePolicies && cfg.IncludeVendors && cfg.IncludeIntegrations && cfg.IncludeOwners)
	assert.False(t, cfg.IncludeDeactivatedTests || cfg.IncludeArchivedVendors || cfg.Gov)
	assert.Equal(t, "https://api.vanta.com/v1", s.base(cfg).String())
	cfg.Gov = true
	assert.Equal(t, "https://api.vanta-gov.com/v1", s.base(cfg).String())
}

func TestValidID(t *testing.T) {
	for _, ok := range []string{"soc2", "a2f7e1b9d0c3f4e5a6c7b8d9", "aws-account-access-removed-on-termination"} {
		assert.True(t, validID(ok), ok)
	}
	for _, bad := range []string{"", "a/b", "../x", "a b", "a?b"} {
		assert.False(t, validID(bad), bad)
	}
}
