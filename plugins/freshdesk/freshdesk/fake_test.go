package freshdesk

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

// The fake answers the Freshdesk REST API v2 the way Freshdesk's API reference (https://developers.freshdesk.com/api/) documents it: lists as bare JSON arrays (automation rules under "rules"), page and per_page with the next page in a Link header, basic auth with the API key as the username, and errors as {"description": ..., "errors": [...]}. A request with no route answers 400, so a request the plugin builds differently fails the test. The records carry the people, customer and mail server fields Freshdesk sends, so the tests can check none of them reaches the catalog.

const (
	testKey    = "fd-test-key"
	testOrigin = "task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10"
	testDomain = "acme"
)

type route struct {
	Method string
	Path   string
	// Query holds parameters the request must carry with these values; an empty value means absent. Others are not checked.
	Query  map[string]string
	Status int
	Header map[string]string
	Body   any
}

type call struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
}

type fakeFreshdesk struct {
	srv    *httptest.Server
	cert   tls.Certificate
	pool   *x509.CertPool
	mu     sync.Mutex
	routes []route
	log    []call
}

func newFake(t *testing.T) *fakeFreshdesk {
	f := &fakeFreshdesk{routes: discoveryRoutes()}
	f.cert, f.pool = testCert(t)
	f.srv = httptest.NewUnstartedServer(f.handler())
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{f.cert}, MinVersion: tls.VersionTLS12}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// testCert makes a self-signed certificate for *.freshdesk.com, so the fake can stand in for the real host, and a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "freshdesk fake"},
		DNSNames:              []string{"*.freshdesk.com", "localhost"},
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
func (f *fakeFreshdesk) override(r route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append([]route{r}, f.routes...)
}

func (f *fakeFreshdesk) calls(method, path string) []call {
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

func (f *fakeFreshdesk) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.log = append(f.log, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body})
		routes := f.routes
		f.mu.Unlock()

		if user, _, ok := r.BasicAuth(); !ok || user != testKey {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"invalid_credentials","message":"You have to be logged in to perform this action."}`))
			return
		}
		q := r.URL.Query()
	next:
		for _, rt := range routes {
			if rt.Method != r.Method || rt.Path != r.URL.Path {
				continue
			}
			for k, v := range rt.Query {
				if q.Get(k) != v {
					continue next
				}
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			for k, v := range rt.Header {
				w.Header().Set(k, strings.ReplaceAll(v, "{base}", "https://"+r.Host))
			}
			if rt.Status != 0 {
				w.WriteHeader(rt.Status)
			}
			if rt.Body != nil {
				_ = json.NewEncoder(w).Encode(rt.Body)
			}
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"description": "Validation failed", "errors": []map[string]any{{"field": "url", "message": "no route for " + r.Method + " " + r.URL.String(), "code": "invalid_field"}}})
	}
}

var firstPage = map[string]string{"per_page": "100", "page": "1"}

func get(path string, body any) route {
	return route{Method: http.MethodGet, Path: path, Query: firstPage, Body: body}
}

type obj = map[string]any

func discoveryRoutes() []route {
	return []route{
		get("/api/v2/solutions/categories", []obj{
			{"id": 11, "name": "Getting started", "description": "First steps", "visible_in_portals": []int{1}, "created_at": "2026-01-02T10:00:00Z", "updated_at": "2026-01-03T10:00:00Z"},
			{"id": 12, "name": "Internal", "description": "", "visible_in_portals": []int{}},
		}),
		get("/api/v2/solutions/categories/11/folders", []obj{
			{"id": 21, "name": "Accounts", "description": "Signing in and out", "visibility": 1, "articles_count": 3, "sub_folders_count": 1, "parent_folder_id": nil},
		}),
		get("/api/v2/solutions/categories/12/folders", []obj{
			{"id": 23, "name": "Runbooks", "visibility": 3, "sub_folders_count": 0},
		}),
		get("/api/v2/solutions/folders/21/subfolders", []obj{
			{"id": 22, "name": "Passwords", "visibility": 2, "parent_folder_id": 21, "sub_folders_count": 0},
		}),
		{Method: http.MethodGet, Path: "/api/v2/solutions/folders/21", Body: obj{"id": 21, "name": "Accounts", "visibility": 1, "parent_folder_id": nil}},
		{Method: http.MethodGet, Path: "/api/v2/solutions/folders/22", Body: obj{"id": 22, "name": "Passwords", "visibility": 2, "parent_folder_id": 21}},
		{Method: http.MethodGet, Path: "/api/v2/solutions/folders/21/articles", Query: firstPage,
			Header: map[string]string{"Link": `<{base}/api/v2/solutions/folders/21/articles?page=2&per_page=100>;rel="next"`},
			Body: []obj{
				{"id": 31, "type": 1, "category_id": 11, "folder_id": 21, "agent_id": 901, "title": "Single sign-on for staff", "description": "<p>Staff sign in with SSO.</p>", "description_text": "Staff sign in with SSO.", "status": 2, "tags": []string{"sso"}, "hits": 42, "thumbs_up": 3, "thumbs_down": 1, "seo_data": obj{"meta_keywords": "sso"}, "created_at": "2026-02-02T09:00:00Z", "updated_at": "2026-02-03T09:00:00Z"},
			}},
		{Method: http.MethodGet, Path: "/api/v2/solutions/folders/21/articles", Query: map[string]string{"per_page": "100", "page": "2"}, Body: []obj{
			{"id": 32, "type": 1, "category_id": 11, "folder_id": 21, "agent_id": 903, "title": "Half-written", "description": "<p>todo</p>", "status": 1},
		}},
		get("/api/v2/solutions/folders/22/articles", []obj{
			{"id": 33, "type": 2, "category_id": 11, "folder_id": 22, "agent_id": 902, "title": "Reset your password", "description": "<h2>Steps</h2><p>Open <a href=\"https://acme.example/reset\">the reset page</a> &amp; follow it.</p><script>alert(1)</script>", "status": 2, "tags": []string{"password", "accounts", "password"}, "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-03-01T12:00:00Z"},
		}),
		get("/api/v2/solutions/folders/23/articles", []obj{}),
		get("/api/v2/agents", []obj{
			{"id": 901, "available": true, "ticket_scope": 1, "contact": obj{"name": "Ada Lovelace", "email": "ada@acme.example", "phone": "+44 20 7946 0000", "mobile": "+44 7700 900000", "job_title": "Engineer"}},
			{"id": 902, "contact": obj{"name": "Grace Hopper", "email": "grace@acme.example"}},
			{"id": 904, "contact": obj{"name": "Alan Turing", "email": "alan@acme.example"}},
		}),
		get("/api/v2/groups", []obj{
			{"id": 41, "name": "Tier 1", "description": "First line support", "escalate_to": 904, "unassigned_for": "30m", "auto_ticket_assign": 1, "business_hour_id": nil},
			{"id": 42, "name": "Billing", "description": nil, "escalate_to": nil, "unassigned_for": nil, "auto_ticket_assign": 0},
		}),
		{Method: http.MethodGet, Path: "/api/v2/groups/41", Body: obj{"id": 41, "name": "Tier 1", "escalate_to": 904, "agent_ids": []int{902, 901}}},
		{Method: http.MethodGet, Path: "/api/v2/groups/42", Body: obj{"id": 42, "name": "Billing", "agent_ids": []int{}}},
		{Method: http.MethodGet, Path: "/api/v2/ticket_fields", Query: map[string]string{"per_page": "", "page": ""}, Body: []obj{
			{"id": 2, "name": "subject", "label": "Subject", "description": "Ticket subject", "position": 2, "type": "default_subject", "default": true, "required_for_agents": true, "required_for_customers": true},
			{"id": 1, "name": "requester", "label": "Search a requester", "description": "Ticket requester", "position": 1, "type": "default_requester", "required_for_agents": true, "choices": obj{"Ada Lovelace <ada@acme.example>": 1}},
			{"id": 8, "name": "agent", "label": "Agent", "position": 5, "type": "default_agent", "choices": obj{"Ada Lovelace": 901, "Grace Hopper": 902}},
			{"id": 6, "name": "status", "label": "Status", "position": 3, "type": "default_status", "required_for_agents": true, "choices": obj{"3": []string{"Pending", "Awaiting your Reply"}, "2": []string{"Open", "Being Processed"}}},
			{"id": 7, "name": "priority", "label": "Priority", "position": 4, "type": "default_priority", "choices": obj{"Urgent": 4, "Low": 1, "High": 3, "Medium": 2}},
			{"id": 18, "name": "cf_plan", "label": "Plan", "description": "Customer's plan", "position": 6, "type": "custom_dropdown", "required_for_closure": true, "choices": []string{"Free", "Pro"}},
			{"id": 21, "name": "cf_country", "label": "Country", "position": 7, "type": "nested_field", "choices": []obj{{"usa": []obj{{"texas": []string{"austin"}}}}, {"india": []obj{}}}},
		}},
		get("/api/v2/products", []obj{
			{"id": 51, "name": "Acme Cloud", "description": "The hosted product", "primary_email": "cloud@acme.example"},
		}),
		get("/api/v2/email/mailboxes", []obj{
			{"id": 1, "name": "Cloud support", "support_email": "help@acme.example", "group_id": 41, "product_id": 51, "active": true, "mailbox_type": "custom_mailbox", "custom_mailbox": obj{"incoming": obj{"user_name": "help@acme.example", "password": "mailbox-secret"}}},
			{"id": 2, "name": "General", "support_email": "support@acme.example", "group_id": 42, "product_id": nil, "active": true},
		}),
		get("/api/v2/sla_policies", []obj{
			{"id": 61, "name": "Premium", "description": "Fast replies", "active": true, "is_default": false, "position": 1,
				"sla_target": obj{
					"priority_4": obj{"respond_within": 900, "resolve_within": 3600, "business_hours": false, "escalation_enabled": true},
					"priority_1": obj{"respond_within": 86400, "resolve_within": 172800, "business_hours": true, "escalation_enabled": false},
				},
				"applicable_to": obj{"group_ids": []int{41}, "company_ids": []int{991100119911}, "product_ids": []int{51}},
				"escalation":    obj{"response": obj{"escalation_time": 1800, "agent_ids": []int{901}}}},
			{"id": 62, "name": "Retired", "active": false, "applicable_to": obj{"group_ids": []int{42}}},
		}),
		get("/api/v2/automations/1/rules", obj{"rules": []obj{
			{"id": 71, "name": "Route billing mail", "active": true, "automation_type_id": 1, "events": []obj{}, "conditions": []obj{{"properties": []obj{{"field_name": "from_email", "operator": "is", "value": "vip@customer.example"}}}}, "actions": []obj{{"field_name": "group_id", "value": "42"}, {"field_name": "trigger_webhook", "url": "https://hooks.acme.example/x", "auth_header": obj{"username": "hook", "password": "webhook-secret"}, "api_key": "webhook-api-key"}}},
		}, "meta": obj{"count": 1}}),
		get("/api/v2/automations/4/rules", obj{"rules": []obj{
			{"id": 72, "name": "Escalate urgent updates", "active": true, "events": []obj{{"field_name": "priority", "from": "--", "to": "4"}, {"field_name": "status"}}, "actions": []obj{{"field_name": "send_email_to_agent", "email_body": "Dear customer, your card ending 424200424242"}}},
			{"id": 73, "name": "Old rule", "active": false},
		}}),
		get("/api/v2/automations/3/rules", obj{"rules": []obj{}}),
	}
}

func (f *fakeFreshdesk) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"domain": testDomain, "api_key": testKey}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fakeFreshdesk) base() *url.URL {
	u, _ := url.Parse(f.srv.URL)
	return u
}

func (f *fakeFreshdesk) source() *Source {
	return &Source{
		httpClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.pool, MinVersion: tls.VersionTLS12}}},
		sleep:      func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		now:        func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) },
		baseFor:    func(string) *url.URL { return f.base() },
	}
}

// certFile writes the fake's certificate where a plugin binary can be told to trust it.
func (f *fakeFreshdesk) certFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.cert.Leaf.Raw})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
