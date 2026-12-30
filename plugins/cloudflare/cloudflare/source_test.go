package cloudflare

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discoverFake(t *testing.T, f *fakeCloudflare, extra ...obj) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	require.NoError(t, err)
	return res
}

func byName(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out, mrns := map[string]pluginsdk.Asset{}, map[string]bool{}
	for _, a := range res.Assets {
		key := a.Type + " " + *a.Name
		assert.NotContains(t, out, key)
		assert.False(t, mrns[*a.MRN], "an MRN sent twice: %s", *a.MRN)
		mrns[*a.MRN] = true
		out[key] = a
	}
	return out
}

// edges names both ends by the assets they are, and fails on an end that isn't one.
func edges(t *testing.T, res *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	names := map[string]string{}
	for _, a := range res.Assets {
		names[*a.MRN] = a.Type + " " + *a.Name
	}
	var out []string
	for _, e := range res.Lineage {
		require.Contains(t, names, e.Source)
		require.Contains(t, names, e.Target)
		out = append(out, fmt.Sprintf("%s %s %s", names[e.Source], e.Type, names[e.Target]))
	}
	slices.Sort(out)
	assert.Equal(t, slices.Compact(slices.Clone(out)), out, "an edge sent twice")
	return out
}

func TestHome(t *testing.T) {
	f := home(t)
	res := discoverFake(t, f, obj{"tags": []string{"home"}})
	got := byName(t, res)

	who := map[string]any{}
	for name, a := range got {
		if v, ok := a.Metadata["who_can_reach"]; ok {
			who[name] = v
		}
	}
	assert.Equal(t, map[string]any{
		"DNS Record photos.example.com (CNAME)": whoAccess, "Tunnel Route photos.example.com": whoAccess, "Access Application Photos": whoAccess,
		"DNS Record books.example.com (CNAME)": whoAnyone, "Tunnel Route books.example.com": whoAnyone, "DNS Record www.example.com (CNAME)": whoUnknown,
		"DNS Record api.example.com (CNAME)": whoPartly, "Tunnel Route api.example.com": whoPartly, "Access Application API": whoPartly,
		"DNS Record stray.example.com (CNAME)": whoUnknown, "Tunnel Route ghost.example.com": whoUnknown,
		"DNS Record attic.example.com (CNAME)": whoAnyone, "DNS Record vpn.example.com (A)": whoAnyone, "DNS Record old.example.com (A)": whoAnyone,
		"DNS Record nas.example.com (A)": whoNetwork, "DNS Record blog.example.com (CNAME)": whoAnyone,
	}, who)

	assert.Equal(t, map[string]any{"status": "active", "zone_type": "full", "plan": "Free Website", "paused": false}, got["Zone example.com"].Metadata)
	assert.Equal(t, "mrn://asset/zone/cloudflare/example.com", *got["Zone example.com"].MRN)
	assert.Equal(t, map[string]any{
		"hostname": "vpn.example.com", "record_type": "A", "content": []any{"203.0.113.7"}, "proxied": false, "ttl_seconds": 300.0, "cloudflare_tags": []any{"owner:home"},
		"who_can_reach": "anyone", "why": "The record isn't proxied, so visitors go straight to where it points and Access can't stop them",
	}, got["DNS Record vpn.example.com (A)"].Metadata)
	assert.Equal(t, []any{"mx1.example.net", "mx2.example.net"}, got["DNS Record example.com (MX)"].Metadata["content"], "one asset for all records of a name and type")
	assert.Equal(t, map[string]any{"tunnel_id": homeID, "status": "healthy", "configured": "in Cloudflare", "connector_versions": []any{"2026.11.0", "2026.11.1"}}, got["Tunnel home"].Metadata)
	assert.Contains(t, got["Tunnel attic"].Metadata["configured"], "Marmot can't see where it leads")
	assert.Equal(t, map[string]any{
		"hostname": "photos.example.com", "tunnel": "home", "leads_to": []any{"http://immich:2283"}, "targets": []any{"immich:2283"},
		"who_can_reach": "only who Access lets in", "why": "The Access application Photos decides who gets in",
	}, got["Tunnel Route photos.example.com"].Metadata)
	assert.Equal(t, []any{"https://media.lan for paths matching ^/v1", "unix:/run/api.sock"}, got["Tunnel Route api.example.com"].Metadata["leads_to"])
	assert.Equal(t, []any{"media.lan:443"}, got["Tunnel Route api.example.com"].Metadata["targets"])
	assert.Equal(t, map[string]any{
		"application_type": "self_hosted", "covers": []any{"api.example.com"}, "public_paths": []any{"/health"}, "policies": []any{"Machines: lets in with a service credential by service token"}, "who_can_reach": whoPartly,
	}, got["Access Application API"].Metadata)
	assert.Equal(t, []any{"Family: lets in after signing in by email address, requires country"}, got["Access Application Photos"].Metadata["policies"])
	assert.Equal(t, []string{"home"}, got["Tunnel home"].Tags)
	assert.Len(t, got, 1+11+2+4+2, "no TXT record, no SaaS application and no route that turns everyone away")

	zone := "Zone example.com CONTAINS DNS Record "
	assert.Equal(t, []string{
		"Access Application API DEPENDS_ON DNS Record api.example.com (CNAME)",
		"Access Application Photos DEPENDS_ON DNS Record photos.example.com (CNAME)",
		"DNS Record books.example.com (CNAME) DEPENDS_ON DNS Record www.example.com (CNAME)",
		"Tunnel Route api.example.com DEPENDS_ON DNS Record api.example.com (CNAME)",
		"Tunnel Route books.example.com DEPENDS_ON DNS Record books.example.com (CNAME)",
		"Tunnel Route photos.example.com DEPENDS_ON DNS Record photos.example.com (CNAME)",
		"Tunnel attic DEPENDS_ON DNS Record attic.example.com (CNAME)",
		"Tunnel home CONTAINS Tunnel Route api.example.com",
		"Tunnel home CONTAINS Tunnel Route books.example.com",
		"Tunnel home CONTAINS Tunnel Route ghost.example.com",
		"Tunnel home CONTAINS Tunnel Route photos.example.com",
		"Tunnel home DEPENDS_ON DNS Record stray.example.com (CNAME)",
		"Tunnel home DEPENDS_ON DNS Record www.example.com (CNAME)",
		zone + "api.example.com (CNAME)", zone + "attic.example.com (CNAME)", zone + "blog.example.com (CNAME)", zone + "books.example.com (CNAME)", zone + "example.com (MX)",
		zone + "nas.example.com (A)", zone + "old.example.com (A)", zone + "photos.example.com (CNAME)", zone + "stray.example.com (CNAME)", zone + "vpn.example.com (A)", zone + "www.example.com (CNAME)",
	}, edges(t, res))
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: *got["Tunnel home"].MRN, MetricName: "connections", Value: 4})
	assert.Equal(t, "The tunnel has no service for this name. A load balancer or a Worker, which Marmot doesn't read, could still serve it", got["DNS Record stray.example.com (CNAME)"].Metadata["why"])
	assert.Equal(t, "No DNS record leads to this route. A load balancer, which Marmot doesn't read, could still serve it", got["Tunnel Route ghost.example.com"].Metadata["why"], "a Worker needs a record")
	assert.Equal(t, res, discoverFake(t, f, obj{"tags": []string{"home"}}), "a second run differs")
}

// missed returns what a run says it could not read: whose asset it is under, the type and the reason.
func missed(res *pluginsdk.DiscoveryResult) [][3]string {
	var out [][3]string
	for _, p := range res.NotRead {
		out = append(out, [3]string{p.Under, p.Type, p.Reason})
	}
	return out
}

// A refused part is named with the permission it needs and nothing of it is sent, so that Marmot keeps what it knew (R-PLUGIN-8).
func TestMissingPermission(t *testing.T) {
	const advice = " to the parts to leave out in the advanced settings."
	dns := [3]string{"", "DNS Record", "The token can't read the DNS records, which needs the permission DNS Read. Edit the token in Cloudflare to add it, or add dns" + advice}
	tunnels := [3]string{"", "Tunnel", "The token can't read the tunnels, which needs the permission Cloudflare Tunnel Read. Edit the token in Cloudflare to add it, or add tunnels" + advice}
	access := [3]string{"", "Access Application", "The token can't read the Access applications, which needs the permission Access: Apps and Policies Read. Edit the token in Cloudflare to add it, or add access" + advice}
	for path, want := range map[string][3]string{
		recordsPath: dns, tunnelsPath: tunnels, appsPath: access, tunnelsPath + "/" + homeID + "/configurations": tunnels, tunnelsPath + "/" + homeID + "/connections": tunnels,
	} {
		f := home(t)
		f.fail[path] = http.StatusForbidden
		res := discoverFake(t, f)
		assert.Equal(t, [][3]string{want}, missed(res), path)
		for _, a := range res.Assets {
			assert.NotEqual(t, want[1], a.Type, path)
			assert.False(t, want == tunnels && a.Type == "Tunnel Route", path)
			if want == tunnels {
				assert.NotContains(t, fmt.Sprint(a.Metadata["why"]), "no service for this name", path)
			}
		}
	}
	f := home(t)
	f.fail[tunnelsPath+"/"+homeID+"/connections"] = http.StatusForbidden
	all, _ := read[exposureAnswer](t, f, toolExposure, nil)
	assert.NotContains(t, strings.Join(all.Problems, "\n"), "but no DNS record leads there", "the records are there")

	f = home(t)
	f.fail[recordsPath], f.fail[tunnelsPath], f.fail[appsPath] = 403, 403, 403
	res := discoverFake(t, f)
	assert.Equal(t, [][3]string{access, dns, tunnels}, missed(res), "all that is missing is named at once")
	assert.Len(t, res.Assets, 1)
	res = discoverFake(t, f, obj{"leave_out": []string{"dns", " Tunnels", "access"}})
	assert.Empty(t, res.NotRead)
	assert.Len(t, res.Assets, 1)

	f = home(t)
	f.zone("second", "example.org")
	f.fail["/zones/second/dns_records"] = http.StatusForbidden
	res = discoverFake(t, f)
	require.Len(t, res.NotRead, 1)
	assert.Equal(t, "mrn://asset/zone/cloudflare/example.org", res.NotRead[0].Under)
	assert.Equal(t, "DNS Record", res.NotRead[0].Type)
	assert.Contains(t, res.NotRead[0].Reason, "The token can't read the DNS records of example.org, ")
	assert.Contains(t, edges(t, res), "Zone example.com CONTAINS DNS Record vpn.example.com (A)")

	// A Marmot that can't keep an unread part gets an error, so that it removes nothing.
	bin := plugintest.Build(t, "..")
	_, err := bin.Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "The token can't read the DNS records of example.org, ")
	_, err = bin.Discover(pluginsdk.AcceptNotRead(t.Context()), f.config())
	assert.NoError(t, err)
}

// A policy that rests on a rule group is judged by what is in it, once the token may read that.
func TestRuleGroups(t *testing.T) {
	named := func(id string) obj { return obj{"group": obj{"id": id}} }
	country := obj{"geo": obj{"country_code": canary}}
	for name, tc := range map[string]struct {
		groups func(*fakeCloudflare)
		want   string
	}{
		"named people":              {func(f *fakeCloudflare) { f.group("g", []obj{family}) }, whoAccess},
		"everyone":                  {func(f *fakeCloudflare) { f.group("g", []obj{everyone}) }, whoSignedIn},
		"people or a country":       {func(f *fakeCloudflare) { f.group("g", []obj{family, country}) }, whoSignedIn},
		"everyone among the family": {func(f *fakeCloudflare) { f.group("g", []obj{everyone}, family) }, whoAccess},
		"the account's own domain":  {func(f *fakeCloudflare) { f.group("g", []obj{{"email_domain": obj{"domain": "example.com"}}}) }, whoAccess},
		"a group of people inside":  {func(f *fakeCloudflare) { f.group("g", []obj{named("h")}); f.group("h", []obj{family}) }, whoAccess},
		"a group of all inside":     {func(f *fakeCloudflare) { f.group("g", []obj{family, named("h")}); f.group("h", []obj{everyone}) }, whoSignedIn},
		"a circle":                  {func(f *fakeCloudflare) { f.group("g", []obj{family, named("h")}); f.group("h", []obj{named("g")}) }, whoUnknown},
		"a device check":            {func(f *fakeCloudflare) { f.group("g", []obj{{"device_posture": obj{"integration_uid": canary}}}) }, whoUnknown},
		"nothing":                   {func(f *fakeCloudflare) { f.group("g", []obj{}) }, whoUnknown},
		"a group that isn't there":  {func(f *fakeCloudflare) { f.group("other", []obj{family}) }, whoUnknown},
	} {
		f := home(t)
		tc.groups(f)
		f.app("app-books", "Books", "self_hosted", []obj{policyOf("Readers", "allow", named("g"))}, public("books.example.com"))
		res := discoverFake(t, f)
		assert.Equal(t, tc.want, byName(t, res)["DNS Record books.example.com (CNAME)"].Metadata["who_can_reach"], name)
		assert.Empty(t, res.NotRead)
		data, err := json.Marshal(res)
		require.NoError(t, err)
		assert.NotContains(t, string(data), canary, name)
	}

	// Without the permission nothing is missing. The answer says what would settle it.
	f := home(t)
	f.app("app-books", "Books", "self_hosted", []obj{policyOf("Readers", "allow", named("g"))}, public("books.example.com"))
	f.fail[groupsPath] = http.StatusForbidden
	res := discoverFake(t, f)
	assert.Empty(t, res.NotRead)
	books := byName(t, res)["DNS Record books.example.com (CNAME)"].Metadata
	assert.Equal(t, whoUnknown, books["who_can_reach"])
	assert.Contains(t, books["why"], "With the permission Access: Groups Read Marmot can look into it")
	f.fail[groupsPath] = http.StatusBadGateway
	_, err := (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "Cloudflare answered 502")

	f = home(t)
	discoverFake(t, f)
	assert.NotContains(t, strings.Join(f.calls, " "), "groups", "nobody asks for groups that no policy names")
}

func TestLeavingOut(t *testing.T) {
	f := home(t)
	f.fail[appsPath] = http.StatusForbidden
	got := byName(t, discoverFake(t, f, obj{"leave_out": []string{"access"}}))
	assert.Equal(t, whoUnknown, got["DNS Record books.example.com (CNAME)"].Metadata["who_can_reach"], "never open or safe on a guess")
	assert.Equal(t, whoAnyone, got["DNS Record vpn.example.com (A)"].Metadata["who_can_reach"], "Access has no say here")

	f = home(t)
	res := discoverFake(t, f, obj{"leave_out": []string{"dns"}})
	assert.NotContains(t, strings.Join(f.calls, " "), "dns_records")
	got = byName(t, res)
	assert.Equal(t, whoAccess, got["Tunnel Route photos.example.com"].Metadata["who_can_reach"])
	assert.Equal(t, whoAnyone, got["Tunnel Route ghost.example.com"].Metadata["who_can_reach"], "without the records a route is taken for published")
	assert.Contains(t, edges(t, res), "Access Application Photos DEPENDS_ON Tunnel Route photos.example.com")

	got = byName(t, discoverFake(t, home(t), obj{"leave_out": []string{"tunnels"}}))
	assert.Equal(t, whoAccess, got["DNS Record photos.example.com (CNAME)"].Metadata["who_can_reach"])
	assert.Equal(t, whoAnyone, got["DNS Record stray.example.com (CNAME)"].Metadata["who_can_reach"])
}

func TestAFailedReadFailsTheRun(t *testing.T) {
	for path := range home(t).data {
		f := home(t)
		f.fail[path] = 502
		_, err := (&Source{}).Discover(t.Context(), f.config())
		if assert.ErrorContains(t, err, "Cloudflare answered 502", path) {
			assert.NotContains(t, err.Error(), canary)
		}
	}
	f := home(t)
	f.fail[recordsPath] = 429
	_, err := (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "Try again in 42 seconds")

	for _, path := range []string{"/zones", recordsPath, tunnelsPath, appsPath} {
		f = home(t)
		f.data[path] = []obj{nil}
		_, err = (&Source{}).Discover(t.Context(), f.config())
		assert.ErrorContains(t, err, "in a form this plugin doesn't know", path)
	}

	f = home(t)
	f.data[tunnelsPath] = nil
	_, err = (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "without any data")
}

func TestToken(t *testing.T) {
	f := home(t)
	_, err := (&Source{}).Discover(t.Context(), f.config(obj{"api_token": "cfut_" + strings.Repeat("x", 40)}))
	assert.ErrorContains(t, err, "Cloudflare refused the token")
	f.data["/zones"] = []obj{}
	_, err = (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "the token sees no domain")
	for _, code := range []int{400, 401} {
		f.fail["/zones"] = code
		_, err = (&Source{}).Discover(t.Context(), f.config())
		assert.ErrorContains(t, err, "Cloudflare doesn't accept the token")
	}
}

// An account that never set Access up has no applications, which is no missing permission.
func TestAccessNeverSetUp(t *testing.T) {
	f := home(t)
	f.fail[appsPath], f.message = http.StatusForbidden, noAccessPhrase
	assert.Equal(t, whoAnyone, byName(t, discoverFake(t, f))["DNS Record photos.example.com (CNAME)"].Metadata["who_can_reach"])
}

func TestTunnelWithoutSettingsOrRemovedMeanwhile(t *testing.T) {
	f := home(t)
	f.data[tunnelsPath+"/"+homeID+"/configurations"] = obj{"tunnel_id": homeID, "source": "cloudflare", "config": nil}
	assert.Equal(t, whoUnknown, byName(t, discoverFake(t, f))["DNS Record photos.example.com (CNAME)"].Metadata["who_can_reach"])
	delete(f.data, tunnelsPath+"/"+homeID+"/configurations")
	delete(f.data, tunnelsPath+"/"+homeID+"/connections")
	res := discoverFake(t, f)
	assert.Equal(t, [][3]string{{"mrn://asset/tunnel/cloudflare/" + homeID, "", "Cloudflare lists the tunnel home and has no settings for it, so where it leads is unknown. If you never set it up, remove it in Cloudflare."}}, missed(res), "its routes are kept")
	assert.Equal(t, "unknown, because Cloudflare has no settings for it", byName(t, res)["Tunnel home"].Metadata["configured"])
	books, _ := read[nameAnswer](t, f, toolName, map[string]any{"name": "books.example.com"})
	assert.Equal(t, []string{"Cloudflare has no settings for the tunnel home, so where it leads is unknown"}, books.NotRead)
	assert.Equal(t, whoAnyone, books.Who, "settings that weren't read are not settings that aren't there")
	f.data[tunnelsPath+"/"+homeID+"/configurations"] = obj{"tunnel_id": homeID, "source": "local", "config": nil}
	assert.Contains(t, byName(t, discoverFake(t, f))["Tunnel home"].Metadata["configured"], "on the machine")
}

// Every page is read, and a list that comes up short fails.
func TestPages(t *testing.T) {
	f := newFake(t)
	for i := range 120 {
		f.zone(fmt.Sprintf("id%03d", i), fmt.Sprintf("d%03d.example", i))
	}
	assert.Len(t, discoverFake(t, f).Assets, 121)

	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(obj{"success": true, "result": []obj{{"id": "one", "name": "example.com"}}, "result_info": obj{"per_page": 1, "total_count": 3}})
	}))
	t.Cleanup(stuck.Close)
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"api_token": token, "api_url": stuck.URL})
	assert.ErrorContains(t, err, "listed only 1 and says there are more")
}

// The token goes only where the address says.
func TestRedirectIsNotFollowed(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	t.Cleanup(other.Close)
	f := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	t.Cleanup(f.Close)
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"api_token": token, "api_url": f.URL})
	assert.ErrorContains(t, err, "is not Cloudflare's API")
}

func TestNoSecretInTheCatalog(t *testing.T) {
	data, err := json.Marshal(discoverFake(t, home(t)))
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	assert.NotContains(t, string(data), token)
}

func TestConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		config obj
		says   string
	}{
		"no token":        {obj{}, "api_token"},
		"global key":      {obj{"api_token": "cfk_" + strings.Repeat("a", 48)}, "Global API Key"},
		"old global key":  {obj{"api_token": strings.Repeat("0a", 18) + "b"}, "Global API Key"},
		"tunnel token":    {obj{"api_token": "eyJhIjoiNWFiNGU5Z"}, "tunnel's connector"},
		"a whole line":    {obj{"api_token": "token " + canary}, "doesn't look like"},
		"plain http":      {obj{"api_token": token, "api_url": "http://api.example.com"}, "must start with https"},
		"password in url": {obj{"api_token": token, "api_url": "https://a:" + canary + "@api.example.com"}, "must look like"},
		"unknown part":    {obj{"api_token": token, "leave_out": []string{"zones"}}, "dns, tunnels and access"},
	} {
		_, err := (&Source{}).Validate(tc.config)
		if assert.ErrorContains(t, err, tc.says, name) {
			assert.NotContains(t, err.Error(), canary, name)
		}
	}
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"api_token": " Bearer " + token + "\n"})
	assert.NoError(t, err)
	for _, field := range Meta().ConfigSpec {
		assert.Equal(t, field.Name == "api_token", field.Group == "", "only the token is in view: %s", field.Name)
	}
}

func TestBuiltBinary(t *testing.T) {
	bin := plugintest.Build(t, "..")
	meta, err := bin.Meta(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "cloudflare", meta.ID)
	assert.NotEmpty(t, meta.MarmotVersion)
	for _, s := range meta.AssetSchemas {
		for _, field := range s.Fields {
			assert.NotEmpty(t, field.Description, s.DisplayName+"."+field.Name)
		}
	}
	res, err := bin.Discover(t.Context(), home(t).config())
	require.NoError(t, err)
	assert.Len(t, res.Assets, 20)
}
