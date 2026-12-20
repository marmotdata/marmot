package servicenow

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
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

// The fake answers the Table API the way ServiceNow documents it: records under "result", every value a string with sysparm_exclude_reference_link, and further pages named by a Link header with rel="next". A request the fake has no route for answers 400, so a query the plugin builds differently fails the test.

const (
	testUser     = "marmot.integration"
	testPassword = "Tr0ub4dor-e2e"
	testOrigin   = "task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10"

	idOnlineStore = "a1000000000000000000000000000001"
	idCheckout    = "a2000000000000000000000000000002"
	idGold        = "a3000000000000000000000000000003"
	idOrdersPG    = "a4000000000000000000000000000004"
	idOrdersDB    = "a5000000000000000000000000000005"
	idServer      = "a6000000000000000000000000000006"
	idCluster     = "a7000000000000000000000000000007"
	idOutside     = "a8000000000000000000000000000008"
	idGroupPay    = "b1000000000000000000000000000001"
	idGroupOps    = "b2000000000000000000000000000002"
	idIncident    = "c1000000000000000000000000000001"
	idKB          = "d1000000000000000000000000000001"
)

type route struct {
	Method string
	Path   string
	// Query is the sysparm_query the request must carry; "*" matches any.
	Query string
	// Offset, when set, is the sysparm_offset the request must carry.
	Offset string
	Status int
	Body   any
	Link   string
}

type call struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
	Auth   string
}

type fakeInstance struct {
	server *httptest.Server
	mu     sync.Mutex
	routes []route
	log    []call
	// oauth makes the fake expect a bearer token from the client credentials grant.
	oauth bool
}

func newFake(t *testing.T) *fakeInstance {
	f := &fakeInstance{routes: discoveryRoutes()}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

// override puts a route ahead of the others.
func (f *fakeInstance) override(r route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append([]route{r}, f.routes...)
}

func (f *fakeInstance) calls(method, path string) []call {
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

func (f *fakeInstance) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.log = append(f.log, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query().Get("sysparm_query"), Body: body, Auth: r.Header.Get("Authorization")})
	routes := f.routes
	oauth := f.oauth
	f.mu.Unlock()

	if r.URL.Path == tokenPath {
		form, _ := url.ParseQuery(string(raw))
		if !oauth || r.Method != http.MethodPost || form.Get("grant_type") != "client_credentials" || form.Get("client_id") != "marmot-client" || form.Get("client_secret") != "s3cret-e2e" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"access_denied","error_description":"bad client"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"tok-e2e","token_type":"Bearer","expires_in":1799}`))
		return
	}
	want := "Basic " + basic(testUser, testPassword)
	if oauth {
		want = "Bearer tok-e2e"
	}
	if r.Header.Get("Authorization") != want {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"User Not Authenticated","detail":"Required to provide Auth information"},"status":"failure"}`))
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("sysparm_exclude_reference_link") != "true" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	for _, rt := range routes {
		if rt.Method != r.Method || rt.Path != r.URL.Path {
			continue
		}
		if rt.Query != "*" && rt.Query != q.Get("sysparm_query") {
			continue
		}
		if rt.Offset != "" && rt.Offset != q.Get("sysparm_offset") {
			continue
		}
		if rt.Link != "" {
			w.Header().Set("Link", rt.Link)
		}
		w.Header().Set("Content-Type", "application/json")
		if rt.Status != 0 {
			w.WriteHeader(rt.Status)
		}
		_ = json.NewEncoder(w).Encode(rt.Body)
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "no route for " + r.Method + " " + r.URL.Path + " " + q.Get("sysparm_query")}, "status": "failure"})
}

func basic(user, password string) string {
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	req.SetBasicAuth(user, password)
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Basic ")
}

func result(rows ...map[string]string) map[string]any {
	if rows == nil {
		rows = []map[string]string{}
	}
	return map[string]any{"result": rows}
}

const ciQ = "install_status!=7^ORDERBYsys_id"

func table(name string) string { return tablePath + name }

func discoveryRoutes() []route {
	return []route{
		{Method: http.MethodGet, Path: table("cmdb_ci_business_app"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idOnlineStore, "name": "Online Store", "short_description": "Customer web shop", "sys_class_name": "cmdb_ci_business_app",
			"support_group.name": "Payments Support", "managed_by_group.name": "", "number": "APM0001001", "business_criticality": "1 - most critical", "architecture_type": "Web based",
		})},
		{Method: http.MethodGet, Path: table("cmdb_ci_service_auto"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idCheckout, "name": "Checkout API", "short_description": "Takes payments", "sys_class_name": "cmdb_ci_service_discovered",
			"support_group.name": "Payments Support", "managed_by_group.name": "Platform Ops", "busines_criticality": "1 - most critical", "environment": "Production", "version": "",
		})},
		{Method: http.MethodGet, Path: table("service_offering"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idGold, "name": "Checkout API Gold", "short_description": "", "sys_class_name": "service_offering",
			"number": "BSN0001002", "parent": idCheckout, "parent.name": "Checkout API", "busines_criticality": "2 - somewhat critical",
		})},
		{Method: http.MethodGet, Path: table("cmdb_ci_db_instance"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idOrdersPG, "name": "orders-pg", "short_description": "", "sys_class_name": "cmdb_ci_db_postgresql_instance",
			"support_group.name": "Platform Ops", "version": "17.2", "tcp_port": "5432", "fqdn": "Orders-DB.example.com", "ip_address": "192.0.2.10",
		})},
		{Method: http.MethodGet, Path: table("cmdb_ci_db_catalog"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idOrdersDB, "name": "orders", "short_description": "Order history", "sys_class_name": "cmdb_ci_postgresql_schema",
		})},
		{Method: http.MethodGet, Path: table("cmdb_ci_server"), Query: ciQ, Offset: "0", Link: `<https://example.invalid>;rel="first"`, Body: result()},
		{Method: http.MethodGet, Path: table("cmdb_ci_cluster"), Query: ciQ, Body: result(map[string]string{
			"sys_id": idCluster, "name": "payments-k8s", "short_description": "", "sys_class_name": "cmdb_ci_kubernetes_cluster",
		})},
		{Method: http.MethodGet, Path: table("cmdb_rel_ci"), Query: "*", Body: result(
			map[string]string{"sys_id": "e1", "parent": idOnlineStore, "child": idCheckout, "type.name": "Depends on::Used by"},
			map[string]string{"sys_id": "e2", "parent": idCheckout, "child": idOrdersPG, "type.name": "Depends on::Used by"},
			map[string]string{"sys_id": "e3", "parent": idOrdersPG, "child": idServer, "type.name": "Runs on::Runs"},
			map[string]string{"sys_id": "e4", "parent": idOrdersPG, "child": idOrdersDB, "type.name": "Contains::Contained by"},
			map[string]string{"sys_id": "e5", "parent": idCluster, "child": idServer, "type.name": "Members::Member of"},
			map[string]string{"sys_id": "e6", "parent": idCheckout, "child": idOutside, "type.name": "Depends on::Used by"},
			map[string]string{"sys_id": "e7", "parent": idOnlineStore, "child": idCheckout, "type.name": "Owns::Owned by"},
		)},
		{Method: http.MethodGet, Path: table("kb_knowledge"), Query: "workflow_state=published^active=true^ORDERBYsys_id", Body: result(map[string]string{
			"sys_id": idKB, "number": "KB0010001", "short_description": "Restarting the checkout API", "kb_knowledge_base": "f1000000000000000000000000000001",
			"kb_knowledge_base.title": "IT", "kb_category.label": "Runbooks", "cmdb_ci.name": "Checkout API",
			"text": "<h2>When</h2><p>Use this when checkout&nbsp;returns 502 &amp; the queue grows.</p><script>alert(1)</script>",
		})},
	}
}

// serverPages answers cmdb_ci_server in two pages joined by a Link header.
func (f *fakeInstance) serverPages() {
	next := f.server.URL + table("cmdb_ci_server") + "?" + url.Values{
		"sysparm_offset": {"500"}, "sysparm_limit": {"500"}, "sysparm_query": {ciQ}, "sysparm_exclude_reference_link": {"true"},
		"sysparm_fields": {"sys_id,name,short_description,sys_class_name,support_group.name,managed_by_group.name,os,os_version,fqdn,ip_address"},
	}.Encode()
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_server"), Query: ciQ, Offset: "500", Body: result(map[string]string{
		"sys_id": idServer, "name": "orders-db-01", "short_description": "", "sys_class_name": "cmdb_ci_linux_server",
		"support_group.name": "Platform Ops", "os": "Linux Red Hat", "os_version": "9.4", "fqdn": "orders-db-01.example.com", "ip_address": "192.0.2.10",
	})})
	f.override(route{Method: http.MethodGet, Path: table("cmdb_ci_server"), Query: ciQ, Offset: "0", Link: "<" + next + `>;rel="next",<` + f.server.URL + `/x>;rel="last"`, Body: result()})
}

func (f *fakeInstance) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"instance_url": f.server.URL, "username": testUser, "password": testPassword}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fakeInstance) source() *Source {
	return &Source{
		httpClient: f.server.Client(),
		sleep:      func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		now:        func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) },
	}
}

// certFile writes the fake's certificate where a plugin binary can be told to trust it.
func (f *fakeInstance) certFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
