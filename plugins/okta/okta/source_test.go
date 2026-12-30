package okta

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"org_url": testOrg, "api_token": testToken}
}

func assetsByMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "duplicate asset %s", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func groupMRN(id string) string { return "mrn://asset/group/okta/" + lower(id) }
func appMRN(id string) string   { return "mrn://asset/application/okta/" + lower(id) }

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func TestDiscoverDefaults(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	got := assetsByMRN(t, r)

	// BUILT_IN Everyone and the inactive app are left out by default.
	assert.Len(t, got, 7)
	assert.NotContains(t, got, groupMRN(gAll))
	assert.NotContains(t, got, appMRN(appOld))

	eng := got[groupMRN(gEng)]
	assert.Equal(t, "Engineering", *eng.Name)
	assert.Equal(t, "Everyone who builds the product", *eng.Description)
	assert.Equal(t, []string{"Okta"}, eng.Providers)
	assert.Equal(t, map[string]any{
		"group_id":     gEng,
		"group_type":   "OKTA_GROUP",
		"object_class": "okta:user_group",
		"created":      "2025-01-02T03:04:05.000Z",
		"group_rules":  []string{`Finance by name: isMemberOfGroupName("AD Finance")`},
		"url":          "https://acme-admin.okta.com/admin/group/" + gEng,
	}, eng.Metadata, "members are off by default and drifting timestamps are left out")
	assert.Equal(t, "https://acme-admin.okta.com/admin/group/"+gEng, eng.ExternalLinks[0].URL)

	plat := got[groupMRN(gPlat)]
	assert.Nil(t, plat.Description)
	assert.Equal(t, []string{`Engineers to Platform: isMemberOfAnyGroup("` + gEng + `", "00gUNKNOWN000000000a") && user.department == "Platform"`}, plat.Metadata["group_rules"])

	ad := got[groupMRN(gAD)]
	assert.Equal(t, "APP_GROUP", ad.Metadata["group_type"])
	assert.Equal(t, "okta:windows_security_principal", ad.Metadata["object_class"])
	assert.Equal(t, appAD, ad.Metadata["source_app_id"])
	assert.Equal(t, "acme.local", ad.Metadata["source_app"])

	// A rule matching names by prefix draws no lineage and an inactive rule is not recorded.
	admins := got[groupMRN(gAdmins)]
	assert.Equal(t, []string{`Prefix match: isMemberOfGroupNameStartsWith("Plat")`}, admins.Metadata["group_rules"])

	sf := got[appMRN(appSF)]
	assert.Equal(t, "Salesforce", *sf.Name)
	assert.Equal(t, map[string]any{
		"app_id":          appSF,
		"app_name":        "salesforce",
		"status":          "ACTIVE",
		"sign_on_mode":    "SAML_2_0",
		"created":         "2024-05-01T00:00:00.000Z",
		"assigned_groups": []string{"AD Finance", "Engineering"},
		"url":             "https://acme-admin.okta.com/admin/app/salesforce/instance/" + appSF + "/",
	}, sf.Metadata)
	gh := got[appMRN(appGH)]
	assert.Equal(t, []string{"Engineering", "Platform"}, gh.Metadata["assigned_groups"], "Everyone is not catalogued")

	assert.ElementsMatch(t, []string{
		groupMRN(gEng) + " FEEDS " + groupMRN(gPlat),
		groupMRN(gAD) + " FEEDS " + groupMRN(gEng),
		groupMRN(gEng) + " DEPENDS_ON " + appMRN(appSF),
		groupMRN(gAD) + " DEPENDS_ON " + appMRN(appSF),
		groupMRN(gEng) + " DEPENDS_ON " + appMRN(appGH),
		groupMRN(gPlat) + " DEPENDS_ON " + appMRN(appGH),
	}, edges(r))

	assert.Zero(t, f.requested("GET /api/v1/groups/"+gEng+"/users"), "members are not read unless asked for")
	assert.Zero(t, f.requested("GET /api/v1/apps/"+appOld+"/groups"), "an app left out is not read")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_members"] = true
	first, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	f.pageSize = 3
	second, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	a, b := assetsByMRN(t, first), assetsByMRN(t, second)
	for mrn, asset := range a {
		assert.Equal(t, asset.Metadata, b[mrn].Metadata, mrn)
	}
	assert.ElementsMatch(t, edges(first), edges(second))
}

func TestDiscoverMembers(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_members"] = true
	cfg["max_members"] = 2
	cfg["group_types"] = []string{"OKTA_GROUP", "BUILT_IN"}
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(t, r)
	require.Contains(t, got, groupMRN(gAll))
	assert.NotContains(t, got, groupMRN(gAD))

	eng := got[groupMRN(gEng)].Metadata
	// Sorted, display name preferred, deprovisioned left out, capped at two.
	assert.Equal(t, []string{"Ada Lovelace <ada@acme.com>", "Linus Torvalds <linus@acme.com>"}, eng["members"])
	assert.Equal(t, true, eng["members_truncated"])
	plat := got[groupMRN(gPlat)].Metadata
	assert.Equal(t, []string{"Linus Torvalds <linus@acme.com>"}, plat["members"])
	assert.NotContains(t, plat, "members_truncated")
	raw, err := json.Marshal(r.Assets)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "770000770077 900000", "no phone number leaves the plugin")
	assert.NotContains(t, string(raw), "123400432100", "no employee number leaves the plugin")
	assert.NotContains(t, string(raw), "never-read", "no app credential leaves the plugin")
}

func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, path := range []string{"/api/v1/groups", "/api/v1/apps", "/api/v1/groups/rules", "/api/v1/apps/" + appGH + "/groups", "/api/v1/groups/" + gEng + "/users"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = 403
			cfg := baseConfig()
			cfg["include_members"] = true
			_, err := f.source().Discover(context.Background(), cfg)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
			assert.Contains(t, err.Error(), "E0000006")
		})
	}
}

func TestDiscoverBadToken(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["api_token"] = "wrong"
	_, err := f.source().Discover(context.Background(), cfg)
	require.Error(t, err)
	assert.Equal(t, 401, statusOf(err))
}

func TestDiscoverSwitchesOff(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_apps"] = false
	cfg["include_group_rules"] = false
	cfg["include_inactive_apps"] = true
	cfg["filter"] = map[string]any{"exclude": []string{"^Okta"}}
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(t, r)
	assert.Len(t, got, 3)
	assert.NotContains(t, got, groupMRN(gAdmins))
	assert.NotContains(t, got[groupMRN(gEng)].Metadata, "group_rules")
	assert.Empty(t, r.Lineage)
	assert.Zero(t, f.requested("GET /api/v1/apps"))
	assert.Zero(t, f.requested("GET /api/v1/groups/rules"))
}

func testKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestDiscoverWithServiceApp(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"org_url": testOrg, "client_id": "0oaSERVICEAPP0000000", "private_key": testKeyPEM(t), "private_key_id": "kid1"}
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, r.Assets, 7)
	require.GreaterOrEqual(t, f.tokenRequests, 1)
	assert.Equal(t, "okta.groups.read okta.apps.read", f.tokenScopes[0])
}

func TestValidate(t *testing.T) {
	key := "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n"
	cases := []struct {
		name string
		cfg  pluginsdk.RawConfig
		ok   bool
	}{
		{"token", baseConfig(), true},
		{"trailing slash", pluginsdk.RawConfig{"org_url": "https://acme.okta.com/", "api_token": "x"}, true},
		{"custom domain", pluginsdk.RawConfig{"org_url": "https://login.acme.com", "api_token": "x"}, true},
		{"service app", pluginsdk.RawConfig{"org_url": testOrg, "client_id": "0oa1", "private_key": key}, true},
		{"no credentials", pluginsdk.RawConfig{"org_url": testOrg}, false},
		{"both", pluginsdk.RawConfig{"org_url": testOrg, "api_token": "x", "client_id": "0oa1", "private_key": key}, false},
		{"key without client", pluginsdk.RawConfig{"org_url": testOrg, "private_key": key}, false},
		{"key path", pluginsdk.RawConfig{"org_url": testOrg, "client_id": "0oa1", "private_key": "/etc/key.pem"}, false},
		{"http", pluginsdk.RawConfig{"org_url": "http://acme.okta.com", "api_token": "x"}, false},
		{"admin", pluginsdk.RawConfig{"org_url": "https://acme-admin.okta.com", "api_token": "x"}, false},
		{"path", pluginsdk.RawConfig{"org_url": "https://acme.okta.com/api/v1", "api_token": "x"}, false},
		{"port", pluginsdk.RawConfig{"org_url": "https://acme.okta.com:8443", "api_token": "x"}, false},
		{"no url", pluginsdk.RawConfig{"api_token": "x"}, false},
		{"group type", pluginsdk.RawConfig{"org_url": testOrg, "api_token": "x", "group_types": []string{"TEAM"}}, false},
		{"max members", pluginsdk.RawConfig{"org_url": testOrg, "api_token": "x", "max_members": 5000}, false},
		{"tools group", pluginsdk.RawConfig{"org_url": testOrg, "api_token": "x", "tools": map[string]any{"write_groups": []string{"Engineering"}}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := (&Source{}).Validate(c.cfg)
			if c.ok {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

func TestAdminBase(t *testing.T) {
	assert.Equal(t, "https://acme-admin.okta.com", adminBase("https://acme.okta.com"))
	assert.Equal(t, "https://dev-1-admin.oktapreview.com", adminBase("https://dev-1.oktapreview.com"))
	assert.Equal(t, "", adminBase("https://login.acme.com"))
	assert.Equal(t, "", adminBase("https://a.b.okta.com"))
}

func TestRuleSourceGroups(t *testing.T) {
	names := map[string]string{"00gA": "Alpha", "00gB": "Beta", "00gC": "Gamma", "00gD": "Gamma"}
	cases := map[string][]string{
		`isMemberOfGroup("00gA")`:                            {"00gA"},
		`isMemberOfAnyGroup("00gB","00gA", "00gZ")`:          {"00gA", "00gB"},
		`isMemberOfGroupName("Beta") || user.x == "00gA"`:    {"00gB"},
		`isMemberOfGroupName("Gamma")`:                       nil,
		`isMemberOfGroupNameStartsWith("Al")`:                nil,
		`isMemberOfGroupNameRegex("/A.*/")`:                  nil,
		`user.department == "Eng"`:                           nil,
		`isMemberOfGroup("00gA") && isMemberOfGroup("00gA")`: {"00gA"},
	}
	for expr, want := range cases {
		assert.Equal(t, want, ruleSourceGroups(expr, names), expr)
	}
}

func TestNextCursor(t *testing.T) {
	h := map[string][]string{"Link": {`<https://acme.okta.com/api/v1/groups?limit=200>; rel="self"`, `<https://acme.okta.com/api/v1/groups?after=00gX&limit=200>; rel="next"`}}
	after, ok, err := nextCursor(h)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "00gX", after)

	_, ok, err = nextCursor(map[string][]string{"Link": {`<https://acme.okta.com/x>; rel="self"`}})
	require.NoError(t, err)
	assert.False(t, ok)

	_, _, err = nextCursor(map[string][]string{"Link": {`<https://acme.okta.com/x?limit=1>; rel="next"`}})
	assert.Error(t, err)
}
