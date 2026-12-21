package ga4

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"golang.org/x/oauth2"
)

// fakeAdmin is an Analytics Admin API that answers from canned JSON in the shapes of Google's v1beta and v1alpha discovery documents. Like Google, it pages on pageToken. Unlike Google, it ignores the fields mask and returns every field, so tests prove the plugin drops what it must not keep.
type fakeAdmin struct {
	mu       sync.Mutex
	routes   map[string]string // path (plus ?pageToken=x for later pages) -> body
	status   map[string]int    // path -> status to fail with
	requests []*http.Request
}

func newFakeAdmin() *fakeAdmin {
	return &fakeAdmin{routes: map[string]string{}, status: map[string]int{}}
}

func (f *fakeAdmin) handle(path, body string) { f.routes[path] = body }

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Clone(r.Context()))
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":{"code":405}}`, http.StatusMethodNotAllowed)
		return
	}
	key := r.URL.Path
	if tok := r.URL.Query().Get("pageToken"); tok != "" {
		key += "?pageToken=" + tok
	}
	if code, ok := f.status[r.URL.Path]; ok {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`))
		return
	}
	body, ok := f.routes[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"status":"NOT_FOUND"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// paths lists every path called.
func (f *fakeAdmin) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.requests))
	for _, r := range f.requests {
		out = append(out, r.URL.Path)
	}
	return out
}

// query returns the query of the first request to path.
func (f *fakeAdmin) query(path string) map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r.URL.Path == path {
			return r.URL.Query()
		}
	}
	return nil
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// trapEmail and trapSecret appear only in fields and endpoints the plugin must never keep or call.
const (
	trapEmail  = "trap-creator@kelp.example"
	trapSecret = "TRAP-MP-SECRET-VALUE"
)

// seededFake is one account with one property that has a web stream, custom dimensions and metrics over two pages, key events, two audiences, a BigQuery link and Firebase and Google Ads links, plus a second property in the same account.
func seededFake(t *testing.T) *fakeAdmin {
	f := newFakeAdmin()
	f.handle("/v1beta/accounts", mustJSON(t, map[string]any{"accounts": []any{
		map[string]any{"name": "accounts/100", "displayName": "Kelp Ltd", "regionCode": "GB", "createTime": "2023-01-10T09:00:00Z", "updateTime": "2026-12-01T00:00:00Z", "gmpOrganization": "marketingplatformadmin.googleapis.com/organizations/x"},
	}}))
	f.handle("/v1beta/accounts/100", mustJSON(t, map[string]any{"name": "accounts/100", "displayName": "Kelp Ltd", "regionCode": "GB", "createTime": "2023-01-10T09:00:00Z"}))
	f.handle("/v1beta/properties", mustJSON(t, map[string]any{"properties": []any{
		map[string]any{"name": "properties/2001", "parent": "accounts/100", "account": "accounts/100", "displayName": "Kelp web", "propertyType": "PROPERTY_TYPE_ORDINARY", "timeZone": "Europe/London", "currencyCode": "GBP", "industryCategory": "SHOPPING", "serviceLevel": "GOOGLE_ANALYTICS_STANDARD", "createTime": "2023-01-11T10:00:00Z", "updateTime": "2026-12-02T00:00:00Z"},
	}, "nextPageToken": "p2"}))
	f.handle("/v1beta/properties?pageToken=p2", mustJSON(t, map[string]any{"properties": []any{
		map[string]any{"name": "properties/2002", "parent": "properties/2001", "account": "accounts/100", "displayName": "Kelp EU", "propertyType": "PROPERTY_TYPE_SUBPROPERTY", "timeZone": "Europe/Paris", "currencyCode": "EUR", "industryCategory": "INDUSTRY_CATEGORY_UNSPECIFIED", "serviceLevel": "GOOGLE_ANALYTICS_360", "createTime": "2024-05-01T00:00:00Z"},
	}}))
	f.handle("/v1beta/properties/2001/customDimensions", mustJSON(t, map[string]any{"customDimensions": []any{
		map[string]any{"name": "properties/2001/customDimensions/1", "parameterName": "plan_tier", "displayName": "Plan tier", "description": "Subscription plan of the visitor", "scope": "USER", "disallowAdsPersonalization": true},
	}, "nextPageToken": "d2"}))
	f.handle("/v1beta/properties/2001/customDimensions?pageToken=d2", mustJSON(t, map[string]any{"customDimensions": []any{
		map[string]any{"name": "properties/2001/customDimensions/2", "parameterName": "article_id", "displayName": "Article", "scope": "EVENT"},
	}}))
	f.handle("/v1beta/properties/2001/customMetrics", mustJSON(t, map[string]any{"customMetrics": []any{
		map[string]any{"name": "properties/2001/customMetrics/1", "parameterName": "basket_value", "displayName": "Basket value", "description": "Value of the basket at checkout", "measurementUnit": "CURRENCY", "scope": "EVENT", "restrictedMetricType": []string{"REVENUE_DATA"}},
	}}))
	f.handle("/v1beta/properties/2001/dataStreams", mustJSON(t, map[string]any{"dataStreams": []any{
		map[string]any{"name": "properties/2001/dataStreams/3001", "type": "WEB_DATA_STREAM", "displayName": "kelp.example", "createTime": "2023-01-11T10:05:00Z", "updateTime": "2026-12-03T00:00:00Z", "webStreamData": map[string]any{"measurementId": "G-KELP12345", "defaultUri": "https://kelp.example", "firebaseAppId": ""}},
	}}))
	f.handle("/v1beta/properties/2001/keyEvents", mustJSON(t, map[string]any{"keyEvents": []any{
		map[string]any{"name": "properties/2001/keyEvents/11", "eventName": "purchase", "createTime": "2023-01-11T10:00:00Z", "deletable": false, "custom": false, "countingMethod": "ONCE_PER_EVENT"},
		map[string]any{"name": "properties/2001/keyEvents/12", "eventName": "sign_up", "createTime": "2023-02-01T00:00:00Z", "deletable": true, "custom": true, "countingMethod": "ONCE_PER_SESSION", "defaultValue": map[string]any{"numericValue": 5, "currencyCode": "GBP"}},
	}}))
	f.handle("/v1beta/properties/2001/firebaseLinks", mustJSON(t, map[string]any{"firebaseLinks": []any{
		map[string]any{"name": "properties/2001/firebaseLinks/1", "project": "projects/555000111", "createTime": "2023-03-01T00:00:00Z"},
	}}))
	f.handle("/v1beta/properties/2001/googleAdsLinks", mustJSON(t, map[string]any{"googleAdsLinks": []any{
		map[string]any{"name": "properties/2001/googleAdsLinks/2", "customerId": "9876543210", "creatorEmailAddress": trapEmail, "adsPersonalizationEnabled": true},
		map[string]any{"name": "properties/2001/googleAdsLinks/1", "customerId": "1234567890", "creatorEmailAddress": trapEmail},
	}}))
	f.handle("/v1alpha/properties/2001/audiences", mustJSON(t, map[string]any{"audiences": []any{
		map[string]any{"name": "properties/2001/audiences/41", "displayName": "Purchasers", "description": "Users who have made a purchase", "membershipDurationDays": 540, "adsPersonalizationEnabled": true, "createTime": "2023-01-11T10:00:00Z",
			"filterClauses": []any{map[string]any{"clauseType": "INCLUDE", "simpleFilter": map[string]any{"filterExpression": map[string]any{"dimensionOrMetricFilter": map[string]any{"fieldName": "customer_email", "stringFilter": map[string]any{"value": trapEmail}}}}}}},
		map[string]any{"name": "properties/2001/audiences/42", "displayName": "Engaged readers", "description": "Read three articles in a week", "membershipDurationDays": 30, "adsPersonalizationEnabled": false, "exclusionDurationMode": "EXCLUDE_TEMPORARILY", "eventTrigger": map[string]any{"eventName": "engaged_reader", "logCondition": "AUDIENCE_JOINED"}, "createTime": "2024-02-02T00:00:00Z"},
	}}))
	f.handle("/v1alpha/properties/2001/bigQueryLinks", mustJSON(t, map[string]any{"bigqueryLinks": []any{
		map[string]any{"name": "properties/2001/bigQueryLinks/abc", "project": "projects/987654321012", "datasetLocation": "EU", "dailyExportEnabled": true, "streamingExportEnabled": true, "freshDailyExportEnabled": false, "includeAdvertisingId": false, "createTime": "2023-04-01T00:00:00Z", "excludedEvents": []string{"debug_ping"}},
	}}))
	// The subproperty has nothing configured.
	for _, p := range []string{"customDimensions", "customMetrics", "dataStreams", "keyEvents", "firebaseLinks", "googleAdsLinks"} {
		f.handle("/v1beta/properties/2002/"+p, `{}`)
	}
	f.handle("/v1alpha/properties/2002/audiences", `{}`)
	f.handle("/v1alpha/properties/2002/bigQueryLinks", `{}`)
	// Traps: endpoints the plugin must never call.
	f.handle("/v1alpha/properties/2001/accessBindings", mustJSON(t, map[string]any{"accessBindings": []any{map[string]any{"name": "properties/2001/accessBindings/1", "user": trapEmail, "roles": []string{"predefinedRoles/viewer"}}}}))
	f.handle("/v1beta/properties/2001/dataStreams/3001/measurementProtocolSecrets", mustJSON(t, map[string]any{"measurementProtocolSecrets": []any{map[string]any{"name": "properties/2001/dataStreams/3001/measurementProtocolSecrets/1", "displayName": "server", "secretValue": trapSecret}}}))
	return f
}

// forbiddenPaths are endpoints whose answers hold people or secrets: user access, Measurement Protocol secrets and reports.
var forbiddenPaths = []string{"accessBindings", "userLinks", "measurementProtocolSecrets", ":runReport", ":runAccessReport", "dataSharingSettings"}

func serve(t *testing.T, f *fakeAdmin) *Source {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &Source{endpoint: srv.URL, tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"})}
}

func assertNothingForbidden(t *testing.T, f *fakeAdmin) {
	t.Helper()
	for _, p := range f.paths() {
		for _, bad := range forbiddenPaths {
			if strings.Contains(p, bad) {
				t.Errorf("the plugin called %s, which it must never read", p)
			}
		}
	}
}
