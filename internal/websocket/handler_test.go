package websocket

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func originRequest(host, origin string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/v1/ingestion/ws", nil)
	r.Host = host
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	return r
}

// With a root URL set, only a page served from exactly that scheme, host and port may open the websocket, whatever the request's Host says.
func TestOriginMatchesTheRootURLExactly(t *testing.T) {
	cases := []struct {
		rootURL string
		origin  string
		allowed bool
	}{
		{"https://marmot.example.com", "https://marmot.example.com", true},
		{"https://marmot.example.com", "https://MARMOT.example.com", true},
		{"https://marmot.example.com", "https://marmot.example.com:443", true},
		{"https://marmot.example.com/", "https://marmot.example.com", true},
		{"https://marmot.example.com/marmot", "https://marmot.example.com", true},
		{"https://marmot.example.com:443", "https://marmot.example.com", true},
		{"http://127.0.0.1:18500", "http://127.0.0.1:18500", true},
		{"http://marmot.example.com", "http://marmot.example.com:80", true},
		{"http://[::1]:8080", "http://[::1]:8080", true},

		{"https://marmot.example.com", "https://marmot.example.com.other.example", false},
		{"https://marmot.example.com", "https://marmot.example.com-other.example", false},
		{"https://marmot.example.com", "https://marmot.example.com.", false},
		{"https://marmot.example.com", "https://marmot.example.com:8443", false},
		{"https://marmot.example.com", "http://marmot.example.com", false},
		{"https://marmot.example.com", "https://other.example", false},
		{"https://marmot.example.com", "https://user@marmot.example.com", false},
		{"https://marmot.example.com", "https://marmot.example.com/path", false},
		{"https://marmot.example.com", "null", false},
		{"https://marmot.example.com", "", false},
		{"http://127.0.0.1:18500", "http://127.0.0.1:18500.other.example", false},
		{"http://127.0.0.1:18500", "http://127.0.0.1:1850000", false},
		{"http://127.0.0.1:18500", "http://127.0.0.1:1850", false},
		{"http://127.0.0.1:18500", "http://127.0.0.1", false},
	}
	for _, production := range []bool{false, true} {
		for _, tc := range cases {
			r := originRequest("marmot.example.com", tc.origin)
			assert.Equal(t, tc.allowed, originAllowed(r, tc.rootURL, production),
				"root_url %q, origin %q, production %v", tc.rootURL, tc.origin, production)
		}
	}
}

// Without a root URL a production build accepts only the origin the request itself was addressed to, so a page on another host is refused even when it shares a prefix.
func TestOriginWithoutRootURLMatchesTheRequestHost(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		proto   string
		tls     bool
		origin  string
		allowed bool
	}{
		{"same host over http", "marmot.example.com", "", false, "http://marmot.example.com", true},
		{"same host over TLS", "marmot.example.com", "", true, "https://marmot.example.com", true},
		{"behind a TLS proxy", "marmot.example.com", "https", false, "https://marmot.example.com", true},
		{"proxy chain lists its first hop first", "marmot.example.com", "https, http", false, "https://marmot.example.com", true},
		{"host case and default port", "Marmot.Example.com:443", "https", false, "https://marmot.example.com", true},
		{"explicit port", "marmot.example.com:8080", "", false, "http://marmot.example.com:8080", true},

		{"longer host sharing a prefix", "marmot.example.com", "", false, "http://marmot.example.com.other.example", false},
		{"longer port sharing a prefix", "marmot.example.com:8080", "", false, "http://marmot.example.com:80800", false},
		{"other host", "marmot.example.com", "", false, "http://other.example", false},
		{"other scheme", "marmot.example.com", "https", false, "http://marmot.example.com", false},
		{"unknown forwarded scheme", "marmot.example.com", "javascript", false, "javascript://marmot.example.com", false},
		{"opaque origin", "marmot.example.com", "", false, "null", false},
		{"no origin", "marmot.example.com", "", false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := originRequest(tc.host, tc.origin)
			if tc.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			assert.Equal(t, tc.allowed, originAllowed(r, "", true))
		})
	}
}

// A development build without a root URL accepts pages on the loopback hosts the UI dev server uses, on any port, and nothing that merely starts like one.
func TestOriginInDevelopmentIsLoopbackOnly(t *testing.T) {
	cases := []struct {
		origin  string
		allowed bool
	}{
		{"http://localhost:5173", true},
		{"https://localhost:5173", true},
		{"http://127.0.0.1:5173", true},
		{"http://LOCALHOST:5173", true},

		{"http://localhost:1234.other.example", false},
		{"http://127.0.0.1:1234.other.example", false},
		{"http://localhost.other.example:5173", false},
		{"http://localhost.:5173", false},
		{"http://user@localhost:5173", false},
		{"ftp://localhost:5173", false},
		{"http://other.example", false},
		{"null", false},
		{"", false},
	}
	for _, tc := range cases {
		r := originRequest("localhost:8080", tc.origin)
		assert.Equal(t, tc.allowed, originAllowed(r, "", false), "origin %q", tc.origin)
	}
}
