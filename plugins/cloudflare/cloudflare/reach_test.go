package cloudflare

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cname(e *estate, host string, extra ...func(*record)) {
	r := record{ID: host, Name: host, Type: "CNAME", Content: homeID + ".cfargotunnel.com", Proxied: true}
	for _, f := range extra {
		f(&r)
	}
	e.records["z"] = append(e.records["z"], r)
}

// small is one domain with one tunnel that publishes the given rules.
func small(rules ...rule) *estate {
	return &estate{
		zones: []zone{{ID: "z", Name: "example.com", Status: "active", Type: "full"}}, records: map[string][]record{}, left: map[part]bool{},
		tunnels: []*tunnel{{ID: homeID, Name: "home", Status: "healthy", Source: "cloudflare", rules: append(rules, rule{Service: "http_status:404"})}},
	}
}

func guard(name, uri string, policies ...policy) *application {
	return &application{ID: name, Name: name, Type: "self_hosted", Domain: uri, Policies: &policies}
}

var (
	letsFamilyIn = policy{Decision: "allow", Include: []condition{"email"}}
	letsAllPast  = policy{Decision: "bypass", Include: []condition{"everyone"}}
	app          = rule{Hostname: "app.example.com", Service: "http://app:80"}
)

func TestWhoGetsPastAnApplication(t *testing.T) {
	for name, tc := range map[string]struct {
		policies []policy
		want     string
	}{
		"nobody is let in by default":          {nil, whoNobody},
		"only turned away":                     {[]policy{{Decision: "deny", Include: []condition{"geo"}}}, whoNobody},
		"named people":                         {[]policy{letsFamilyIn}, whoAccess},
		"everyone who signs in":                {[]policy{{Decision: "allow", Include: []condition{"everyone"}}}, whoSignedIn},
		"any account of a sign-in method":      {[]policy{{Decision: "allow", Include: []condition{"login_method"}}}, whoSignedIn},
		"a country or named people":            {[]policy{{Decision: "allow", Include: []condition{"email", "geo"}}}, whoSignedIn},
		"everyone, but only named people":      {[]policy{{Decision: "allow", Include: []condition{"everyone"}, Require: []condition{"email"}}}, whoAccess},
		"everyone, but only from one country":  {[]policy{{Decision: "allow", Include: []condition{"everyone"}, Require: []condition{"geo"}}}, whoSignedIn},
		"everyone except some":                 {[]policy{{Decision: "allow", Include: []condition{"everyone"}, Exclude: []condition{"email"}}}, whoSignedIn},
		"past for everyone":                    {[]policy{letsFamilyIn, letsAllPast}, whoAnyone},
		"past for everyone except a country":   {[]policy{{Decision: "bypass", Include: []condition{"everyone"}, Exclude: []condition{"geo"}}}, whoAnyone},
		"past for a country":                   {[]policy{{Decision: "bypass", Include: []condition{"geo"}}}, whoPartly},
		"past from an address":                 {[]policy{{Decision: "bypass", Include: []condition{"ip"}}}, whoAccess},
		"a service token":                      {[]policy{{Decision: "non_identity", Include: []condition{"service_token"}}}, whoAccess},
		"a service policy that anyone matches": {[]policy{{Decision: "non_identity", Include: []condition{"everyone"}}}, whoAnyone},
	} {
		got, why := guard("App", "app.example.com", tc.policies...).who()
		assert.Equal(t, tc.want, got, name)
		assert.NotEmpty(t, why, name)
	}
	unseen := &application{Type: "self_hosted"}
	got, _ := unseen.who()
	assert.Equal(t, whoUnknown, got, "policies that weren't sent are not policies that aren't there")
}

func TestCovers(t *testing.T) {
	for _, tc := range []struct {
		app, host string
		want      bool
	}{
		// Cloudflare's own examples, from its page on application paths.
		{"*.example.com", "alpha.example.com", true}, {"*.example.com", "example.com", false}, {"*.example.com", "foo.bar.example.com", false},
		{"*.test.example.com", "alpha.test.example.com", true}, {"*.test.example.com", "test.example.com", false},
		{"*test.example.com", "test.example.com", true}, {"*test.example.com", "alphatest.example.com", true}, {"*test.example.com", "beta.test.example.com", false},
		{"example.com", "alpha.example.com", false}, {"example.com/*", "example.com", true}, {"https://Example.com/", "example.com", true},
		{"*.example.com", "*.example.com", true}, {"a*.example.com", "*.example.com", false}, {"app.example.com", "*.example.com", false},
	} {
		covers := guard("App", tc.app).covers()
		require.Len(t, covers, 1)
		assert.Equal(t, tc.want, covers[0].covers(tc.host), "%s and %s", tc.app, tc.host)
	}
	assert.Empty(t, (&application{Type: "bookmark", Domain: "app.example.com"}).covers(), "a bookmark protects nothing")
}

func TestReach(t *testing.T) {
	wild := rule{Hostname: "*.example.com", Service: "http://proxy:80"}
	for name, tc := range map[string]struct {
		rules  []rule
		change func(*estate)
		host   string
		want   string
	}{
		"nothing in front": {[]rule{app}, func(e *estate) { cname(e, "app.example.com") }, "app.example.com", whoAnyone},
		"an app in front": {[]rule{app}, func(e *estate) {
			cname(e, "app.example.com")
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn)}
		}, "app.example.com", whoAccess},
		"a path only": {[]rule{app}, func(e *estate) {
			cname(e, "app.example.com")
			e.apps = []*application{guard("A", "app.example.com/admin", letsFamilyIn)}
		}, "app.example.com", whoPartly},
		"a path past the app": {[]rule{app}, func(e *estate) {
			cname(e, "app.example.com")
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn), guard("B", "app.example.com/hook", letsAllPast)}
		}, "app.example.com", whoPartly},
		"the closer app counts": {[]rule{app}, func(e *estate) {
			cname(e, "app.example.com")
			e.apps = []*application{guard("A", "*.example.com", letsFamilyIn), guard("B", "app.example.com", letsAllPast)}
		}, "app.example.com", whoAnyone},
		"a type nobody knows": {[]rule{app}, func(e *estate) {
			cname(e, "app.example.com")
			e.apps = []*application{{Type: "new", Domain: "app.example.com", Policies: &[]policy{letsFamilyIn}}}
		}, "app.example.com", whoUnknown},
		"the connector checks":  {[]rule{{Hostname: "app.example.com", Service: "http://app", Origin: originRequest{Access: &access{Required: true}}}}, func(e *estate) { cname(e, "app.example.com") }, "app.example.com", whoAccess},
		"no rule for it":        {nil, func(e *estate) { cname(e, "app.example.com") }, "app.example.com", whoNobody},
		"a tunnel that is gone": {[]rule{app}, func(e *estate) { cname(e, "app.example.com"); e.tunnels = nil }, "app.example.com", whoNobody},
		"a file on the machine": {nil, func(e *estate) { cname(e, "app.example.com"); e.tunnels[0].Source = "local" }, "app.example.com", whoAnyone},
		"a wildcard record":     {[]rule{wild}, func(e *estate) { cname(e, "*.example.com") }, "*.example.com", whoAnyone},
		"a wildcard app covers one level": {[]rule{wild}, func(e *estate) {
			cname(e, "*.example.com")
			e.apps = []*application{guard("A", "*.example.com", letsFamilyIn)}
		}, "*.example.com", whoPartly},
		"a wildcard app covers two levels": {[]rule{wild}, func(e *estate) {
			cname(e, "*.example.com")
			e.apps = []*application{guard("A", "*.example.com", letsFamilyIn), guard("B", "*.*.example.com", letsFamilyIn)}
		}, "*.example.com", whoAccess},
		"one name is let past below a wildcard": {[]rule{wild}, func(e *estate) {
			cname(e, "*.example.com")
			e.apps = []*application{guard("A", "*.example.com", letsFamilyIn), guard("B", "*.*.example.com", letsFamilyIn), guard("C", "open.example.com", letsAllPast)}
		}, "*.example.com", whoPartly},
		"a single name below a wildcard record": {[]rule{app}, func(e *estate) { cname(e, "*.example.com") }, "app.example.com", whoAnyone},
		"straight to an address": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content, r.Proxied = "A", "203.0.113.7", false })
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn)}
		}, "app.example.com", whoAnyone},
		"through Cloudflare to an address": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content = "A", "203.0.113.7" })
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn)}
		}, "app.example.com", whoAccess},
		"one of two addresses isn't proxied": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content = "A", "203.0.113.7" })
			cname(e, "app.example.com", func(r *record) { r.ID, r.Type, r.Content, r.Proxied = "2", "A", "203.0.113.8", false })
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn)}
		}, "app.example.com", whoAnyone},
		"a Tailscale address": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content, r.Proxied = "A", "100.101.102.103", false })
		}, "app.example.com", whoNetwork},
		"a private address behind a tunnel": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content, r.PrivateRouting = "A", "10.0.0.5", true })
		}, "app.example.com", whoAnyone},
		"paused": {[]rule{app}, func(e *estate) { e.zones[0].Paused = true; cname(e, "app.example.com") }, "app.example.com", whoUnknown},
		"paused and an address": {nil, func(e *estate) {
			e.zones[0].Paused = true
			cname(e, "app.example.com", func(r *record) { r.Type, r.Content = "A", "203.0.113.7" })
			e.apps = []*application{guard("A", "app.example.com", letsFamilyIn)}
		}, "app.example.com", whoAnyone},
		"not active yet": {[]rule{app}, func(e *estate) { e.zones[0].Status = "pending"; cname(e, "app.example.com") }, "app.example.com", whoUnknown},
		"round in circles": {nil, func(e *estate) {
			cname(e, "app.example.com", func(r *record) { r.Content = "b.example.com" })
			cname(e, "b.example.com", func(r *record) { r.Content = "app.example.com" })
		}, "app.example.com", whoAnyone},
	} {
		e := small(tc.rules...)
		tc.change(e)
		a := newAtlas(e)
		_, got := a.look(tc.host)
		assert.Equal(t, tc.want, got.who, name)
		assert.NotEmpty(t, got.why, name)
	}
}

// A connector goes on to the next rule when a rule is for some paths only.
func TestRulesFor(t *testing.T) {
	tun := &tunnel{rules: []rule{
		{Hostname: "a.example.com", Path: "/api", Service: "1"}, {Hostname: "*.example.com", Service: "2"}, {Hostname: "b.example.com", Service: "3"}, {Service: "4"},
	}}
	services := func(host string) (out string) {
		for _, r := range tun.rulesFor(host) {
			out += r.Service
		}
		return out
	}
	assert.Equal(t, "12", services("a.example.com"))
	assert.Equal(t, "2", services("b.example.com"), "an earlier wildcard takes it")
	assert.Equal(t, "2", services("x.y.example.com"))
	assert.Equal(t, "4", services("example.com"))
	assert.Equal(t, "12", services("*.example.com"))
}

func TestPlace(t *testing.T) {
	for service, want := range map[string][2]string{
		"http://calibre:8083": {"http://calibre:8083", "calibre:8083"}, "https://media.lan": {"https://media.lan", "media.lan:443"}, "ssh://localhost:22": {"ssh://localhost:22", "localhost:22"},
		"http://[2001:db8::1]:80": {"http://[2001:db8::1]:80", "[2001:db8::1]:80"}, "localhost:8000": {"http://localhost:8000", "localhost:8000"}, "tcp://db:5432": {"tcp://db:5432", "db:5432"},
		"unix:/run/app.sock": {"unix:/run/app.sock", ""}, "http_status:404": {"http_status:404", ""}, "hello_world": {"hello_world", ""}, "bastion": {"bastion", ""},
		"http://user:" + canary + "@app:80/?key=" + canary: {"http://app:80", "app:80"}, "http://user:%zz" + canary + "@app": {"a service whose address Marmot can't read", ""}, "http_status:" + canary: {"http_status", ""},
	} {
		shown, target := (&rule{Service: service}).place()
		assert.Equal(t, want, [2]string{shown, target}, service)
	}
}
