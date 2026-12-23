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
		"Tunnel home DEPENDS_ON DNS Record stray.example.com (CNAME)",
		"Tunnel home DEPENDS_ON DNS Record www.example.com (CNAME)",
		"Tunnel home DEPENDS_ON Tunnel Route api.example.com",
		"Tunnel home DEPENDS_ON Tunnel Route books.example.com",
		"Tunnel home DEPENDS_ON Tunnel Route ghost.example.com",
		"Tunnel home DEPENDS_ON Tunnel Route photos.example.com",
		zone + "api.example.com (CNAME)", zone + "attic.example.com (CNAME)", zone + "blog.example.com (CNAME)", zone + "books.example.com (CNAME)", zone + "example.com (MX)",
		zone + "nas.example.com (A)", zone + "old.example.com (A)", zone + "photos.example.com (CNAME)", zone + "stray.example.com (CNAME)", zone + "vpn.example.com (A)", zone + "www.example.com (CNAME)",
	}, edges(t, res))
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: *got["Tunnel home"].MRN, MetricName: "connections", Value: 4})
	assert.Equal(t, "The tunnel has no service for this name. A load balancer or a Worker, which Marmot doesn't read, could still serve it", got["DNS Record stray.example.com (CNAME)"].Metadata["why"])
	assert.Equal(t, "No DNS record leads to this route. A load balancer, which Marmot doesn't read, could still serve it", got["Tunnel Route ghost.example.com"].Metadata["why"], "a Worker needs a record")
	assert.Equal(t, res, discoverFake(t, f, obj{"tags": []string{"home"}}), "a second run differs")
}

// A run with less than it should read would remove the rest from the catalog, so it fails and names the permission (R-PLUGIN-8).
func TestMissingPermission(t *testing.T) {
	for path, says := range map[string]string{
		recordsPath: "DNS Read", tunnelsPath: "Cloudflare Tunnel Read", appsPath: "Access: Apps and Policies Read",
		tunnelsPath + "/" + homeID + "/configurations": "Cloudflare Tunnel Read", tunnelsPath + "/" + homeID + "/connections": "Cloudflare Tunnel Read",
	} {
		f := home(t)
		f.fail[path] = http.StatusForbidden
		_, err := (&Source{}).Discover(t.Context(), f.config())
		require.ErrorContains(t, err, "needs the permission "+says, path)
		assert.ErrorContains(t, err, "The catalog keeps what it knew")
		assert.NotContains(t, err.Error(), canary)
	}
	f := home(t)
	f.fail[recordsPath], f.fail[tunnelsPath], f.fail[appsPath] = 403, 403, 403
	_, err := (&Source{}).Discover(t.Context(), f.config())
	for _, says := range []string{"DNS Read", "Cloudflare Tunnel Read", "Access: Apps and Policies Read", "add access and dns and tunnels to the parts to leave out"} {
		assert.ErrorContains(t, err, says, "all that is missing is named at once")
	}
	got := byName(t, discoverFake(t, f, obj{"leave_out": []string{"dns", " Tunnels", "access"}}))
	assert.Len(t, got, 1)
}

func TestMissingPermissionOnOneDomain(t *testing.T) {
	f := home(t)
	f.zone("second", "example.org")
	f.fail["/zones/second/dns_records"] = http.StatusForbidden
	_, err := (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "can't read the DNS records of example.org")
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
	_, err := (&Source{}).Discover(t.Context(), f.config())
	assert.ErrorContains(t, err, "lists the tunnel home and has no settings for it", "a run that went on would remove its routes")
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
