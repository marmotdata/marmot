package common

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestKnownAddress(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:8080": true, "[::1]:8080": true, "192.168.1.5": true, "localhost:8080": true, "server:8080": true,
		"marmot.lan": true, "marmot.home.arpa": true, "Marmot.Local.": true, "marmot.example.com": true, "MARMOT.example.com:8443": true,
		"attacker.example": false, "marmot.example.com.attacker.example": false, "127.0.0.1.attacker.example": false, "lan.attacker.example": false, "": false,
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		r.Host = host
		assert.Equal(t, want, KnownAddress(r, "https://marmot.example.com/catalog"), host)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	r.Host = "marmot.example.com"
	assert.False(t, KnownAddress(r, ""))
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	assert.False(t, KnownAddress(r, ""))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	assert.True(t, KnownAddress(r, ""), "a browser says this only over https and to this machine")
}

func TestCheckOwnPage(t *testing.T) {
	const json = "application/json"
	for name, c := range map[string]struct {
		host, origin, site, kind string
		ok                       bool
	}{
		"its own page":                       {"127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", json, true},
		"its own page without a secure site": {"192.168.1.5:8080", "http://192.168.1.5:8080", "", json, true},
		"behind a proxy with another host":   {"127.0.0.1:8080", "https://marmot.example.com", "", json, true},
		"a program":                          {"127.0.0.1:8080", "", "", "application/json; charset=utf-8", true},
		"a page elsewhere":                   {"127.0.0.1:8080", "https://attacker.example", "cross-site", json, false},
		"one in an old browser":              {"192.168.1.5:8080", "http://attacker.example", "", json, false},
		"another port of this machine":       {"127.0.0.1:8080", "http://127.0.0.1:3000", "same-site", json, false},
		"a page without an origin":           {"127.0.0.1:8080", "null", "", json, false},
		"a form":                             {"127.0.0.1:8080", "", "", "text/plain", false},
		"a page whose name leads here":       {"attacker.example:8080", "http://attacker.example:8080", "", json, false},
		"a public name over https":           {"catalog.example.com", "https://catalog.example.com", "same-origin", json, true},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		r.Host = c.host
		r.Header.Set("Content-Type", c.kind)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		assert.Equal(t, c.ok, CheckOwnPage(r, "https://marmot.example.com") == nil, name)
	}
}

// A page must hear before anyone types a password what the post would be told.
func TestAPageMayPostWhatItsReadSays(t *testing.T) {
	for name, c := range map[string]struct {
		host, page, site string
		ok               bool
	}{
		"its own page":                     {"127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", true},
		"its own page over plain http":     {"192.168.1.5:8080", "http://192.168.1.5:8080", "", true},
		"a proxy that passes another host": {"marmot:8080", "http://catalog.example.com", "", false},
		"the same with a private name":     {"127.0.0.1:8080", "http://catalog.lan", "", false},
		"the same at the root URL":         {"marmot:8080", "https://marmot.example.com", "", true},
		"the same over https":              {"marmot:8080", "https://catalog.example.com", "same-origin", true},
		"a public name over plain http":    {"catalog.example.com", "http://catalog.example.com", "", false},
		"no referrer":                      {"127.0.0.1:8080", "", "", true},
	} {
		get := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		post := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		get.Host, post.Host = c.host, c.host
		post.Header.Set("Content-Type", "application/json")
		if c.page != "" {
			get.Header.Set("Referer", c.page+"/setup")
			post.Header.Set("Origin", c.page)
		}
		if c.site != "" {
			get.Header.Set("Sec-Fetch-Site", c.site)
			post.Header.Set("Sec-Fetch-Site", c.site)
		}
		assert.Equal(t, c.ok, PageMayPost(get, "https://marmot.example.com"), name)
		assert.Equal(t, c.ok, CheckOwnPage(post, "https://marmot.example.com") == nil, name)
	}
}
