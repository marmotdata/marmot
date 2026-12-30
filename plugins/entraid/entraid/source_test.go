package entraid

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret}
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

func groupMRN(id string) string { return "mrn://asset/group/entra-id/" + id }
func appMRN(id string) string   { return "mrn://asset/application/entra-id/" + id }
func auMRN(id string) string    { return "mrn://asset/administrativeunit/entra-id/" + id }

const portal = "https://portal.azure.com/#view/Microsoft_AAD_IAM/"

func TestDiscoverDefaults(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assert.Empty(t, f.unknown, "the plugin called endpoints the fake does not serve")
	got := assetsByMRN(t, r)

	// Six groups (the distribution list is left out) and one enterprise application.
	assert.Len(t, got, 7, f.String())
	assert.NotContains(t, got, groupMRN(gDL))
	assert.NotContains(t, got, appMRN(spGraph), "a service principal without the enterprise app tag is left out")
	assert.NotContains(t, got, appMRN(spMI), "a managed identity is left out")

	eng := got[groupMRN(gEng)]
	assert.Equal(t, "Engineering", *eng.Name)
	assert.Equal(t, "Everyone who builds the product", *eng.Description)
	assert.Equal(t, []string{"Entra ID"}, eng.Providers)
	assert.Equal(t, map[string]any{
		"object_id":        gEng,
		"group_type":       "Security",
		"membership":       "Assigned",
		"mail_enabled":     false,
		"on_premises_sync": false,
		"created":          "2025-01-02T03:04:05Z",
		"url":              portal + "GroupDetailsMenuBlade/~/Overview/groupId/" + gEng,
	}, eng.Metadata, "members are off by default and drifting timestamps are left out")
	assert.Equal(t, portal+"GroupDetailsMenuBlade/~/Overview/groupId/"+gEng, eng.ExternalLinks[0].URL)

	admins := got[groupMRN(gAdmins)].Metadata
	assert.Equal(t, "Dynamic", admins["membership"])
	assert.Equal(t, `user.department -eq "IT"`, admins["membership_rule"])
	assert.Equal(t, true, admins["membership_rule_paused"])

	team := got[groupMRN(gTeam)].Metadata
	assert.Equal(t, "Microsoft 365", team["group_type"])
	assert.Equal(t, "Private", team["visibility"])
	assert.Equal(t, "data-team@contoso.com", team["mail"])
	assert.Equal(t, true, team["mail_enabled"])

	synced := got[groupMRN(gSynced)]
	assert.Nil(t, synced.Description)
	assert.Equal(t, true, synced.Metadata["on_premises_sync"])
	assert.Equal(t, "FinanceGrp", synced.Metadata["on_premises_sam_account_name"])
	assert.Equal(t, "Mail-enabled security", got[groupMRN(gMailSec)].Metadata["group_type"])

	sf := got[appMRN(spSF)]
	assert.Equal(t, "Salesforce", *sf.Name)
	assert.Equal(t, "CRM", *sf.Description)
	assert.Equal(t, map[string]any{
		"object_id":           spSF,
		"app_id":              appSF,
		"sign_in_audience":    "AzureADMyOrg",
		"assignment_required": true,
		"assigned_groups":     []string{"AD Finance", "Engineering"},
		"url":                 portal + "ManagedAppMenuBlade/~/Overview/objectId/" + spSF + "/appId/" + appSF,
	}, sf.Metadata, "people assigned directly and groups not catalogued are left out")

	assert.ElementsMatch(t, []string{
		groupMRN(gEng) + " FEEDS " + groupMRN(gPlat),
		groupMRN(gPlat) + " FEEDS " + groupMRN(gAdmins),
		groupMRN(gEng) + " DEPENDS_ON " + appMRN(spSF),
		groupMRN(gSynced) + " DEPENDS_ON " + appMRN(spSF),
	}, edges(r))

	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/groups/"+gEng+"/members/graph.user"), "members are not read unless asked for")
	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/groups/"+gTeam+"/members/graph.group"), "a Microsoft 365 group holds no groups")
	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/servicePrincipals/"+spGraph), "an application left out is not read")
	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/directory"), "administrative units are off by default")

	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{"never-read", "bmV2ZXI", "ABCDEF0123", "renewed", "2026-12-19"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_members"] = true
	cfg["include_administrative_units"] = true
	first, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	f.pageSize = 3
	second, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	a, b := assetsByMRN(t, first), assetsByMRN(t, second)
	require.Equal(t, len(a), len(b))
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
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(t, r)

	eng := got[groupMRN(gEng)].Metadata
	// Sorted, mail preferred over the user principal name, capped at two.
	assert.Equal(t, []string{"Ada Lovelace <ada@contoso.com>", "Grace Hopper <grace@contoso.onmicrosoft.com>"}, eng["members"])
	assert.Equal(t, true, eng["members_truncated"])
	plat := got[groupMRN(gPlat)].Metadata
	assert.Equal(t, []string{"Linus Torvalds <linus.t@contoso.com>"}, plat["members"], "a member group is not a person")
	assert.NotContains(t, plat, "members_truncated")
	assert.NotContains(t, got[groupMRN(gSynced)].Metadata, "members")

	raw, err := json.Marshal(r.Assets)
	require.NoError(t, err)
	for _, trap := range []string{"770000770077", "794600467946", "Principal Engineer", "EMP-4711", "Building 7", "manager"} {
		assert.NotContains(t, string(raw), trap, "no profile field beyond name and work email leaves the plugin")
	}
}

func TestDiscoverAdministrativeUnits(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["include_administrative_units"] = true
	cfg["include_applications"] = false
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(t, r)
	assert.NotContains(t, got, appMRN(spSF))
	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/servicePrincipals"))
	emea := got[auMRN(auEMEA)]
	assert.Equal(t, "EMEA", *emea.Name)
	assert.Equal(t, map[string]any{"object_id": auEMEA, "membership": "Assigned", "visibility": "HiddenMembership"}, emea.Metadata)
	assert.Subset(t, edges(r), []string{
		auMRN(auEMEA) + " CONTAINS " + groupMRN(gEng),
		auMRN(auEMEA) + " CONTAINS " + groupMRN(gSynced),
	})
}

func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, path := range []string{
		"/v1.0/groups", "/v1.0/servicePrincipals", "/v1.0/servicePrincipals/" + spSF + "/appRoleAssignedTo",
		"/v1.0/groups/" + gPlat + "/members/graph.group", "/v1.0/groups/" + gEng + "/members/graph.user",
		"/v1.0/directory/administrativeUnits",
	} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = 403
			cfg := baseConfig()
			cfg["include_members"] = true
			cfg["include_administrative_units"] = true
			_, err := f.source().Discover(context.Background(), cfg)
			require.Error(t, err)
			assert.Equal(t, 403, statusOf(err), "%v", err)
			assert.Contains(t, err.Error(), "Authorization_RequestDenied")
		})
	}
}

func TestDiscoverBadSecret(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["client_secret"] = "wrong"
	_, err := f.source().Discover(context.Background(), cfg)
	require.Error(t, err)
	assert.Equal(t, 401, statusOf(err), "%v", err)
	assert.NotContains(t, err.Error(), "wrong")
}

func TestDiscoverNationalCloud(t *testing.T) {
	f := newFake(t)
	f.graphHost, f.loginHost = "graph.microsoft.us", "login.microsoftonline.us"
	cfg := baseConfig()
	cfg["authority_host"] = "login.microsoftonline.us"
	cfg["graph_host"] = "graph.microsoft.us"
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(t, r)
	assert.Equal(t, "https://portal.azure.us/#view/Microsoft_AAD_IAM/GroupDetailsMenuBlade/~/Overview/groupId/"+gEng, got[groupMRN(gEng)].Metadata["url"])
	assert.Zero(t, f.requested("GET graph.microsoft.com"))
	assert.Zero(t, f.requested("POST login.microsoftonline.com"))
}

func testCertPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "marmot"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) +
		string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestDiscoverWithCertificate(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_certificate": testCertPEM(t)}
	r, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, r.Assets, 7)
	require.NotEmpty(t, f.tokens)
	assert.Equal(t, "urn:ietf:params:oauth:client-assertion-type:jwt-bearer", f.tokens[0].Get("client_assertion_type"))
	assert.Empty(t, f.tokens[0].Get("client_secret"))
}

func TestValidate(t *testing.T) {
	cert := "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n"
	with := func(kv ...any) pluginsdk.RawConfig {
		c := baseConfig()
		for i := 0; i+1 < len(kv); i += 2 {
			c[kv[i].(string)] = kv[i+1]
		}
		return c
	}
	cases := []struct {
		name string
		cfg  pluginsdk.RawConfig
		ok   bool
	}{
		{"secret", baseConfig(), true},
		{"domain tenant", with("tenant_id", "contoso.onmicrosoft.com"), true},
		{"certificate", pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_certificate": cert}, true},
		{"federated", pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient}, true},
		{"federated domain tenant", pluginsdk.RawConfig{"tenant_id": "contoso.onmicrosoft.com", "client_id": testClient}, false},
		{"both", with("client_certificate", cert), false},
		{"certificate path", pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_certificate": "/etc/cert.pem"}, false},
		{"client not uuid", with("client_id", "salesforce"), false},
		{"no tenant", pluginsdk.RawConfig{"client_id": testClient, "client_secret": "x"}, false},
		{"bad tenant", with("tenant_id", "a/b"), false},
		{"us gov", with("authority_host", "login.microsoftonline.us", "graph_host", "dod-graph.microsoft.us"), true},
		{"china", with("authority_host", "login.chinacloudapi.cn", "graph_host", "microsoftgraph.chinacloudapi.cn"), true},
		{"mixed clouds", with("authority_host", "login.microsoftonline.us", "graph_host", "graph.microsoft.com"), false},
		{"other authority", with("authority_host", "login.evil.example"), false},
		{"other graph", with("graph_host", "graph.evil.example"), false},
		{"max members", with("max_members", 5000), false},
		{"tools group", with("tools", map[string]any{"write_groups": []string{"Engineering"}}), false},
		{"tools ok", with("tools", map[string]any{"write_groups": []string{gEng}, "read_groups": []string{gPlat}}), true},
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

func TestValidateSetsTheCloudsAudience(t *testing.T) {
	cfg := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "authority_host": "login.microsoftonline.us", "graph_host": "graph.microsoft.us"}
	out, err := (&Source{}).Validate(cfg)
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchangeUSGov", pluginsdk.Audience(out))

	out, err = (&Source{}).Validate(pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", pluginsdk.Audience(out))

	out, err = (&Source{}).Validate(baseConfig())
	require.NoError(t, err)
	assert.Empty(t, pluginsdk.Audience(out), "a secret needs no identity token")
}

func TestFederatedNeedsAnIdentityToken(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient})
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "identity token"), err.Error())
}
