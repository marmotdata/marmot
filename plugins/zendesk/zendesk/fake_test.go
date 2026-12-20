package zendesk

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the Zendesk REST API v2 the way Zendesk documents it: records under their own key, cursor pagination's meta with has_more and after_cursor, and errors as {"error": ..., "description": ...}. It serves two subdomains, the account's own (acme) and a second brand's (acme-docs), each on its own TLS server. A request with no route answers 400, so a request the plugin builds differently fails the test.

const (
	testEmail  = "agent@acme.example"
	testToken  = "tok-e2e-123"
	testOrigin = "task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10"

	subAcme = "acme"
	subDocs = "acme-docs"
)

type route struct {
	Host   string
	Method string
	Path   string
	// Query holds parameters the request must carry with these values; others are not checked.
	Query  map[string]string
	Status int
	Body   any
}

type call struct {
	Host   string
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
	Auth   string
}

type fakeZendesk struct {
	servers map[string]*httptest.Server
	cert    tls.Certificate
	pool    *x509.CertPool
	mu      sync.Mutex
	routes  []route
	log     []call
	bearer  string
}

func newFake(t *testing.T) *fakeZendesk {
	f := &fakeZendesk{routes: discoveryRoutes(), servers: map[string]*httptest.Server{}}
	f.cert, f.pool = testCert(t)
	for _, sub := range []string{subAcme, subDocs} {
		srv := httptest.NewUnstartedServer(f.handler(sub))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{f.cert}, MinVersion: tls.VersionTLS12}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		f.servers[sub] = srv
	}
	return f
}

// testCert makes a self-signed certificate for *.zendesk.com, so the fake can stand in for the real hosts, and a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "zendesk fake"},
		DNSNames:              []string{"*.zendesk.com", "localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// override puts a route ahead of the others.
func (f *fakeZendesk) override(r route) {
	if r.Host == "" {
		r.Host = subAcme
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append([]route{r}, f.routes...)
}

func (f *fakeZendesk) calls(method, path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.log {
		if c.Method == method && c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeZendesk) handler(host string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.log = append(f.log, call{Host: host, Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Auth: r.Header.Get("Authorization")})
		routes := f.routes
		bearer := f.bearer
		f.mu.Unlock()

		want := "Basic " + basic(testEmail+"/token", testToken)
		if bearer != "" {
			want = "Bearer " + bearer
		}
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Couldn't authenticate you"}`))
			return
		}
		q := r.URL.Query()
	next:
		for _, rt := range routes {
			if rt.Host != host || rt.Method != r.Method || rt.Path != r.URL.Path {
				continue
			}
			for k, v := range rt.Query {
				if q.Get(k) != v {
					continue next
				}
			}
			w.Header().Set("Content-Type", "application/json")
			if rt.Status != 0 {
				w.WriteHeader(rt.Status)
			}
			if rt.Body != nil {
				_ = json.NewEncoder(w).Encode(rt.Body)
			}
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "InvalidEndpoint", "description": "no route for " + host + " " + r.Method + " " + r.URL.String()})
	}
}

func basic(user, password string) string {
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	req.SetBasicAuth(user, password)
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Basic ")
}

// listPage is one cursor page of records under key.
func listPage(key string, more string, records ...map[string]any) map[string]any {
	if records == nil {
		records = []map[string]any{}
	}
	meta := map[string]any{"has_more": more != "", "after_cursor": nil, "before_cursor": nil}
	if more != "" {
		meta["after_cursor"] = more
	}
	return map[string]any{key: records, "meta": meta, "links": map[string]any{"next": nil, "prev": nil}}
}

var firstPage = map[string]string{"page[size]": "100", "page[after]": ""}

func get(host, path string, body any) route {
	return route{Host: host, Method: http.MethodGet, Path: path, Query: firstPage, Body: body}
}

func discoveryRoutes() []route {
	return []route{
		get(subAcme, "/api/v2/brands", listPage("brands", "",
			map[string]any{"id": 1001, "name": "Acme", "subdomain": "acme", "brand_url": "https://acme.zendesk.com", "host_mapping": "help.acme.example", "default": true, "active": true, "has_help_center": true, "help_center_state": "enabled", "ticket_form_ids": []int{5001}, "is_deleted": false},
			map[string]any{"id": 1002, "name": "Acme Docs", "subdomain": "acme-docs", "brand_url": "https://acme-docs.zendesk.com", "default": false, "active": true, "has_help_center": true, "help_center_state": "restricted", "ticket_form_ids": []int{}, "is_deleted": false},
			map[string]any{"id": 1003, "name": "Old Brand", "subdomain": "acme-old", "has_help_center": true, "help_center_state": "enabled", "is_deleted": true},
			map[string]any{"id": 1004, "name": "Acme Labs", "subdomain": "acme-labs", "brand_url": "https://acme-labs.zendesk.com", "active": false, "has_help_center": false, "help_center_state": "disabled"},
		)),
		get(subAcme, "/api/v2/help_center/categories", listPage("categories", "",
			map[string]any{"id": 11, "name": "Getting started", "description": "First steps", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme.zendesk.com/hc/en-us/categories/11"},
		)),
		get(subAcme, "/api/v2/help_center/sections", listPage("sections", "",
			map[string]any{"id": 22, "category_id": 11, "parent_section_id": 21, "name": "Passwords", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme.zendesk.com/hc/en-us/sections/22"},
			map[string]any{"id": 21, "category_id": 11, "parent_section_id": nil, "name": "Accounts", "description": "Signing in and out", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme.zendesk.com/hc/en-us/sections/21"},
		)),
		get(subAcme, "/api/v2/help_center/articles", listPage("articles", "c2",
			map[string]any{"id": 31, "section_id": 22, "author_id": 901, "title": "Reset your password", "body": "<h2>Steps</h2><p>Open <a href=\"https://acme.example/reset\">the reset page</a> &amp; follow it.</p><script>alert(1)</script>", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme.zendesk.com/hc/en-us/articles/31", "draft": false, "promoted": true, "label_names": []string{"password", "accounts"}, "user_segment_id": nil, "created_at": "2026-01-10T09:00:00Z", "edited_at": "2026-03-01T12:00:00Z", "vote_sum": 12, "vote_count": 14},
			map[string]any{"id": 32, "section_id": 22, "author_id": 903, "title": "Half-written", "body": "<p>todo</p>", "draft": true},
		)),
		{Host: subAcme, Method: http.MethodGet, Path: "/api/v2/help_center/articles", Query: map[string]string{"page[size]": "100", "page[after]": "c2"}, Body: listPage("articles", "",
			map[string]any{"id": 33, "section_id": 21, "author_id": 902, "title": "Single sign-on for staff", "body": "<p>Staff sign in with SSO.</p>", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme.zendesk.com/hc/en-us/articles/33", "draft": false, "promoted": false, "user_segment_id": 7, "created_at": "2026-02-02T09:00:00Z", "edited_at": "2026-02-02T09:00:00Z"},
		)},
		get(subDocs, "/api/v2/help_center/categories", listPage("categories", "",
			map[string]any{"id": 12, "name": "API", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme-docs.zendesk.com/hc/en-us/categories/12"},
		)),
		get(subDocs, "/api/v2/help_center/sections", listPage("sections", "",
			map[string]any{"id": 23, "category_id": 12, "name": "Authentication", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme-docs.zendesk.com/hc/en-us/sections/23"},
		)),
		get(subDocs, "/api/v2/help_center/articles", listPage("articles", "",
			map[string]any{"id": 34, "section_id": 23, "author_id": 901, "title": "API tokens", "body": "<p>Create a token in settings.</p>", "locale": "en-us", "source_locale": "en-us", "html_url": "https://acme-docs.zendesk.com/hc/en-us/articles/34", "draft": false, "user_segment_id": nil, "created_at": "2026-04-04T09:00:00Z", "edited_at": "2026-04-05T09:00:00Z"},
		)),
		{Host: subAcme, Method: http.MethodGet, Path: "/api/v2/users/show_many", Query: map[string]string{"ids": "901,902"}, Body: map[string]any{"users": []map[string]any{
			{"id": 901, "name": "Ada Lovelace", "email": "ada@acme.example", "phone": "+44 20 7946 0000"},
			{"id": 902, "name": "Grace Hopper", "email": "grace@acme.example"},
		}}},
		get(subAcme, "/api/v2/groups", listPage("groups", "",
			map[string]any{"id": 41, "name": "Tier 1", "description": "First line support", "default": true, "is_public": true, "deleted": false},
			map[string]any{"id": 42, "name": "Billing", "default": false, "is_public": false, "deleted": false},
			map[string]any{"id": 43, "name": "Gone", "deleted": true},
		)),
		get(subAcme, "/api/v2/ticket_fields", listPage("ticket_fields", "",
			map[string]any{"id": 51, "title": "Subject", "type": "subject", "description": "Short summary", "active": true, "required": true},
			map[string]any{"id": 52, "title": "Description", "type": "description", "active": true, "required": true},
			map[string]any{"id": 53, "title": "Legacy code", "type": "text", "active": false, "required": false},
			map[string]any{"id": 54, "title": "Product", "type": "tagger", "description": "Which product", "active": true, "required": false},
		)),
		get(subAcme, "/api/v2/ticket_forms", listPage("ticket_forms", "",
			map[string]any{"id": 5001, "name": "Default form", "display_name": "Get help", "active": true, "default": true, "end_user_visible": true, "in_all_brands": false, "ticket_field_ids": []int{51, 52, 54, 53}},
			map[string]any{"id": 5002, "name": "Old form", "active": false, "ticket_field_ids": []int{51}},
		)),
		get(subAcme, "/api/v2/macros", listPage("macros", "",
			map[string]any{"id": 61, "title": "Close and save", "description": "Solves the ticket", "active": true, "restriction": nil, "actions": []map[string]any{{"field": "comment_value", "value": "Dear customer, ..."}}},
			map[string]any{"id": 62, "title": "My own reply", "active": true, "restriction": map[string]any{"type": "User", "id": 901}},
			map[string]any{"id": 63, "title": "Billing reply", "active": true, "restriction": map[string]any{"type": "Group", "id": 42, "ids": []int{42}}},
			map[string]any{"id": 64, "title": "Retired macro", "active": false},
		)),
		get(subAcme, "/api/v2/triggers", listPage("triggers", "",
			map[string]any{"id": 71, "title": "Notify requester of received request", "description": "", "active": true, "category_id": "10026", "conditions": map[string]any{"all": []any{}}, "actions": []any{}},
		)),
		get(subAcme, "/api/v2/automations", listPage("automations", "",
			map[string]any{"id": 81, "title": "Close ticket 4 days after status is set to solved", "active": true},
		)),
		get(subAcme, "/api/v2/views", listPage("views", "",
			map[string]any{"id": 91, "title": "Unassigned tickets", "description": "Tickets with no assignee", "active": true, "restriction": map[string]any{"type": "Group", "id": 41}},
		)),
		{Host: subAcme, Method: http.MethodGet, Path: "/api/v2/slas/policies", Body: map[string]any{"sla_policies": []map[string]any{
			{"id": 95, "title": "Urgent incidents", "description": "Reply to urgent tickets fast", "policy_metrics": []map[string]any{
				{"priority": "urgent", "metric": "first_reply_time", "target": 10, "business_hours": false},
				{"priority": "high", "metric": "first_reply_time", "target": 60, "business_hours": true},
			}},
		}, "next_page": nil, "previous_page": nil, "count": 1}},
	}
}

func (f *fakeZendesk) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"subdomain": subAcme, "email": testEmail, "api_token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fakeZendesk) source() *Source {
	return &Source{
		httpClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.pool, MinVersion: tls.VersionTLS12}}},
		sleep:      func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		now:        func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) },
		hostFor: func(sub string) *url.URL {
			srv, ok := f.servers[sub]
			if !ok {
				return &url.URL{Scheme: "https", Host: "unknown.invalid"}
			}
			u, _ := url.Parse(srv.URL)
			return u
		},
	}
}

// certFile writes the fake's certificate where a plugin binary can be told to trust it.
func (f *fakeZendesk) certFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.cert.Leaf.Raw})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
