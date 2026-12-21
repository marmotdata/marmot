package onetrust

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testClientID     = "e2e-client"
	testClientSecret = "e2e-client-secret"
	testToken        = "tok-onetrust-1"

	paOnboarding = "11111111-1111-4111-8111-111111111111"
	paMarketing  = "11111111-1111-4111-8111-222222222222"
	assetCRMDB   = "22222222-2222-4222-8222-111111111111"
	assetCRM     = "22222222-2222-4222-8222-222222222222"
	vendorMailer = "33333333-3333-4333-8333-111111111111"
	entityAcme   = "44444444-4444-4444-8444-111111111111"
	userPriya    = "99999999-9999-4999-8999-000000000001"
	userDPO      = "99999999-9999-4999-8999-000000000002"
	userUnknown  = "99999999-9999-4999-8999-000000000003"
)

// fake is a OneTrust tenant serving the documented shapes of the Data Mapping, Data Catalog and access APIs, as the e2e fixture does.
type fake struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	routes map[string]any
	calls  []string
	// tokens counts token requests; fail answers every request but the token with this status when set.
	tokens int
	fail   int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: baseRoutes()}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == tokenPath {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			f.t.Errorf("token request: %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		if err := r.ParseMultipartForm(1 << 16); err != nil { //nolint:gosec // G120: the body is capped by MaxBytesReader above
			f.t.Errorf("token form: %v", err)
		}
		f.tokens++
		if r.FormValue("grant_type") != "client_credentials" || r.FormValue("client_id") != testClientID || r.FormValue("client_secret") != testClientSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"Bad client credentials"}`))
			return
		}
		writeJSON(w, map[string]any{"access_token": testToken, "token_type": "bearer", "expires_in": 3599, "user_name": "tenant@api.onetrust.com"})
		return
	}
	key := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, key+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.fail != 0 {
		w.WriteHeader(f.fail)
		_, _ = w.Write([]byte(`{"message":"Access denied"}`))
		return
	}
	candidates := []string{key + "?" + r.URL.RawQuery, key}
	if tok := r.Header.Get(continuationHeader); tok != "" {
		candidates = []string{key + "#" + tok}
	}
	for _, k := range candidates {
		if body, ok := f.routes[k]; ok {
			writeJSON(w, body)
			return
		}
	}
	f.t.Errorf("the plugin called %s %s, which the fake does not serve", r.Method, r.URL.String())
	w.WriteHeader(599)
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{
		"hostname": "acme.my.onetrust.com", "client_id": testClientID, "client_secret": testClientSecret,
		"api_base": f.server.URL, "include_classifications": true, "attach_only": false,
	}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func (f *fake) source() *Source { return &Source{noSleep: true} }

func last(page int, total int) map[string]any {
	return map[string]any{"page": map[string]any{"first": page == 0, "last": page == total-1, "number": page, "size": pageSize, "totalElements": total, "totalPages": total}}
}

func list(items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"data": items, "meta": last(0, 1)}
}

func opt(id, value string) map[string]any { return map[string]any{"id": id, "value": value} }

const inv = "/api/inventory/v2/inventories/"

// baseRoutes is the tenant both tests and the e2e fixture describe: two processing activities, two assets (one linked to a PostgreSQL database in Data Catalog), a vendor and a legal entity, with personal data, relations and classified columns, plus traps the plugin must leave out.
func baseRoutes() map[string]any {
	r := map[string]any{}
	r["GET "+inv+"processing-activities?page=0&size=50"] = map[string]any{
		"data": []any{map[string]any{"id": paOnboarding, "name": "Customer onboarding", "status": map[string]any{"key": "active"}}},
		"meta": last(0, 2),
	}
	r["GET "+inv+"processing-activities?page=1&size=50"] = map[string]any{
		"data": []any{map[string]any{"id": paMarketing, "name": "Marketing analytics", "status": map[string]any{"key": "draft"}}},
		"meta": last(1, 2),
	}
	r["GET "+inv+"assets"] = list(map[string]any{"id": assetCRMDB, "name": "Customer database"}, map[string]any{"id": assetCRM, "name": "CRM"})
	r["GET "+inv+"vendors"] = list(map[string]any{"id": vendorMailer, "name": "Mailer Inc"})
	r["GET "+inv+"entities"] = list(map[string]any{"id": entityAcme, "name": "Acme Ltd"})

	r["GET /api/inventory/v2/schemas/processing-activities"] = []any{
		map[string]any{"name": "Name", "fieldName": "name", "status": "enabled"},
		map[string]any{"name": "Purpose", "fieldName": "customField1001", "status": "enabled"},
		map[string]any{"name": "Legal Basis", "fieldName": "customField1002", "status": "enabled"},
		map[string]any{"name": "Retention Period", "fieldName": "customField1003", "status": "enabled"},
	}

	r["GET "+inv+"processing-activities/"+paOnboarding] = map[string]any{"data": map[string]any{
		"id": paOnboarding, "name": "Customer onboarding", "number": 1,
		"description":  "Creating and verifying customer accounts.",
		"organization": opt("o1", "Acme"), "status": map[string]any{"key": "active"}, "riskLevel": "MEDIUM",
		"owner":           []any{opt(userPriya, "Priya Shah"), opt(userDPO, "dpo@acme.example"), map[string]any{"id": userUnknown}},
		"createdBy":       opt(userDPO, "creator@acme.example"),
		"updatedBy":       opt(userDPO, "updater@acme.example"),
		"updatedDate":     "2026-12-01T10:00:00Z",
		"customField1001": []any{opt("p1", "Account creation"), opt("p2", "Fraud prevention")},
		"customField1002": opt("l1", "Contract"),
		"textFields":      map[string]any{"customField1003": "7 years after account closure"},
	}}
	r["GET "+inv+"processing-activities/"+paMarketing] = map[string]any{"data": map[string]any{
		"id": paMarketing, "name": "Marketing analytics", "number": 2, "organization": opt("o1", "Acme"),
		"status": map[string]any{"key": "draft"}, "updatedDate": "2026-11-01T10:00:00Z",
	}}
	r["GET "+inv+"assets/"+assetCRMDB] = map[string]any{"data": map[string]any{
		"id": assetCRMDB, "name": "Customer database", "number": 3, "organization": opt("o1", "Acme"),
		"status": map[string]any{"key": "active"}, "type": opt("t1", "Database"), "location": opt("l1", "EU West"),
		"hostingProvider": opt("h1", "AWS"), "hostingType": opt("h2", "Cloud"), "dataRetention": "7 years",
		"technicalOwner": opt(userPriya, "Sam Lee"), "owner": []any{opt(userPriya, "Priya Shah")},
	}}
	r["GET "+inv+"assets/"+assetCRM] = map[string]any{"data": map[string]any{
		"id": assetCRM, "name": "CRM", "number": 4, "organization": opt("o1", "Acme"), "status": map[string]any{"key": "active"},
		"type": opt("t2", "Application"), "description": "Sales CRM.",
	}}
	r["GET "+inv+"vendors/"+vendorMailer] = map[string]any{"data": map[string]any{
		"id": vendorMailer, "name": "Mailer Inc", "number": 5, "organization": opt("o1", "Acme"), "status": map[string]any{"key": "active"},
		"type": opt("vt", "Email delivery"), "riskLevel": "HIGH", "vendorCriticality": opt("vc", "High"),
		"vendorClassification": opt("vcl", "Processor"), "location": opt("loc", "United States"),
		"primaryContact": opt(userDPO, "contact@mailer.example"), "contactPhoneNumber": "+1-555-0100",
	}}
	r["GET "+inv+"entities/"+entityAcme] = map[string]any{"data": map[string]any{
		"id": entityAcme, "name": "Acme Ltd", "number": 6, "organization": opt("o1", "Acme"), "status": map[string]any{"key": "active"},
		"primaryOperatingLocation": opt("uk", "United Kingdom"),
	}}

	rel := func(id, typ, key string) map[string]any {
		return map[string]any{"inventoryId": id, "inventoryType": typ, "inventoryAssociationTypeKey": key, "name": "x"}
	}
	r["GET "+inv+paOnboarding+"/relations/assets"] = list(rel(assetCRMDB, "assets", "StorageProcessingLinkType"), rel(assetCRM, "assets", "SourceCollectionLinkType"))
	r["GET "+inv+paOnboarding+"/relations/vendors"] = list(rel(vendorMailer, "vendors", "ProcessorLinkType"))
	r["GET "+inv+paOnboarding+"/relations/entities"] = list(rel(entityAcme, "entities", "ControllerLinkType"))
	r["GET "+inv+paMarketing+"/relations/assets"] = list(rel(assetCRM, "assets", "StorageProcessingLinkType"), rel("55555555-5555-4555-8555-555555555555", "assets", "RelatedLinkType"))
	r["GET "+inv+paMarketing+"/relations/vendors"] = list()
	r["GET "+inv+paMarketing+"/relations/entities"] = list()
	r["GET "+inv+assetCRMDB+"/relations/vendors"] = list()
	r["GET "+inv+assetCRM+"/relations/vendors"] = list(rel(vendorMailer, "vendors", "SubProcessorLinkType"))

	pd := func(el, elDesc, cat, subject string, classes ...string) map[string]any {
		var cl []any
		for _, c := range classes {
			cl = append(cl, map[string]any{"id": "c-" + c, "name": c})
		}
		if cl == nil {
			cl = []any{}
		}
		var desc any
		if elDesc != "" {
			desc = elDesc
		}
		return map[string]any{
			"id":                  "pd-" + el,
			"dataElement":         map[string]any{"id": "de-" + el, "name": el, "description": desc, "status": "active", "visible": true},
			"dataCategories":      []any{map[string]any{"id": "dc-" + cat, "name": cat, "description": nil}},
			"dataSubjectType":     map[string]any{"id": "ds-" + subject, "name": subject},
			"dataClassifications": cl, "personalDataAssociationValues": map[string]any{}, "hidden": false,
		}
	}
	hidden := pd("Bank Account Number", "", "Financial", "Customers")
	hidden["hidden"] = true
	// The personal data answer comes without a paging block in OneTrust's example.
	r["GET "+inv+paOnboarding+"/personal-data"] = map[string]any{"data": []any{
		pd("Email Address", "An email address used to contact a person.", "Contact Details", "Customers"),
		pd("Date of Birth", "", "Personal Identification", "Customers", "Sensitive"),
		pd("Email Address", "", "Contact Details", "Prospects"),
		hidden,
	}}
	r["GET "+inv+paMarketing+"/personal-data"] = map[string]any{"data": []any{}}
	r["GET "+inv+assetCRMDB+"/personal-data"] = map[string]any{"data": []any{pd("Email Address", "", "Contact Details", "Customers")}}
	r["GET "+inv+assetCRM+"/personal-data"] = map[string]any{"data": []any{}}

	const search = "POST /api/data-governance/v2/catalog/search"
	r[search] = map[string]any{
		"documents": map[string]any{"data": []any{
			map[string]any{"id": "da-col-email", "documentType": "COLUMN", "name": "email"},
			map[string]any{"id": "da-col-dob", "documentType": "COLUMN", "name": "date_of_birth"},
			map[string]any{"id": "da-db-shop", "documentType": "DATABASE", "name": "shop"},
		}},
		"continuationToken": "page-2",
	}
	r[search+"#page-2"] = map[string]any{
		"documents": map[string]any{"data": []any{
			map[string]any{"id": "da-col-country", "documentType": "COLUMN", "name": "country"},
			map[string]any{"id": "da-col-notes", "documentType": "COLUMN", "name": "notes"},
			map[string]any{"id": "da-tbl-customers", "documentType": "TABLE", "name": "customers"},
		}},
	}
	ds := map[string]any{"id": "da-ds", "name": "Prod Postgres", "systemType": "PostgreSQL"}
	asset := func(id, name, typ, parent string, extra map[string]any) map[string]any {
		a := map[string]any{"id": id, "name": name, "type": typ, "parentId": parent, "dataSource": ds, "pii": false, "tags": []any{},
			"technicalOwners": []any{map[string]any{"id": userDPO, "name": "steward@acme.example"}}}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}
	tag := func(name, status string) map[string]any {
		return map[string]any{"tagId": "t-" + name, "tagName": name, "recommended": true, "inherited": false, "status": status, "source": "DATA_DISCOVERY"}
	}
	const da = "GET /api/data-governance/v1/data-assets/"
	r[da+"da-col-email"] = asset("da-col-email", "email", "COLUMN", "da-tbl-customers", map[string]any{"pii": true, "tags": []any{tag("Email Address", "APPROVED")}})
	r[da+"da-col-dob"] = asset("da-col-dob", "date_of_birth", "COLUMN", "da-tbl-customers", map[string]any{"pii": true, "tags": []any{tag("Date of Birth", "PENDING")}})
	r[da+"da-col-country"] = asset("da-col-country", "country", "COLUMN", "da-tbl-customers", map[string]any{"tags": []any{tag("Confidential", "APPROVED"), tag("Location", "REJECTED")}})
	r[da+"da-col-notes"] = asset("da-col-notes", "notes", "COLUMN", "da-tbl-customers", nil)
	r[da+"da-tbl-customers"] = asset("da-tbl-customers", "customers", "TABLE", "da-sch-public", nil)
	r[da+"da-sch-public"] = asset("da-sch-public", "public", "SCHEMA", "da-db-shop", nil)
	r[da+"da-db-shop"] = asset("da-db-shop", "shop", "DATABASE", "da-ds", map[string]any{"oneTrustAssetId": assetCRMDB})
	r[da+"da-ds"] = asset("da-ds", "Prod Postgres", "DATASOURCE", "", map[string]any{"parentId": nil})
	return r
}
