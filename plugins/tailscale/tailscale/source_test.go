package tailscale

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tailnetMRN = "mrn://asset/tailnet/tailscale/tail1a2b3c.ts.net"
	policyMRN  = "mrn://asset/access-policy/tailscale/tail1a2b3c.ts.net"
	nasMRN     = "mrn://asset/device/tailscale/nnas1cntrl"
	phoneMRN   = "mrn://asset/device/tailscale/nphone1cntrl"
)

func run(t *testing.T, f *fakeTailscale, extra ...obj) (map[string]pluginsdk.Asset, *pluginsdk.DiscoveryResult, error) {
	t.Helper()
	res, err := (&Source{}).Discover(t.Context(), f.config(extra...))
	if err != nil {
		assert.NotContains(t, err.Error(), canary)
		return nil, nil, err
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	assert.NotContains(t, string(data), "tskey-")
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		require.NotContains(t, out, *a.MRN)
		out[*a.MRN] = a
	}
	return out, res, nil
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	assets, res, err := run(t, f)
	require.NoError(t, err)
	require.Len(t, assets, 4)

	assert.Equal(t, map[string]any{"dns_name": "tail1a2b3c.ts.net"}, assets[tailnetMRN].Metadata)
	nas := assets[nasMRN]
	assert.Equal(t, "nas", *nas.Name)
	assert.Equal(t, map[string]any{
		"dns_name": "nas.tail1a2b3c.ts.net", "hostname": "nas", "addresses": []any{"fd7a:115c:a1e0::1", "100.64.0.1"}, "os": "linux", "tailscale_tags": []any{"tag:server"},
		"key_expires": "never", "client_version": "1.94.1", "update_available": false, "subnet_routes": []any{"192.0.2.0/24"}, "exit_node": true, "routes_waiting": []any{"198.51.100.0/24"},
		"ssh_enabled": false, "blocks_incoming": false, "authorized": true, "shared_in": false, "ephemeral": false, "added": "2026-01-02T03:04:05Z",
	}, nas.Metadata)
	assert.Equal(t, "ada@example.com", assets[phoneMRN].Metadata["owner"])
	assert.Equal(t, false, assets[phoneMRN].Metadata["exit_node"])

	assert.Equal(t, map[string]any{
		"version": "e0b2816b418b3f26", "rule_count": 4.0, "test_count": 1.0, "managed_elsewhere": false,
		"rules": []any{
			"group:family can reach tag:server:443, printer:631",
			"ada@example.com can reach *:* over tcp",
			"autogroup:member can reach tag:server on tcp:8096 and use example.com/cap/media",
			"tag:server can reach autogroup:internet on * through tag:server if the device meets posture:new",
		},
		"ssh_rules": []any{"autogroup:member can use SSH to tag:server as autogroup:nonroot, root after signing in again"},
		"hosts":     []any{"printer is 192.0.2.7"}, "groups": []any{"group:family"}, "policy_tags": []any{"tag:server"},
	}, assets[policyMRN].Metadata)

	assert.ElementsMatch(t, []string{
		tailnetMRN + " CONTAINS " + policyMRN,
		tailnetMRN + " CONTAINS " + nasMRN,
		tailnetMRN + " CONTAINS " + phoneMRN,
		"mrn://asset/host/docker/nas DEPENDS_ON " + nasMRN,
		"mrn://asset/node/proxmox/nas DEPENDS_ON " + nasMRN,
	}, edges(res))
}

func TestDiscoverIsTheSameTwice(t *testing.T) {
	f := newFake(t)
	_, first, err := run(t, f)
	require.NoError(t, err)
	slices.Reverse(f.devices.([]obj))
	_, second, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, first, second)
}

func TestLinksToMachines(t *testing.T) {
	machine := func(id, name, host, os string, more obj) obj {
		return (&fakeTailscale{}).device(id, name, host, os, more)
	}
	f := newFake(t)
	f.devices = []obj{
		machine("n1", "a", "twin", "linux", nil), machine("n2", "b", "TWIN", "linux", nil),
		machine("n3", "c", "desk", "windows", nil), machine("n4", "d", "shared", "linux", obj{"isExternal": true}),
		machine("n5", "e", "", "linux", nil), machine("n6", "f", "tv", "tvOS", nil), machine("n7", "g", "localhost", "linux", nil),
	}
	_, res, err := run(t, f, obj{"zone": "here", "docker_zone": "-", "proxmox_zone": "rack"})
	require.NoError(t, err)
	var across []string
	for _, e := range edges(res) {
		if strings.Contains(e, "docker") || strings.Contains(e, "proxmox") {
			across = append(across, e)
		}
	}
	assert.Equal(t, []string{"mrn://asset/host/docker/desk DEPENDS_ON mrn://asset/device/tailscale@here/n3"}, across)
	for _, a := range res.Assets {
		assert.Contains(t, a.Providers, "Tailscale", "only edges may name another plugin's asset")
	}

	f.devices = []obj{machine("n1", "a", "pve", "linux", nil)}
	_, res, err = run(t, f, obj{"zone": "here", "proxmox_zone": "rack"})
	require.NoError(t, err)
	assert.Contains(t, edges(res), "mrn://asset/node/proxmox@rack/pve DEPENDS_ON mrn://asset/device/tailscale@here/n1")
	assert.Contains(t, edges(res), "mrn://asset/host/docker@here/pve DEPENDS_ON mrn://asset/device/tailscale@here/n1")
}

func TestIDsThatDifferOnlyInCase(t *testing.T) {
	f := newFake(t)
	f.devices = []obj{f.device("nAb", "a", "a", "linux", nil), f.device("naB", "b", "b", "linux", nil)}
	assets, _, err := run(t, f)
	require.NoError(t, err)
	assert.Len(t, assets, 4)
}

func TestStatistics(t *testing.T) {
	f := newFake(t)
	f.devices = []obj{
		f.device("n1", "a", "a", "linux", nil),
		f.device("n2", "b", "b", "linux", obj{"connectedToControl": false, "lastSeen": time.Now().Add(-49 * time.Hour).Format(time.RFC3339)}),
		f.device("n3", "c", "c", "linux", obj{"connectedToControl": nil, "lastSeen": "", "created": "", "expires": "0001-01-01T00:00:00Z"}),
	}
	assets, res, err := run(t, f)
	require.NoError(t, err)
	got := map[string]float64{}
	for _, s := range res.Statistics {
		got[s.AssetMRN[len("mrn://asset/device/tailscale/"):]+" "+s.MetricName] = s.Value
	}
	assert.Equal(t, map[string]float64{"n1 online": 1, "n1 days_offline": 0, "n2 online": 0, "n2 days_offline": 2}, got)
	assert.NotContains(t, assets["mrn://asset/device/tailscale/n3"].Metadata, "key_expires")
}

func TestMissingRights(t *testing.T) {
	for name, tc := range map[string]struct {
		scope any
		lacks string
	}{
		"no policy scope":     {scopeDevices, scopePolicy + " and " + scopePosture},
		"scopes not reported": {nil, scopePolicy + " and " + scopePosture},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.scope = tc.scope
			f.fail["acl"] = http.StatusForbidden
			assets, res, err := run(t, f)
			require.NoError(t, err)
			require.Len(t, assets, 3)
			assert.NotContains(t, assets, policyMRN, "it counts as read when it is sent")
			for _, e := range res.Lineage {
				assert.NotEqual(t, policyMRN, e.Target)
			}
			require.Len(t, res.NotRead, 1)
			assert.Equal(t, policyMRN, res.NotRead[0].Under)
			assert.Contains(t, res.NotRead[0].Reason, "lacks the scope "+tc.lacks)
		})
	}

	t.Run("no right to the devices", func(t *testing.T) {
		f := newFake(t)
		f.scope = "dns:read"
		_, _, err := run(t, f)
		require.ErrorContains(t, err, "Make one with the scope devices:core:read")
	})
}

func TestMoreRightsThanNeeded(t *testing.T) {
	for scope, want := range map[string]string{
		threeScopes: "",
		threeScopes + " devices:core policy_file": "can change your tailnet (devices:core, policy_file)",
		"all":      "can change your tailnet (all)",
		"all:read": "can read more than Marmot needs (all:read)",
		threeScopes + " <script> tskey-api-" + canary: "",
	} {
		f := newFake(t)
		f.scope = scope
		assets, _, err := run(t, f)
		require.NoError(t, err, scope)
		if want == "" {
			assert.NotContains(t, assets[tailnetMRN].Metadata, "credential_warning")
			continue
		}
		assert.Contains(t, assets[tailnetMRN].Metadata["credential_warning"], want)
	}
}

// Anything that fails without being a missing right must fail the run, or what could not be read would be wiped.
func TestFailuresFailTheRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fakeTailscale)
	}{
		{"devices", func(f *fakeTailscale) { f.fail["devices"] = 500 }},
		{"no list of devices", func(f *fakeTailscale) { f.devices = nil }},
		{"a device without an ID", func(f *fakeTailscale) { f.devices = []obj{{"name": canary}} }},
		{"policy", func(f *fakeTailscale) { f.fail["acl"] = 502 }},
		{"policy refused although allowed", func(f *fakeTailscale) { f.fail["acl"] = 403 }},
		{"policy in another form", func(f *fakeTailscale) { f.policy = canary }},
		{"policy with another kind of value", func(f *fakeTailscale) { f.policy = `{"acls": "` + canary + `"}` }},
		{"settings", func(f *fakeTailscale) { f.fail["settings"] = 500 }},
		{"slow down", func(f *fakeTailscale) { f.fail["acl"] = 429 }},
		{"sign-in", func(f *fakeTailscale) { f.fail["oauth/token"] = 500 }},
		{"no device", func(f *fakeTailscale) { f.devices = []obj{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			tc.set(f)
			_, _, err := run(t, f)
			require.Error(t, err)
		})
	}
}

func TestWrongSecret(t *testing.T) {
	f := newFake(t)
	_, _, err := run(t, f, obj{"client_secret": "tskey-client-other-" + canary})
	require.ErrorIs(t, err, errSignIn)
	assert.Len(t, f.calls, 1)
}

func TestRedirectIsNotFollowed(t *testing.T) {
	other := newFake(t)
	f := newFake(t)
	f.Config.Handler = http.RedirectHandler(other.URL+"/api/v2/oauth/token", http.StatusTemporaryRedirect)
	_, _, err := run(t, f)
	require.Error(t, err)
	assert.Empty(t, other.calls)
}

func TestManagedElsewhere(t *testing.T) {
	f := newFake(t)
	f.setting = obj{"aclsExternallyManagedOn": true, "aclsExternalLink": "https://me:" + canary + "@git.example.com/home/policy?token=" + canary + "#" + canary}
	assets, _, err := run(t, f)
	require.NoError(t, err)
	assert.Equal(t, true, assets[policyMRN].Metadata["managed_elsewhere"])
	assert.Equal(t, "https://git.example.com/home/policy", assets[policyMRN].Metadata["managed_at"])
}

func TestName(t *testing.T) {
	f := newFake(t)
	f.devices = append(f.devices.([]obj), f.device("n9", "x", "x", "linux", obj{"name": "x.other.ts.net", "isExternal": true}))
	assets, _, err := run(t, f, obj{"name": "home"})
	require.NoError(t, err)
	assert.Contains(t, assets, "mrn://asset/tailnet/tailscale/home")
	assert.Equal(t, "tail1a2b3c.ts.net", assets["mrn://asset/tailnet/tailscale/home"].Metadata["dns_name"])
}

func TestConfig(t *testing.T) {
	base := pluginsdk.RawConfig{"client_id": "kTEST1CNTRL", "client_secret": secret}
	_, err := (&Source{}).Validate(base)
	require.NoError(t, err)
	for name, bad := range map[string]obj{
		"no secret":             {"client_secret": ""},
		"secret as the ID":      {"client_id": secret},
		"an access token":       {"client_secret": "tskey-api-" + canary},
		"an auth key":           {"client_secret": "tskey-auth-" + canary},
		"plain http":            {"api_url": "http://192.0.2.1"},
		"a name over http":      {"api_url": "http://localhost.example.com"},
		"a password in the URL": {"api_url": "https://me:" + canary + "@example.com"},
		"not an address":        {"api_url": canary},
	} {
		raw := pluginsdk.RawConfig{}
		for _, m := range []map[string]any{base, bad} {
			for k, v := range m {
				raw[k] = v
			}
		}
		_, err := (&Source{}).Validate(raw)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), canary, name)
	}
	config, err := parseConfig(base)
	require.NoError(t, err)
	assert.Equal(t, defaultAPI, config.APIURL)
}

// Two fields in view: every other one is in the group the form keeps folded.
func TestFieldsInView(t *testing.T) {
	var view []string
	for _, field := range Meta().ConfigSpec {
		if field.Group != "Advanced" {
			view = append(view, field.Name)
		}
	}
	assert.Equal(t, []string{"client_id", "client_secret"}, view)
}

func TestPolicySaysWhatItsRulesLeaveOpen(t *testing.T) {
	const grants = `"grants": [{"src": ["a@example.com"], "dst": ["b@example.com"], "ip": ["*"]}]`
	for text, want := range map[string]any{
		`{"acls": []}`:                 noAccess,
		`{"acls": [], "grants": []}`:   noAccess,
		`{` + grants + `}`:             nil, // The console converts acls to equivalent grants and removes acls.
		`{"grants": []}`:               unclearAccess,
		`{"acls": [], ` + grants + `}`: nil,
		`{}`:                           nil,
	} {
		f := newFake(t)
		f.policy = text
		assets, _, err := run(t, f)
		require.NoError(t, err)
		assert.Equal(t, want, assets[policyMRN].Metadata["rules_note"], text)
	}
}
