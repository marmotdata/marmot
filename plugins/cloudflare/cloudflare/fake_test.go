package cloudflare

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// canary is planted wherever Cloudflare could return a secret or a person. It must never come out of the plugin.
	canary = "MARMOT_CANARY_7f3a91"
	token  = "cfut_0123456789abcdefghijABCDEFGHIJ0123456789abcdef12"

	accountID = "699d98642c564d2e855e9661899b7252"
	zoneID    = "023e105f4ecef8ad9ca31a8372d0c353"
	homeID    = "c1744f8b-faa1-48a4-9e5c-02ac921467fa"
	atticID   = "f70ff985-a4ef-4643-bbbc-4a0ed4fc8415"
)

type obj = map[string]any

// call is one call the plugin may make: its path in the published API description, the part it belongs to, the query keys it may carry and the fields of its answer the plugin reads.
type call struct {
	path   string
	part   part
	query  []string
	fields []string
}

// allowed is every call there is. The fake refuses any other, and published_test.go holds the list against Cloudflare's own description.
var allowed = []call{
	{"/zones", partZones, []string{"page", "per_page", "order"}, []string{"result[].id", "result[].name", "result[].status", "result[].type", "result[].paused", "result[].account.id", "result[].plan.name", "result[].permissions", "result_info.per_page", "result_info.total_count"}},
	{"/zones/{zone_id}/dns_records", partDNS, []string{"page", "per_page"}, []string{"result[].id", "result[].name", "result[].type", "result[].content", "result[].proxied", "result[].ttl", "result[].tags", "result[].private_routing", "result_info.per_page", "result_info.total_count"}},
	{"/accounts/{account_id}/cfd_tunnel", partTunnels, []string{"page", "per_page", "is_deleted"}, []string{"result[].id", "result[].name", "result[].status", "result[].config_src", "result_info.per_page", "result_info.total_count"}},
	{"/accounts/{account_id}/cfd_tunnel/{tunnel_id}/configurations", partTunnels, nil, []string{"result.source", "result.config.ingress[].hostname", "result.config.ingress[].path", "result.config.ingress[].service", "result.config.ingress[].originRequest.access.required", "result.config.originRequest.access.required"}},
	{"/accounts/{account_id}/cfd_tunnel/{tunnel_id}/connections", partTunnels, nil, []string{"result[].id", "result[].version", "result[].conns[].origin_ip"}},
	{"/accounts/{account_id}/access/apps", partAccess, []string{"page", "per_page"}, []string{"result[].id", "result[].name", "result[].type", "result[].domain", "result[].self_hosted_domains", "result[].destinations[].type", "result[].destinations[].uri", "result[].destinations[].overrides[].path_pattern", "result[].destinations[].overrides[].behavior", "result[].policies[].name", "result[].policies[].decision", "result[].policies[].precedence", "result[].policies[].include", "result[].policies[].exclude", "result[].policies[].require", "result_info.per_page", "result_info.total_count"}},
	{groupsCall, partAccess, []string{"page", "per_page"}, []string{"result[].id", "result[].include", "result[].require", "result_info.per_page", "result_info.total_count"}},
}

// groupsCall needs a permission of its own, which nobody has to give.
const groupsCall = "/accounts/{account_id}/access/groups"

var pathPart = regexp.MustCompile(`\\\{[a-z_]+\\\}`)

func (c call) matches(escapedPath string) bool {
	return regexp.MustCompile("^" + pathPart.ReplaceAllString(regexp.QuoteMeta(c.path), `[^/]+`) + "$").MatchString(escapedPath)
}

// fakeCloudflare stands in for the API as one token sees it. Its answers were written by hand from the published description.
type fakeCloudflare struct {
	*httptest.Server
	t     *testing.T
	mu    sync.Mutex
	calls []string
	// data answers a path, a list page by page.
	data map[string]any
	// fail answers a path with a status, and message is the text beside it.
	fail    map[string]int
	message string
	// pageSize is how many items a page holds when the call doesn't say.
	pageSize int
}

func newFake(t *testing.T) *fakeCloudflare {
	t.Helper()
	f := &fakeCloudflare{t: t, data: map[string]any{}, fail: map[string]int{}, message: "it broke: " + canary, pageSize: 1000}
	f.zone(zoneID, "example.com")
	f.data[tunnelsPath] = []obj{}
	f.data[appsPath] = []obj{}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

const (
	tunnelsPath = "/accounts/" + accountID + "/cfd_tunnel"
	appsPath    = "/accounts/" + accountID + "/access/apps"
	groupsPath  = "/accounts/" + accountID + "/access/groups"
	recordsPath = "/zones/" + zoneID + "/dns_records"
)

func (f *fakeCloudflare) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/client/v4")
	f.calls = append(f.calls, r.URL.RequestURI())
	i := slices.IndexFunc(allowed, func(c call) bool { return c.matches(path) })
	if r.Method != http.MethodGet || i < 0 {
		f.t.Errorf("the plugin made a call it may not: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	for key := range r.URL.Query() {
		if !slices.Contains(allowed[i].query, key) {
			f.t.Errorf("the plugin sent query key %q on %s", key, path)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	refuse := func(status int, message string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(obj{"success": false, "errors": []obj{{"code": 10000, "message": message}}, "messages": []obj{}, "result": nil})
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		refuse(http.StatusForbidden, f.message)
		return
	}
	if status, ok := f.fail[path]; ok {
		w.Header().Set("Retry-After", "42")
		refuse(status, f.message)
		return
	}
	data, ok := f.data[path]
	if !ok {
		refuse(http.StatusNotFound, f.message)
		return
	}
	answer := obj{"success": true, "errors": []obj{}, "messages": []obj{}, "result": data}
	if items, ok := data.([]obj); ok {
		page, size := number(r, "page", 1), number(r, "per_page", f.pageSize)
		from, to := min((page-1)*size, len(items)), min(page*size, len(items))
		answer["result"] = items[from:to]
		answer["result_info"] = obj{"page": page, "per_page": size, "count": to - from, "total_count": len(items)}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func number(r *http.Request, key string, or int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return n
	}
	return or
}

// config points a pipeline at the fake.
func (f *fakeCloudflare) config(extra ...obj) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"api_token": token, "api_url": f.URL + "/client/v4"}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	return raw
}

func (f *fakeCloudflare) zone(id, name string, extra ...obj) {
	z := obj{
		"id": id, "name": name, "status": "active", "type": "full", "paused": false, "plan": obj{"name": "Free Website"}, "permissions": []string{"#zone:read", "#dns_records:read"},
		"account": obj{"id": accountID, "name": canary}, "owner": obj{"id": canary, "name": canary, "type": "user"}, "verification_key": canary, "original_registrar": canary,
	}
	for _, e := range extra {
		maps.Copy(z, e)
	}
	zones, _ := f.data["/zones"].([]obj)
	f.data["/zones"] = append(zones, z)
	f.data["/zones/"+id+"/dns_records"] = []obj{}
}

func (f *fakeCloudflare) record(kind, name, content string, proxied bool, extra ...obj) {
	r := obj{
		"id": kind + name + content, "name": name, "type": kind, "content": content, "proxied": proxied, "ttl": 1, "tags": []string{},
		"comment": "the password is " + canary, "meta": obj{"note": canary}, "data": obj{"value": canary}, "settings": obj{"x": canary},
	}
	for _, e := range extra {
		maps.Copy(r, e)
	}
	f.data[recordsPath] = append(f.data[recordsPath].([]obj), r)
}

func (f *fakeCloudflare) tunnel(id, name, status, source string, config any, addresses ...string) {
	f.data[tunnelsPath] = append(f.data[tunnelsPath].([]obj), obj{
		"id": id, "name": name, "status": status, "config_src": source, "account_tag": accountID, "tun_type": "cfd_tunnel", "metadata": obj{"note": canary},
		// Cloudflare sends these two when a tunnel is made. They are what runs the tunnel.
		"token": canary, "credentials_file": obj{"AccountTag": canary, "TunnelSecret": canary},
	})
	connectors := []obj{}
	for i, ip := range addresses {
		connectors = append(connectors, obj{"id": strconv.Itoa(i), "version": "2026.11." + strconv.Itoa(i), "arch": "linux_amd64", "features": []string{canary}, "conns": []obj{{"origin_ip": ip, "client_id": canary}, {"origin_ip": ip}}})
	}
	f.data[tunnelsPath+"/"+id+"/connections"] = connectors
	if source != configuredLocally {
		f.data[tunnelsPath+"/"+id+"/configurations"] = obj{"tunnel_id": id, "source": source, "version": 3, "config": config}
	}
}

func route(host, service string, extra ...obj) obj {
	r := obj{"hostname": host, "service": service, "originRequest": obj{"caPool": canary, "httpHostHeader": canary, "originServerName": canary, "proxyType": canary}}
	for _, e := range extra {
		maps.Copy(r, e)
	}
	return r
}

func ingress(rules ...obj) obj {
	return obj{"ingress": rules, "originRequest": obj{"caPool": canary}, "warp-routing": obj{"enabled": false}}
}

func policyOf(name, decision string, include ...obj) obj {
	return obj{"id": canary, "name": name, "decision": decision, "precedence": 1, "include": include, "exclude": []obj{}, "require": []obj{}, "approval_groups": []obj{{"email_addresses": []string{canary}}}, "purpose_justification_prompt": canary}
}

var (
	everyone = obj{"everyone": obj{}}
	family   = obj{"email": obj{"email": canary + "@example.com"}}
)

func (f *fakeCloudflare) app(id, name, kind string, policies any, destinations ...obj) obj {
	a := obj{
		"id": id, "name": name, "type": kind, "aud": canary, "policies": policies, "destinations": destinations, "logo_url": "https://example.com/?key=" + canary, "custom_deny_url": canary,
		"saas_app": obj{"client_id": canary, "client_secret": canary}, "scim_config": obj{"authentication": obj{"scheme": "oauthbearertoken", "token": canary, "password": canary}}, "cors_headers": obj{"allowed_origins": []string{canary}},
	}
	f.data[appsPath] = append(f.data[appsPath].([]obj), a)
	return a
}

func (f *fakeCloudflare) group(id string, include []obj, require ...obj) {
	groups, _ := f.data[groupsPath].([]obj)
	f.data[groupsPath] = append(groups, obj{"id": id, "name": canary, "include": include, "exclude": []obj{family}, "require": require, "is_default": []obj{}})
}

func public(uri string, paths ...string) obj {
	overrides := []obj{}
	for _, p := range paths {
		overrides = append(overrides, obj{"path_pattern": p, "behavior": "public"})
	}
	return obj{"type": "public", "uri": uri, "overrides": overrides}
}

// home is one domain with a tunnel set up in Cloudflare, one set up on its machine, records that go straight to an address and Access in front of some names.
func home(t *testing.T) *fakeCloudflare {
	f := newFake(t)
	f.tunnel(homeID, "home", "healthy", "cloudflare", ingress(
		route("photos.example.com", "http://admin:"+canary+"@immich:2283"),
		route("books.example.com", "http://192.0.2.10:8083"),
		route("api.example.com", "https://media.lan", obj{"path": "^/v1"}),
		route("api.example.com", "unix:/run/api.sock"),
		route("ghost.example.com", "http://ghost:2368"),
		obj{"service": "http_status:404"},
	), "203.0.113.7", "203.0.113.7")
	f.tunnel(atticID, "attic", "down", "local", nil)
	f.record("CNAME", "photos.example.com", homeID+".cfargotunnel.com", true)
	f.record("CNAME", "books.example.com", homeID+".cfargotunnel.com", true)
	f.record("CNAME", "api.example.com", homeID+".cfargotunnel.com", true)
	f.record("CNAME", "stray.example.com", homeID+".cfargotunnel.com", true)
	f.record("CNAME", "attic.example.com", atticID+".cfargotunnel.com", true)
	f.record("A", "vpn.example.com", "203.0.113.7", false, obj{"ttl": 300, "tags": []string{"owner:home"}})
	f.record("A", "old.example.com", "198.51.100.9", false)
	f.record("A", "nas.example.com", "192.168.1.5", false)
	f.record("CNAME", "www.example.com", "books.example.com", true)
	f.record("CNAME", "blog.example.com", "hosting.example.net", false)
	f.record("MX", "example.com", "mx1.example.net", false)
	f.record("MX", "example.com", "mx2.example.net", false)
	f.record("TXT", "example.com", "verification="+canary, false)
	relatives := policyOf("Family", "allow", family, family)
	relatives["require"] = []obj{{"geo": obj{"country_code": canary}}}
	f.app("app-photos", "Photos", "self_hosted", []obj{relatives}, public("photos.example.com"))
	f.app("app-api", "API", "self_hosted", []obj{policyOf("Machines", "non_identity", obj{"service_token": obj{"token_id": canary}})}, public("api.example.com", "/health"))
	f.app("app-wiki", "Wiki", "saas", []obj{policyOf("Everyone", "allow", everyone)})
	return f
}
