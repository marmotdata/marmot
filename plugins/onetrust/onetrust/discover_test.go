package onetrust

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

func mrnOf(assetType, id string) string {
	return pluginsdk.BaseConfig{}.AssetMRN(assetType, providerOneTrust, id)
}

var (
	mrnOnboarding = mrnOf(processingActivityType, paOnboarding)
	mrnMarketing  = mrnOf(processingActivityType, paMarketing)
	mrnCRMDB      = mrnOf(systemType, assetCRMDB)
	mrnCRM        = mrnOf(systemType, assetCRM)
	mrnMailer     = mrnOf(vendorType, vendorMailer)
	mrnAcme       = mrnOf(legalEntityType, entityAcme)
	mrnCustomers  = "mrn://asset/table/postgresql/shop.public.customers"
	mrnShop       = "mrn://asset/database/postgresql/shop"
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

func TestDiscoverRecords(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, nil)
	got := byMRN(res)
	require.Len(t, res.Assets, 8)

	pa := got[mrnOnboarding]
	assert.Equal(t, processingActivityType, pa.Type)
	assert.Equal(t, "Customer onboarding", *pa.Name)
	assert.Equal(t, []string{"OneTrust"}, pa.Providers)
	assert.Equal(t, "Creating and verifying customer accounts.", *pa.Description)
	assert.Equal(t, map[string]any{
		"onetrust.id": paOnboarding, "onetrust.number": "1", "onetrust.organization": "Acme", "onetrust.status": "active",
		"onetrust.risk_level": "MEDIUM", "owners": []string{"Priya Shah"},
		"onetrust.purpose": []string{"Account creation", "Fraud prevention"}, "onetrust.legal_basis": []string{"Contract"},
		"onetrust.retention":               "7 years after account closure",
		"onetrust.data_subject_categories": []string{"Customers", "Prospects"},
		"onetrust.data_categories":         []string{"Contact Details", "Personal Identification"},
		"onetrust.data_elements":           []string{"Date of Birth", "Email Address"},
	}, pa.Metadata)
	assert.Equal(t, []string{"personal-data:contact-details", "personal-data:personal-identification"}, pa.Tags)
	assert.False(t, pa.AttachOnly)

	assert.Equal(t, map[string]any{"onetrust.id": paMarketing, "onetrust.number": "2", "onetrust.organization": "Acme", "onetrust.status": "draft"}, got[mrnMarketing].Metadata)
	assert.Nil(t, got[mrnMarketing].Tags)

	db := got[mrnCRMDB]
	assert.Equal(t, systemType, db.Type)
	assert.Equal(t, map[string]any{
		"onetrust.id": assetCRMDB, "onetrust.number": "3", "onetrust.organization": "Acme", "onetrust.status": "active",
		"onetrust.asset_type": "Database", "onetrust.hosting_location": "EU West", "onetrust.hosting_provider": "AWS",
		"onetrust.hosting_type": "Cloud", "onetrust.retention": "7 years", "owners": []string{"Priya Shah", "Sam Lee"},
		"onetrust.data_subject_categories": []string{"Customers"}, "onetrust.data_categories": []string{"Contact Details"},
		"onetrust.data_elements": []string{"Email Address"},
	}, db.Metadata)
	assert.Equal(t, "Sales CRM.", *got[mrnCRM].Description)

	assert.Equal(t, map[string]any{
		"onetrust.id": vendorMailer, "onetrust.number": "5", "onetrust.organization": "Acme", "onetrust.status": "active",
		"onetrust.risk_level": "HIGH", "onetrust.services": "Email delivery", "onetrust.criticality": "High",
		"onetrust.classification": "Processor", "onetrust.headquarters": "United States",
	}, got[mrnMailer].Metadata)
	assert.Equal(t, vendorType, got[mrnMailer].Type)
	assert.Equal(t, map[string]any{
		"onetrust.id": entityAcme, "onetrust.number": "6", "onetrust.organization": "Acme", "onetrust.status": "active",
		"onetrust.location": "United Kingdom",
	}, got[mrnAcme].Metadata)
	assert.Equal(t, legalEntityType, got[mrnAcme].Type)
}

func TestDiscoverLineage(t *testing.T) {
	res := discover(t, newFake(t), nil)
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: mrnOnboarding, Target: mrnCRMDB, Type: "DEPENDS_ON"},
		{Source: mrnOnboarding, Target: mrnCRM, Type: "DEPENDS_ON"},
		{Source: mrnOnboarding, Target: mrnMailer, Type: "REFERENCES"},
		{Source: mrnOnboarding, Target: mrnAcme, Type: "REFERENCES"},
		{Source: mrnMarketing, Target: mrnCRM, Type: "DEPENDS_ON"},
		{Source: mrnCRM, Target: mrnMailer, Type: "REFERENCES"},
	}, res.Lineage)
}

func TestDiscoverGlossary(t *testing.T) {
	res := discover(t, newFake(t), nil)
	assert.Equal(t, []pluginsdk.GlossaryTerm{
		{Name: "Contact Details", Definition: "Category of personal data in OneTrust's data inventory."},
		{Name: "Personal Identification", Definition: "Category of personal data in OneTrust's data inventory."},
		{Name: "Date of Birth", Definition: "Data element in OneTrust's data inventory.", Parent: "Personal Identification", Tags: []string{"classification:sensitive"}, AssetMRNs: []string{mrnOnboarding}},
		{Name: "Email Address", Definition: "An email address used to contact a person.", Parent: "Contact Details", AssetMRNs: []string{mrnOnboarding, mrnCRMDB}},
	}, res.GlossaryTerms)
}

func TestClassifiedColumnsLandOnTheNativeTable(t *testing.T) {
	res := discover(t, newFake(t), nil)
	tbl, ok := byMRN(res)[mrnCustomers]
	require.True(t, ok, "the classified table is sent under its PostgreSQL MRN")
	assert.Equal(t, "Table", tbl.Type)
	assert.Equal(t, "customers", *tbl.Name)
	assert.Equal(t, []string{"PostgreSQL"}, tbl.Providers)
	// The pending date of birth and the rejected location recommendations are left out; notes has no classification.
	assert.Equal(t, []string{"classification:confidential", "pii:email-address"}, tbl.Tags)
	assert.Equal(t, map[string]any{
		"onetrust.column_classifications": map[string][]string{"email": {"Email Address"}, "country": {"Confidential"}},
		"onetrust.data_source":            "Prod Postgres",
	}, tbl.Metadata)
	assert.False(t, tbl.AttachOnly, "attach_only is off in this config")
}

func TestLinkedDatabaseGetsTheInventoryAssetsDetails(t *testing.T) {
	res := discover(t, newFake(t), nil)
	db, ok := byMRN(res)[mrnShop]
	require.True(t, ok)
	assert.Equal(t, "Database", db.Type)
	assert.Equal(t, "shop", *db.Name)
	assert.Equal(t, []string{"PostgreSQL"}, db.Providers)
	assert.Equal(t, []string{"personal-data:contact-details"}, db.Tags)
	assert.Equal(t, "Customer database", db.Metadata["onetrust.system"])
	assert.NotContains(t, db.Metadata, "onetrust.id")
}

func TestAttachOnlyDefault(t *testing.T) {
	f := newFake(t)
	cfg := f.config(nil)
	delete(cfg, "attach_only")
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	for _, a := range res.Assets {
		native := *a.MRN == mrnCustomers || *a.MRN == mrnShop
		assert.Equal(t, native, a.AttachOnly, "%s", *a.MRN)
	}
}

func TestAssetMappingsAndZones(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{
		"zone":           "ot",
		"asset_mappings": map[string]any{"CRM": "mrn://asset/table/snowflake/analytics.crm.accounts"},
		"system_zones":   map[string]any{"Prod Postgres": "prod", "snowflake": "wh"},
	})
	got := byMRN(res)
	assert.Contains(t, got, "mrn://asset/processing-activity/onetrust@ot/"+paOnboarding)
	assert.Contains(t, got, "mrn://asset/table/postgresql@prod/shop.public.customers")
	assert.Contains(t, got, "mrn://asset/database/postgresql@prod/shop")
	sf, ok := got["mrn://asset/table/snowflake@wh/analytics.crm.accounts"]
	require.True(t, ok)
	assert.Equal(t, "Table", sf.Type)
	assert.Equal(t, []string{"Snowflake"}, sf.Providers)
	assert.Equal(t, "accounts", *sf.Name)
	assert.Equal(t, "CRM", sf.Metadata["onetrust.system"])
}

func TestTogglesSkipCalls(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{
		"include_vendors": false, "include_legal_entities": false, "include_personal_data": false, "include_classifications": false,
	})
	assert.Len(t, res.Assets, 4)
	assert.Empty(t, res.GlossaryTerms)
	for _, c := range f.calls {
		for _, banned := range []string{"/vendors", "/entities", "/personal-data", "data-governance"} {
			assert.NotContains(t, c, banned)
		}
	}
	for _, e := range res.Lineage {
		assert.Equal(t, "DEPENDS_ON", e.Type)
	}
}

// The traps in the fixture: email addresses of owners, creators, a vendor contact and a data steward, a phone number, an owner known only by ID and a hidden data element.
func TestNothingPrivateLeaks(t *testing.T) {
	res := discover(t, newFake(t), nil)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, s := range []string{"@acme.example", "@mailer.example", "+1-555-0100", userUnknown, userPriya, "Bank Account Number", testClientSecret, testToken} {
		assert.NotContains(t, string(raw), s)
	}
}

func TestNeverCallsPrivacyEndpoints(t *testing.T) {
	f := newFake(t)
	discover(t, f, nil)
	for _, c := range f.calls {
		for _, banned := range []string{"/datasubject", "/dsar", "/consent", "/access/v2/users", "/requestqueues"} {
			assert.NotContains(t, strings.ToLower(c), banned)
		}
	}
}

func TestAFailedReadFailsTheRun(t *testing.T) {
	f := newFake(t)
	f.fail = http.StatusForbidden
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403 Access denied")
}

func TestBadCredentialsFailTheRun(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"client_secret": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client Bad client credentials")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestOneTokenPerRun(t *testing.T) {
	f := newFake(t)
	discover(t, f, nil)
	assert.Equal(t, 1, f.tokens)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	ok := pluginsdk.RawConfig{"hostname": "app-eu.onetrust.com", "client_id": "id", "client_secret": "s"}
	_, err := s.Validate(ok)
	require.NoError(t, err)
	for name, patch := range map[string]map[string]any{
		"no secret":          {"client_secret": ""},
		"scheme in host":     {"hostname": "https://app.onetrust.com"},
		"other host":         {"hostname": "onetrust.example.com"},
		"bad api base":       {"api_base": "ftp://x"},
		"bad mapping":        {"asset_mappings": map[string]any{"CRM": "postgresql:shop"}},
		"bad field name":     {"purpose_field": "a b"},
		"mapping not asset":  {"asset_mappings": map[string]any{"CRM": "mrn://term/marmot/x"}},
		"mapping empty name": {"asset_mappings": map[string]any{" ": "mrn://asset/database/postgresql/shop"}},
	} {
		raw := pluginsdk.RawConfig{}
		for k, v := range ok {
			raw[k] = v
		}
		for k, v := range patch {
			raw[k] = v
		}
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
}

func TestDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"hostname": "app.onetrust.com", "client_id": "id", "client_secret": "s"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeProcessingActivities)
	assert.True(t, cfg.IncludeAssets)
	assert.True(t, cfg.IncludeVendors)
	assert.True(t, cfg.IncludeLegalEntities)
	assert.True(t, cfg.IncludePersonalData)
	assert.False(t, cfg.IncludeClassifications)
	assert.True(t, cfg.AttachOnly)
	cfg, err = loadConfig(pluginsdk.RawConfig{"hostname": "app.onetrust.com", "client_id": "id", "client_secret": "s", "attach_only": false, "include_vendors": false})
	require.NoError(t, err)
	assert.False(t, cfg.AttachOnly)
	assert.False(t, cfg.IncludeVendors)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "onetrust", m.ID)
	assert.True(t, m.Federates)
	for _, f := range m.ConfigSpec {
		if f.Name == "client_secret" {
			assert.True(t, f.Sensitive)
		}
	}
}
