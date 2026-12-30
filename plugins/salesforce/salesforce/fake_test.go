package salesforce

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the REST API the way Salesforce's REST API Developer Guide documents it: the token endpoint's access_token and instance_url, describeGlobal's sobjects list, an object describe's fields and recordTypeInfos, the query resource's totalSize, done, nextRecordsUrl and records with their attributes, the Analytics API's report and dashboard describes, and errors as an array of message and errorCode. A request it has no route for answers 400, so a call the plugin builds differently fails the test.

const (
	testClientID = "3MVG9fakeconsumerkey"
	testUser     = "marmot.integration@example.com"
	testSecret   = "fake-consumer-secret"
	testToken    = "00Dfake!session-token"
	testOrigin   = "task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10"
	apiPrefix    = "/services/data/v62.0"

	idArticleA  = "kA0000000000001AAA"
	idArticleB  = "kA0000000000002AAA"
	idVersionA  = "ka0000000000001AAA"
	idVersionB  = "ka0000000000002AAA"
	idReportAcc = "00O000000000001AAA"
	idReportInv = "00O000000000002AAA"
	idDashboard = "01Z000000000001AAA"
	idQueue     = "00G000000000001AAA"
	idOtherQ    = "00G000000000009AAA"
	idCase      = "500000000000001AAA"
)

var testKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

func testKeyPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey)}))
}

type call struct {
	Method string
	Path   string
	Query  url.Values
	Body   string
	Header http.Header
}

type route struct {
	status int
	body   any
}

type fakeOrg struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	// routes are keyed by method, path and, for queries, the SOQL text.
	routes map[string]route
	log    []call
	// tokens counts sign-ins.
	tokens int
	// expire, when set, refuses the first data call with an expired session.
	expire bool
	// login and instance are the origins the fake signs in at and names as the org's instance: its own address, or Salesforce's names when it is reached through a proxy.
	login, instance string
}

func key(method, path, soql string) string { return method + " " + path + " " + soql }

func newFake(t *testing.T) *fakeOrg {
	f := &fakeOrg{t: t, routes: map[string]route{}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	f.discovery()
	return f
}

func (f *fakeOrg) url() string {
	if f.instance != "" {
		return f.instance
	}
	return f.server.URL
}

func (f *fakeOrg) loginURL() string {
	if f.login != "" {
		return f.login
	}
	return f.server.URL
}

func (f *fakeOrg) source() *Source {
	return &Source{httpClient: f.server.Client(), trustedHost: "127.0.0.1", sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fakeOrg) on(method, path, soql string, status int, body any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key(method, path, soql)] = route{status: status, body: body}
}

func (f *fakeOrg) query(soql string, records ...map[string]any) {
	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": len(records), "done": true, "records": records})
}

func (f *fakeOrg) calls(method, path string) []call {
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

func (f *fakeOrg) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.log = append(f.log, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(raw), Header: r.Header.Clone()})
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	if r.URL.Path == tokenPath {
		f.token(w, string(raw))
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `[{"message":"Session expired or invalid","errorCode":"INVALID_SESSION_ID"}]`)
		return
	}
	f.mu.Lock()
	if f.expire {
		f.expire = false
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `[{"message":"Session expired or invalid","errorCode":"INVALID_SESSION_ID"}]`)
		return
	}
	rt, ok := f.routes[key(r.Method, r.URL.Path, r.URL.Query().Get("q"))]
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		f.t.Logf("no fake route for %s %s q=%q", r.Method, r.URL.Path, r.URL.Query().Get("q"))
		_, _ = io.WriteString(w, `[{"message":"no fake route","errorCode":"MALFORMED_QUERY"}]`)
		return
	}
	if rt.status != 0 {
		w.WriteHeader(rt.status)
	}
	if rt.body != nil {
		_ = json.NewEncoder(w).Encode(rt.body)
	}
}

// token answers the OAuth token endpoint: a JWT bearer assertion signed by the test key for the test user, or the test client's credentials.
func (f *fakeOrg) token(w http.ResponseWriter, body string) {
	form, _ := url.ParseQuery(body)
	ok := false
	switch form.Get("grant_type") {
	case jwtBearerGrant:
		claims := jwt.RegisteredClaims{}
		_, err := jwt.ParseWithClaims(form.Get("assertion"), &claims, func(*jwt.Token) (any, error) { return &testKey.PublicKey, nil },
			jwt.WithValidMethods([]string{"RS256"}), jwt.WithAudience(f.loginURL()), jwt.WithIssuer(testClientID), jwt.WithSubject(testUser), jwt.WithExpirationRequired())
		ok = err == nil
	case "client_credentials":
		ok = form.Get("client_id") == testClientID && form.Get("client_secret") == testSecret
	}
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"authentication failure"}`)
		return
	}
	f.mu.Lock()
	f.tokens++
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": testToken, "instance_url": f.url(), "id": f.url() + "/id/00D000000000001AAA/005000000000001AAA",
		"token_type": "Bearer", "issued_at": "1766224800000", "signature": "c2lnbmF0dXJl",
	})
}

func (f *fakeOrg) config(extra pluginsdk.RawConfig) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"login_url": f.loginURL(), "client_id": testClientID, "username": testUser, "private_key": testKeyPEM(), "zone": "acme"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func sobject(name string, custom bool, extra map[string]any) map[string]any {
	o := map[string]any{"name": name, "label": name, "custom": custom, "customSetting": false, "queryable": true, "deprecatedAndHidden": false}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func fld(name, typ string, extra map[string]any) map[string]any {
	f := map[string]any{"name": name, "label": strings.ReplaceAll(name, "_", " "), "type": typ, "nillable": true, "length": 0,
		"inlineHelpText": nil, "calculatedFormula": nil, "externalId": false, "unique": false, "picklistValues": []any{},
		"referenceTo": []any{}, "relationshipName": nil, "relationshipOrder": nil, "custom": strings.HasSuffix(name, "__c"), "filterable": true, "updateable": true}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func picklist(values ...string) []any {
	out := []any{}
	for _, v := range values {
		active := !strings.HasPrefix(v, "-")
		out = append(out, map[string]any{"active": active, "value": strings.TrimPrefix(v, "-"), "label": strings.TrimPrefix(v, "-"), "defaultValue": false, "validFor": nil})
	}
	return out
}

func ref(to ...string) map[string]any {
	return map[string]any{"referenceTo": to}
}

func describeBody(name, label string, custom bool, prefix string, fields []any, recordTypes []any) map[string]any {
	if recordTypes == nil {
		recordTypes = []any{map[string]any{"active": true, "available": true, "master": true, "developerName": "Master", "name": "Master", "recordTypeId": "012000000000000AAA"}}
	}
	return map[string]any{"name": name, "label": label, "labelPlural": label + "s", "custom": custom, "keyPrefix": prefix, "fields": fields, "recordTypeInfos": recordTypes}
}

// discovery serves the org the source tests read.
func (f *fakeOrg) discovery() {
	f.on(http.MethodGet, apiPrefix+"/sobjects/", "", 200, map[string]any{"encoding": "UTF-8", "maxBatchSize": 200, "sobjects": []any{
		sobject("Account", false, nil),
		sobject("Case", false, nil),
		sobject("Contact", false, nil),
		sobject("Invoice__c", true, nil),
		sobject("Invoice_Line__c", true, nil),
		sobject("Knowledge__kav", true, nil),
		sobject("Lead", false, map[string]any{"queryable": false}),
		sobject("Region_Settings__c", true, map[string]any{"customSetting": true}),
		sobject("Retired__c", true, map[string]any{"deprecatedAndHidden": true}),
		sobject("User", false, nil),
	}})
	f.on(http.MethodGet, apiPrefix+"/sobjects/Account/describe/", "", 200, describeBody("Account", "Account", false, "001", []any{
		fld("Id", "id", map[string]any{"nillable": false, "length": 18}),
		fld("Name", "string", map[string]any{"nillable": false, "length": 255}),
		fld("Industry", "picklist", map[string]any{"length": 255, "picklistValues": picklist("Agriculture", "Banking", "-Obsolete", "Retail")}),
		fld("ParentId", "reference", ref("Account")),
		fld("OwnerId", "reference", map[string]any{"referenceTo": []any{"User"}, "nillable": false}),
	}, []any{
		map[string]any{"active": true, "master": false, "developerName": "Enterprise"},
		map[string]any{"active": false, "master": false, "developerName": "Legacy"},
		map[string]any{"active": true, "master": true, "developerName": "Master"},
	}))
	f.on(http.MethodGet, apiPrefix+"/sobjects/Contact/describe/", "", 200, describeBody("Contact", "Contact", false, "003", []any{
		fld("Id", "id", map[string]any{"nillable": false}),
		fld("LastName", "string", map[string]any{"nillable": false, "length": 80}),
		fld("AccountId", "reference", ref("Account")),
	}, nil))
	f.on(http.MethodGet, apiPrefix+"/sobjects/Case/describe/", "", 200, describeBody("Case", "Case", false, "500", []any{
		fld("Id", "id", map[string]any{"nillable": false}),
		fld("CaseNumber", "string", map[string]any{"nillable": false, "length": 30}),
		fld("Status", "picklist", map[string]any{"picklistValues": picklist("New", "Working", "Escalated", "Closed")}),
		fld("Priority", "picklist", map[string]any{"picklistValues": picklist("High", "Medium", "Low")}),
		fld("IsEscalated", "boolean", map[string]any{"nillable": false}),
		fld("CreatedDate", "datetime", map[string]any{"nillable": false}),
		fld("Description", "textarea", map[string]any{"filterable": false, "length": 32000}),
		fld("AccountId", "reference", ref("Account")),
		fld("ContactId", "reference", ref("Contact")),
		fld("OwnerId", "reference", ref("Group", "User")),
	}, nil))
	f.on(http.MethodGet, apiPrefix+"/sobjects/Invoice__c/describe/", "", 200, describeBody("Invoice__c", "Invoice", true, "a01", []any{
		fld("Id", "id", map[string]any{"nillable": false}),
		fld("Name", "string", map[string]any{"nillable": false, "length": 80}),
		fld("Account__c", "reference", map[string]any{"referenceTo": []any{"Account"}, "inlineHelpText": "The customer billed"}),
		fld("Total__c", "currency", map[string]any{"calculatedFormula": "Subtotal__c * (1 + Tax_Rate__c)"}),
		fld("External_Ref__c", "string", map[string]any{"externalId": true, "unique": true, "length": 40}),
	}, nil))
	f.on(http.MethodGet, apiPrefix+"/sobjects/Invoice_Line__c/describe/", "", 200, describeBody("Invoice_Line__c", "Invoice Line", true, "a02", []any{
		fld("Id", "id", map[string]any{"nillable": false}),
		fld("Invoice__c", "reference", map[string]any{"referenceTo": []any{"Invoice__c"}, "relationshipOrder": 0, "nillable": false}),
		fld("Amount__c", "currency", nil),
	}, nil))
	f.on(http.MethodGet, apiPrefix+"/sobjects/Knowledge__kav/describe/", "", 200, describeBody("Knowledge__kav", "Knowledge", true, "ka0", []any{
		fld("Id", "id", nil),
		fld("Title", "string", nil),
		fld("Notes__c", "textarea", nil),
		fld("IsVisibleInPkb", "boolean", nil),
		fld("Answer__c", "textarea", map[string]any{"extraTypeInfo": "richtextarea"}),
	}, nil))
}

// knowledge serves two published articles.
func (f *fakeOrg) knowledge() {
	soql := "SELECT Id, KnowledgeArticleId, ArticleNumber, Title, Summary, UrlName, Owner.Name, Answer__c, IsVisibleInPkb, (SELECT DataCategoryGroupName, DataCategoryName FROM DataCategorySelections ORDER BY DataCategoryGroupName, DataCategoryName) FROM Knowledge__kav WHERE PublishStatus = 'Online' AND IsLatestVersion = true ORDER BY KnowledgeArticleId"
	f.query(soql,
		map[string]any{"attributes": map[string]any{"type": "Knowledge__kav"}, "Id": idVersionA, "IsVisibleInPkb": false, "KnowledgeArticleId": idArticleA, "ArticleNumber": "000001001", "Title": "Resetting a customer password", "Summary": "How support resets a portal password", "UrlName": "reset-password",
			"Owner": map[string]any{"attributes": map[string]any{"type": "User"}, "Name": "Dana Support"}, "Answer__c": "<p>Open the <b>Contact</b> record.</p><script>alert(1)</script>",
			"DataCategorySelections": map[string]any{"totalSize": 1, "done": true, "records": []any{map[string]any{"attributes": map[string]any{"type": "Knowledge__DataCategorySelection"}, "DataCategoryGroupName": "Products", "DataCategoryName": "Portal"}}}},
		map[string]any{"attributes": map[string]any{"type": "Knowledge__kav"}, "Id": idVersionB, "IsVisibleInPkb": true, "KnowledgeArticleId": idArticleB, "ArticleNumber": "000001002", "Title": "Refund policy", "Summary": nil, "UrlName": "refund-policy",
			"Owner": map[string]any{"Name": "Lee Billing"}, "Answer__c": "<p>Refunds &amp; credits " + strings.Repeat("are issued within thirty days ", 30) + "</p>",
			"DataCategorySelections": nil},
	)
}

// reports serves two reports and a dashboard.
func (f *fakeOrg) reports() {
	f.query("SELECT Id, Name, DeveloperName, FolderName, Format, Description FROM Report ORDER BY Id",
		map[string]any{"Id": idReportAcc, "Name": "Accounts by industry", "DeveloperName": "Accounts_by_industry", "FolderName": "Sales", "Format": "Summary", "Description": "Pipeline accounts"},
		map[string]any{"Id": idReportInv, "Name": "Open invoices", "DeveloperName": "Open_invoices", "FolderName": nil, "Format": "Tabular", "Description": nil},
	)
	f.on(http.MethodGet, apiPrefix+"/analytics/reports/"+idReportAcc+"/describe", "", 200, map[string]any{"reportMetadata": map[string]any{"reportType": map[string]any{"type": "AccountList", "label": "Accounts"}}})
	f.on(http.MethodGet, apiPrefix+"/analytics/reports/"+idReportInv+"/describe", "", 200, map[string]any{"reportMetadata": map[string]any{"reportType": map[string]any{"type": "CustomEntity$Invoice__c", "label": "Invoices"}}})
	f.query("SELECT Id, Title, DeveloperName, FolderName, Description FROM Dashboard ORDER BY Id",
		map[string]any{"Id": idDashboard, "Title": "Revenue", "DeveloperName": "Revenue", "FolderName": "Finance", "Description": nil})
	f.on(http.MethodGet, apiPrefix+"/analytics/dashboards/"+idDashboard+"/describe", "", 200, map[string]any{"components": []any{
		map[string]any{"reportId": idReportInv[:15]}, map[string]any{"reportId": "00O00000000009Z"}, map[string]any{"reportId": nil},
	}})
}
