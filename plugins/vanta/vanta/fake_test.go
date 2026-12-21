package vanta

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

// The fake answers the Manage Vanta REST API the way Vanta's published OpenAPI spec (https://developer.vanta.com/reference/manage-vanta.json) and its authentication guide document it: a JSON client credentials exchange at /oauth/token, bearer tokens on /v1, lists wrapped as {"results": {"data": [...], "pageInfo": {...}}} with pageSize and pageCursor, and records shaped like the spec's examples. A request with no route answers 404, so a request the plugin builds differently fails the test. The records carry the email addresses, account managers and contract details Vanta sends, so the tests can check none of them reaches the catalog.

const (
	testClientID = "vci_test"
	testSecret   = "vcs_test_secret"
	testOrg      = "69c55d93ca5e7c5217d4c993"
)

type route struct {
	Method string
	Path   string
	// Query holds parameters the request must carry with these values; an empty value means absent. Others are not checked.
	Query  map[string]string
	Status int
	Body   any
}

type call struct {
	Method string
	Path   string
	Query  url.Values
	Auth   string
}

type fakeVanta struct {
	srv    *httptest.Server
	cert   tls.Certificate
	pool   *x509.CertPool
	mu     sync.Mutex
	routes []route
	log    []call
	// tokens counts the tokens issued; each new one revokes the last, as Vanta does.
	tokens int
	// revoke, when set, makes the next API call answer 401 once.
	revoke bool
}

func newFake(t *testing.T) *fakeVanta {
	f := &fakeVanta{routes: discoveryRoutes()}
	f.cert, f.pool = testCert(t)
	f.srv = httptest.NewUnstartedServer(f.handler())
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{f.cert}, MinVersion: tls.VersionTLS12}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// testCert makes a self-signed certificate for api.vanta.com, so the fake can stand in for the real host, and a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "vanta fake"},
		DNSNames:              []string{"api.vanta.com", "localhost"},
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

// certFile writes the fake's certificate where SSL_CERT_FILE can name it.
func (f *fakeVanta) certFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "fake.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.cert.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// override puts a route ahead of the others.
func (f *fakeVanta) override(r route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append([]route{r}, f.routes...)
}

func (f *fakeVanta) calls(method, path string) []call {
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

func (f *fakeVanta) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		out = append(out, c.Path)
	}
	return out
}

func token(n int) string { return "vat_" + strings.Repeat("x", n) }

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeVanta) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.log = append(f.log, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Auth: r.Header.Get("Authorization")})
		f.mu.Unlock()

		if r.URL.Path == "/oauth/token" {
			var body map[string]string
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(raw, &body) != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
				return
			}
			if body["client_id"] != testClientID || body["client_secret"] != testSecret || body["grant_type"] != "client_credentials" {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "Client authentication failed"})
				return
			}
			if body["scope"] != readScope {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope"})
				return
			}
			f.mu.Lock()
			f.tokens++
			n := f.tokens
			f.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"access_token": token(n), "expires_in": 3600, "token_type": "Bearer"})
			return
		}

		f.mu.Lock()
		current := token(f.tokens)
		revoke := f.revoke
		f.revoke = false
		routes := f.routes
		f.mu.Unlock()
		if revoke || r.Header.Get("Authorization") != "Bearer "+current {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"name": "UnauthorizedError", "message": "Invalid or expired token"})
			return
		}
		q := r.URL.Query()
	next:
		for _, rt := range routes {
			if rt.Method != r.Method || "/v1"+rt.Path != r.URL.Path {
				continue
			}
			for k, v := range rt.Query {
				if q.Get(k) != v {
					continue next
				}
			}
			status := rt.Status
			if status == 0 {
				status = http.StatusOK
			}
			writeJSON(w, status, rt.Body)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"name": "NotFoundError", "message": "no route for " + r.Method + " " + r.URL.String()})
	}
}

// source is a Source that reaches the fake.
func (f *fakeVanta) source() *Source {
	base, _ := url.Parse(f.srv.URL + "/v1")
	return &Source{
		httpClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.pool, MinVersion: tls.VersionTLS12}}},
		sleep:      func(context.Context, time.Duration) error { return nil },
		apiBase:    base,
	}
}

func (f *fakeVanta) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"client_id": testClientID, "client_secret": testSecret, "tags": []any{"vanta"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

type obj = map[string]any

var firstPage = map[string]string{"pageSize": "100", "pageCursor": ""}

func get(path string, data []obj) route {
	return route{Method: http.MethodGet, Path: path, Query: firstPage, Body: pageOf(data, "")}
}

func pageOf(data []obj, next string) obj {
	info := obj{"hasNextPage": next != "", "hasPreviousPage": false, "startCursor": "c0", "endCursor": "c0"}
	if next != "" {
		info["endCursor"] = next
	}
	return obj{"results": obj{"data": data, "pageInfo": info}}
}

func ownerOf(name string) obj {
	return obj{"id": "65e1efde08e8478f143a8ff9", "displayName": name, "emailAddress": strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@acme.example"}
}

func controlBody(id, name string, extra obj) obj {
	c := obj{"id": id, "externalId": nil, "name": name, "description": "Checks " + name, "source": "Vanta", "domains": []string{"CRYPTOGRAPHIC_PROTECTIONS"},
		"owner": nil, "role": nil, "customFields": []obj{{"label": "Secret context", "value": "custom-field-value"}}, "creationDate": nil, "modificationDate": nil}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func testBody(id, name, status string, extra obj) obj {
	t := obj{"id": id, "name": name, "lastTestRunDate": "2026-12-20T20:17:38.463Z", "latestFlipDate": nil, "description": "Verifies " + name + ".\n",
		"failureDescription": "Some resources fail.", "remediationDescription": "Fix them.\n", "version": obj{"major": 1, "minor": 2}, "category": "Account security",
		"integrations": []string{"aws"}, "status": status, "deactivatedStatusInfo": obj{"isDeactivated": status == "DEACTIVATED", "deactivatedReason": nil, "lastUpdatedDate": nil},
		"remediationStatusInfo": obj{"status": "PASS", "soonestRemediateByDate": nil, "itemCount": 3}, "owner": nil}
	for k, v := range extra {
		t[k] = v
	}
	return t
}

func discoveryRoutes() []route {
	return []route{
		{Method: http.MethodGet, Path: "/organization", Body: obj{"id": testOrg, "displayName": "Acme", "region": "us-east-1"}},
		get("/frameworks", []obj{
			{"id": "soc2", "status": "ACTIVE", "displayName": "SOC 2", "shorthandName": "SOC 2", "description": "AICPA framework.", "isPurchased": true,
				"activeVariants": []obj{{"id": "SOC2_SECURITY", "label": "Security"}}, "numControlsCompleted": 43, "numControlsTotal": 86,
				"numDocumentsPassing": 7, "numDocumentsTotal": 16, "numTestsPassing": 21, "numTestsTotal": 46},
			{"id": "iso27001", "displayName": "ISO 27001", "shorthandName": "ISO 27001", "description": "", "isPurchased": false,
				"numControlsCompleted": -1, "numControlsTotal": -1, "numDocumentsPassing": -1, "numDocumentsTotal": -1, "numTestsPassing": -1, "numTestsTotal": -1},
		}),
		{Method: http.MethodGet, Path: "/controls", Query: firstPage, Body: pageOf([]obj{
			controlBody("ctl-enc", "Data encryption utilized", obj{"externalId": "CRY-104", "owner": ownerOf("Ada Lovelace"), "role": "CONTROLLER",
				"implementationDetails": "Encryption is enforced\n\n\n for data at rest."}),
		}, "cursor-2")},
		{Method: http.MethodGet, Path: "/controls", Query: map[string]string{"pageSize": "100", "pageCursor": "cursor-2"}, Body: pageOf([]obj{
			controlBody("ctl-access", "Access reviews performed", obj{"source": "Custom", "creationDate": "2026-01-02T00:00:00.000Z", "modificationDate": "2026-02-02T00:00:00.000Z"}),
		}, "")},
		get("/frameworks/soc2/controls", []obj{controlBody("ctl-enc", "Data encryption utilized", nil), controlBody("ctl-access", "Access reviews performed", nil)}),
		get("/controls/ctl-enc/tests", []obj{testBody("aws-encryption", "AWS storage encrypted", "OK", nil)}),
		get("/controls/ctl-access/tests", []obj{testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", nil), testBody("old-test", "Old test", "DEACTIVATED", nil)}),
		get("/integrations", []obj{
			{"integrationId": "aws", "displayName": "AWS", "resourceKinds": []string{"AwsAccount", "S3Bucket"}, "connections": []obj{
				{"connectionId": "c1", "isDisabled": false, "connectionErrorMessage": nil},
				{"connectionId": "c2", "isDisabled": true, "connectionErrorMessage": "Authorization error for 123456789012"},
			}},
		}),
		get("/tests", []obj{
			testBody("aws-encryption", "AWS storage encrypted", "OK", nil),
			testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", obj{"owner": ownerOf("Grace Hopper"), "latestFlipDate": "2026-12-01T00:00:00.000Z", "integrations": []string{"aws", "okta"}}),
			testBody("old-test", "Old test", "DEACTIVATED", nil),
		}),
		get("/policies", []obj{
			{"id": "code-of-conduct", "name": "Code of Conduct", "description": "Standard of conduct.", "status": "OK", "approvedAtDate": "2026-01-15T10:30:00.000Z",
				"latestVersion": obj{"status": "APPROVED"}, "latestApprovedVersion": obj{"versionId": "65f1a8b2", "documents": []obj{
					{"language": "FR", "slugId": "fr1", "url": "https://app.vanta.com/c/acme/doc/Policy-fr1"},
					{"language": "EN", "slugId": "en1", "url": "https://app.vanta.com/c/acme/doc/Policy-en1"},
				}}},
			{"id": "draft-policy", "name": "Draft policy", "description": "", "status": "NEEDS_REMEDIATION", "approvedAtDate": nil, "latestVersion": obj{"status": "DRAFT"}, "latestApprovedVersion": nil},
		}),
		get("/vendors", []obj{
			vendorBody("v-aws", "Amazon", "MANAGED", nil),
			vendorBody("v-s3", "Amazon S3", "MANAGED", obj{"parentVendor": obj{"id": "v-aws", "name": "Amazon", "status": "MANAGED", "websiteUrl": nil}}),
			vendorBody("v-old", "Old vendor", "ARCHIVED", nil),
		}),
		// Never called: the people list, which a test fails on if the plugin asks for it.
		get("/people", []obj{{"id": "p1", "emailAddress": "people-trap@acme.example"}}),
	}
}

func vendorBody(id, name, status string, extra obj) obj {
	v := obj{"id": id, "name": name, "websiteUrl": "https://" + strings.ToLower(strings.ReplaceAll(name, " ", "")) + ".example/", "accountManagerName": "John Doe",
		"accountManagerEmail": "john@vendor.example", "servicesProvided": "Cloud hosting", "additionalNotes": "secret notes", "authDetails": obj{"method": "O_AUTH"},
		"securityOwnerUserId": "u1", "businessOwnerUserId": "u2", "contractStartDate": "2024-02-01T00:00:00.000Z", "contractRenewalDate": "2025-02-01T00:00:00.000Z",
		"contractTerminationDate": nil, "lastSecurityReviewCompletionDate": "2026-01-01T00:00:00.000Z", "nextSecurityReviewDueDate": "2027-01-01T00:00:00.000Z",
		"isVisibleToAuditors": true, "isRiskAutoScored": true, "categoryId": "1", "category": obj{"displayName": "cloudMonitoring"}, "riskAttributeIds": []string{},
		"status": status, "inherentRiskLevel": "HIGH", "residualRiskLevel": "MEDIUM", "vendorHeadquarters": "USA", "contractAmount": obj{"amount": 1000000, "currency": "USD"},
		"customFields": nil, "latestDecision": obj{"status": "APPROVED", "lastUpdatedAt": "2024-01-01T00:00:00.000Z"}, "linkedTaskTrackerTaskProcurementRequest": nil}
	for k, val := range extra {
		v[k] = val
	}
	return v
}
