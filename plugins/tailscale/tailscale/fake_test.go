package tailscale

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// canary is planted wherever Tailscale could return a secret. It must never come out of the plugin.
	canary = "MARMOT_CANARY_7f3a91"
	secret = "tskey-client-kTEST1CNTRL-" + canary
	bearer = "tskey-api-kTEST2CNTRL-" + canary

	threeScopes = scopeDevices + " " + scopePolicy + " " + scopePosture
)

type obj = map[string]any

// call is one call the plugin may make: its path and query as a request has them, its content type and what it accepts.
type call struct{ method, path, contentType, accept string }

// allowed is every call there is, and the list of rights the README asks for follows from it. The fake refuses any other.
var allowed = map[call]bool{
	{"POST", "/api/v2/oauth/token", "application/x-www-form-urlencoded", jsonType}: true,
	{"GET", "/api/v2/tailnet/-/devices?fields=all", "", jsonType}:                  true,
	{"GET", "/api/v2/tailnet/-/acl", "", hujsonType}:                               true,
	{"GET", "/api/v2/tailnet/-/settings", "", jsonType}:                            true,
	{"POST", "/api/v2/tailnet/-/acl/validate", hujsonType, jsonType}:               true,
	{"POST", "/api/v2/tailnet/-/acl/validate", jsonType, jsonType}:                 true,
}

// fakeTailscale stands in for the Tailscale API. Its answers were written by hand from the published description.
type fakeTailscale struct {
	*httptest.Server
	mu      sync.Mutex
	t       *testing.T
	calls   []string
	scope   any
	devices any
	policy  string
	etag    string
	setting obj
	// fail answers a path with a status.
	fail map[string]int
	// check answers a check of a policy or of tests.
	check func(contentType, body string) any
}

func newFake(t *testing.T) *fakeTailscale {
	t.Helper()
	f := &fakeTailscale{t: t, scope: threeScopes, fail: map[string]int{}, policy: homePolicy, etag: `"e0b2816b418b3f26"`, setting: obj{"aclsExternallyManagedOn": false, "aclsExternalLink": "", "devicesApprovalOn": true}}
	f.check = func(string, string) any { return nil }
	f.devices = []obj{
		f.device("nNAS1CNTRL", "nas", "Nas.home.example", "linux", obj{"tags": []string{"tag:server"}, "keyExpiryDisabled": true, "addresses": []string{"fd7a:115c:a1e0::1", "100.64.0.1"},
			"advertisedRoutes": []string{"192.0.2.0/24", "0.0.0.0/0", "::/0", "198.51.100.0/24"}, "enabledRoutes": []string{"192.0.2.0/24", "0.0.0.0/0", "::/0", "203.0.113.0/24"}}),
		f.device("nPHONE1CNTRL", "phone", "localhost", "iOS", obj{"addresses": []string{"100.64.0.2"}}),
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// device is a device with a secret in every field that can hold one or that says too much about a person.
func (f *fakeTailscale) device(id, name, hostname, os string, more obj) obj {
	d := obj{
		"nodeId": id, "id": "12345", "name": name + ".tail1a2b3c.ts.net", "hostname": hostname, "os": os, "user": "ada@example.com", "tags": []string{},
		"addresses": []string{"100.64.0.9"}, "authorized": true, "isExternal": false, "isEphemeral": false, "clientVersion": "1.94.1", "updateAvailable": false,
		"created": "2026-01-02T03:04:05Z", "expires": time.Now().Add(100 * 24 * time.Hour).UTC().Format(time.RFC3339), "keyExpiryDisabled": false,
		"connectedToControl": true, "blocksIncomingConnections": false, "sshEnabled": false, "tailnetLockError": "", "advertisedRoutes": []string{}, "enabledRoutes": []string{},
		"machineKey": "mkey:" + canary, "nodeKey": "nodekey:" + canary, "tailnetLockKey": "tlpub:" + canary,
		"postureIdentity":    obj{"serialNumbers": []string{canary}, "hardwareAddresses": []string{canary}},
		"clientConnectivity": obj{"endpoints": []string{canary + ":41641"}, "derp": canary},
		"distro":             obj{"name": canary},
	}
	maps.Copy(d, more)
	return d
}

func (f *fakeTailscale) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	if !allowed[call{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("Accept")}] {
		f.t.Errorf("the plugin made a call it may not: %s %s (%s, %s)", r.Method, r.URL, r.Header.Get("Content-Type"), r.Header.Get("Accept"))
		w.WriteHeader(http.StatusTeapot)
		return
	}
	body, _ := io.ReadAll(r.Body)
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "tailnet/-/")
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if status, ok := f.fail[name]; ok {
		answer(status, obj{"message": "it broke: " + canary})
		return
	}
	if name == "oauth/token" {
		if string(body) != "client_id=kTEST1CNTRL&client_secret="+secret+"&grant_type=client_credentials" {
			answer(http.StatusUnauthorized, obj{"message": "API token invalid " + canary})
			return
		}
		answer(http.StatusOK, obj{"access_token": bearer, "token_type": "Bearer", "expires_in": 3600, "scope": f.scope})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+bearer {
		answer(http.StatusUnauthorized, obj{"message": canary})
		return
	}
	// Tailscale refuses what the credential has no scope for.
	needed := map[string]string{"devices": scopeDevices, "acl": scopePolicy, "acl/validate": scopePolicy, "settings": scopePolicy}[name]
	if scope, ok := f.scope.(string); ok && !(&client{scopes: strings.Fields(scope)}).holds(needed) {
		answer(http.StatusForbidden, obj{"message": canary})
		return
	}
	switch name {
	case "devices":
		answer(http.StatusOK, obj{"devices": f.devices})
	case "acl":
		w.Header().Set("Etag", f.etag)
		_, _ = w.Write([]byte(f.policy))
	case "settings":
		answer(http.StatusOK, f.setting)
	case "acl/validate":
		if v := f.check(r.Header.Get("Content-Type"), string(body)); v != nil {
			answer(http.StatusOK, v)
		}
	}
}

func (c *client) holds(scope string) bool { held, _ := c.may(scope); return held }

func (f *fakeTailscale) config(extra ...obj) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"client_id": "kTEST1CNTRL", "client_secret": secret, "api_url": f.URL}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	return raw
}

// homePolicy has a secret in every place that is not a rule: comments, application settings, posture messages and node attributes.
const homePolicy = `// password ` + canary + `
{
	"groups": {"group:family": ["ada@example.com", "ben@example.com"]}, /* ` + canary + ` */
	"hosts": {"printer": "192.0.2.7"},
	"tagOwners": {"tag:server": ["autogroup:admin"]},
	"acls": [
		{"action": "accept", "src": ["group:family"], "dst": ["tag:server:443", "printer:631"]}, // ` + canary + `
		{"action": "accept", "users": ["ada@example.com"], "ports": ["*:*"], "proto": "tcp"},
	],
	"grants": [
		{"src": ["autogroup:member"], "dst": ["tag:server"], "ip": ["tcp:8096"], "app": {"example.com/cap/media": [{"token": "` + canary + `"}]}},
		{"src": ["tag:server"], "dst": ["autogroup:internet"], "ip": ["*"], "via": ["tag:server"], "srcPosture": ["posture:new"]},
	],
	"ssh": [{"action": "check", "src": ["autogroup:member"], "dst": ["tag:server"], "users": ["autogroup:nonroot", "root"], "acceptEnv": ["` + canary + `"]}],
	"postures": {"posture:new": {"assertions": ["node:os == 'linux'"], "onFailure": {"endUserMessage": "` + canary + `"}}},
	"nodeAttrs": [{"target": ["*"], "attr": ["` + canary + `"]}],
	"tests": [{"src": "ben@example.com", "accept": ["tag:server:443"], "deny": ["tag:server:22"]}],
	"` + canary + `": true,
}`
