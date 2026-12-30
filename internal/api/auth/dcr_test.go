package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/pkg/config"
)

func newDCRHandler() *Handler {
	provider := marmotOAuth2.NewProvider([]byte("test-secret-key-for-dcr-tests"), marmotOAuth2.NewMemoryRepository())
	return &Handler{
		oauthProvider: provider,
		config:        &config.Config{},
	}
}

func TestDCR_Success(t *testing.T) {
	h := newDCRHandler()

	body := `{"redirect_uris":["http://localhost:9999/callback"],"client_name":"Test Client"}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp dcrResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if resp.ClientID == "" {
		t.Fatal("expected non-empty client_id")
	}
	if resp.ClientName != "Test Client" {
		t.Fatalf("expected client_name 'Test Client', got %q", resp.ClientName)
	}
	if len(resp.RedirectURIs) != 1 || resp.RedirectURIs[0] != "http://localhost:9999/callback" {
		t.Fatalf("unexpected redirect_uris: %v", resp.RedirectURIs)
	}
	if resp.TokenEndpointAuthMethod != "none" {
		t.Fatalf("expected token_endpoint_auth_method 'none', got %q", resp.TokenEndpointAuthMethod)
	}

	_, err := h.oauthProvider.Store.GetClient(req.Context(), resp.ClientID)
	if err != nil {
		t.Fatalf("client not found in store: %v", err)
	}
}

func TestDCR_MissingRedirectURIs(t *testing.T) {
	h := newDCRHandler()

	body := `{"client_name":"Bad Client"}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}

	var resp oauthErrorResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp)
	if resp.Error != "invalid_client_metadata" {
		t.Fatalf("expected error 'invalid_client_metadata', got %q", resp.Error)
	}
}

func TestDCR_InvalidAuthMethod(t *testing.T) {
	h := newDCRHandler()

	body := `{"redirect_uris":["http://localhost:9999/cb"],"token_endpoint_auth_method":"client_secret_basic"}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestDCR_InvalidBody(t *testing.T) {
	h := newDCRHandler()

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader("not json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestDCR_NonLoopbackRedirectURI_Rejected(t *testing.T) {
	cases := []string{
		`{"redirect_uris":["https://attacker.com/cb"]}`,
		`{"redirect_uris":["http://attacker.com/cb"]}`,
		`{"redirect_uris":["http://example.com/cb"]}`,
		`{"redirect_uris":["http://localhost.attacker.com/cb"]}`,
		`{"redirect_uris":["javascript:alert(1)"]}`,
		`{"redirect_uris":["http://localhost/cb","http://attacker.com/cb"]}`,
	}

	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			h := newDCRHandler()
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.handleDCR(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %q, got %d: %s", body, rec.Code, rec.Body.String())
			}

			var resp oauthErrorResponse
			_ = json.NewDecoder(rec.Body).Decode(&resp)
			if resp.Error != "invalid_redirect_uri" {
				t.Fatalf("expected error 'invalid_redirect_uri' for %q, got %q", body, resp.Error)
			}
		})
	}
}

func TestDCR_LoopbackRedirectURIs_Accepted(t *testing.T) {
	cases := []string{
		`{"redirect_uris":["http://localhost:9999/callback"]}`,
		`{"redirect_uris":["http://localhost/callback"]}`,
		`{"redirect_uris":["http://127.0.0.1:54321/cb"]}`,
		`{"redirect_uris":["http://[::1]:8080/cb"]}`,
	}

	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			h := newDCRHandler()
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.handleDCR(rec, req)

			if rec.Code != http.StatusCreated {
				t.Fatalf("expected 201 for %q, got %d: %s", body, rec.Code, rec.Body.String())
			}
		})
	}
}

func newDCRHandlerWithHosts(hosts ...string) *Handler {
	h := newDCRHandler()
	h.config.Auth.DCR.AllowedRedirectHosts = hosts
	return h
}

func TestDCR_AllowlistedExternalRedirectURIs_Accepted(t *testing.T) {
	cases := []string{
		`{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`,
		`{"redirect_uris":["https://CLAUDE.AI/api/mcp/auth_callback"]}`,
		`{"redirect_uris":["https://claude.ai:443/api/mcp/auth_callback"]}`,
		`{"redirect_uris":["https://claude.ai/cb?state=keep"]}`,
		`{"redirect_uris":["http://localhost:9999/callback","https://claude.ai/api/mcp/auth_callback"]}`,
	}

	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			h := newDCRHandlerWithHosts("claude.ai")
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.handleDCR(rec, req)

			if rec.Code != http.StatusCreated {
				t.Fatalf("expected 201 for %q, got %d: %s", body, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestDCR_ExternalRedirectURIs_RejectedDespiteAllowlist(t *testing.T) {
	cases := []string{
		`{"redirect_uris":["http://claude.ai/api/mcp/auth_callback"]}`,
		`{"redirect_uris":["https://evil.com/cb"]}`,
		`{"redirect_uris":["https://sub.claude.ai/cb"]}`,
		`{"redirect_uris":["https://claude.ai.evil.com/cb"]}`,
		`{"redirect_uris":["https://claude.ai:8443/cb"]}`,
		`{"redirect_uris":["https://claude.ai/cb#fragment"]}`,
		`{"redirect_uris":["https://claude.ai/cb#"]}`,
		`{"redirect_uris":["https://claude.ai@evil.com/cb"]}`,
		`{"redirect_uris":["https://claude.ai/cb","https://evil.com/cb"]}`,
	}

	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			h := newDCRHandlerWithHosts("claude.ai")
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.handleDCR(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %q, got %d: %s", body, rec.Code, rec.Body.String())
			}

			var resp oauthErrorResponse
			_ = json.NewDecoder(rec.Body).Decode(&resp)
			if resp.Error != "invalid_redirect_uri" {
				t.Fatalf("expected error 'invalid_redirect_uri' for %q, got %q", body, resp.Error)
			}
		})
	}
}

func TestDCR_UppercaseAllowlistEntry(t *testing.T) {
	h := newDCRHandlerWithHosts("CLAUDE.AI")

	body := `{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for uppercase entry, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDCR_AllowlistEntryWithPort(t *testing.T) {
	h := newDCRHandlerWithHosts("claude.ai:8443")

	body := `{"redirect_uris":["https://claude.ai:8443/cb"]}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for matching port, got %d: %s", rec.Code, rec.Body.String())
	}

	h = newDCRHandlerWithHosts("claude.ai:8443")
	body = `{"redirect_uris":["https://claude.ai/cb"]}`
	req = httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()

	h.handleDCR(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing port, got %d: %s", rec.Code, rec.Body.String())
	}
}

func register(t *testing.T, h *Handler, uris ...string) (int, dcrResponse) {
	t.Helper()
	body, err := json.Marshal(dcrRequest{RedirectURIs: uris, ClientName: "An editor"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.handleDCR(rec, httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(string(body))))
	var resp dcrResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp)
	return rec.Code, resp
}

const (
	cursorApp   = "cursor://anysphere.cursor-mcp/oauth/callback"
	cursorWeb   = "https://www.cursor.com/agents/mcp/oauth/callback"
	cursorLocal = "http://localhost:8787/callback"
)

// The lists are what the makers say their apps send: Cursor on its forum and in its docs, VS Code in its source.
func TestDCR_KnownClientsRegisterWithTheirLoopbackAddresses(t *testing.T) {
	vsCodeLocal := []string{"http://127.0.0.1/", "http://127.0.0.1:33418/"}
	cases := map[string]struct {
		hosts, sent, registered []string
	}{
		"Cursor with three addresses": {nil, []string{cursorApp, cursorWeb, cursorLocal}, []string{cursorLocal}},
		"Cursor with two addresses":   {nil, []string{cursorWeb, cursorLocal}, []string{cursorLocal}},
		"Cursor with its host allowed": {[]string{"www.cursor.com"}, []string{cursorApp, cursorWeb, cursorLocal},
			[]string{cursorWeb, cursorLocal}},
		"VS Code": {nil, append([]string{"https://insiders.vscode.dev/redirect", "https://vscode.dev/redirect"}, vsCodeLocal...), vsCodeLocal},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newDCRHandlerWithHosts(c.hosts...)
			code, resp := register(t, h, c.sent...)
			if code != http.StatusCreated {
				t.Fatalf("expected 201, got %d", code)
			}
			if !slices.Equal(resp.RedirectURIs, c.registered) {
				t.Fatalf("the client is told %v, want %v", resp.RedirectURIs, c.registered)
			}
			client, err := h.oauthProvider.Store.GetClient(t.Context(), resp.ClientID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(client.GetRedirectURIs(), c.registered) {
				t.Fatalf("stored %v, want %v", client.GetRedirectURIs(), c.registered)
			}
		})
	}
}

func TestDCR_AddressesNearThoseOfKnownClientsAreRefused(t *testing.T) {
	for _, uri := range []string{
		"cursor://anysphere.cursor-mcp/oauth/callback/",
		"cursor://anysphere.cursor-mcp/oauth/callback?to=x",
		"cursor://anysphere.cursor-mcp/oauth/callback#x",
		"cursor://anysphere.cursor-mcp/oauth/other",
		"cursor://another.extension/oauth/callback",
		"cursor://user@anysphere.cursor-mcp/oauth/callback",
		"Cursor://anysphere.cursor-mcp/oauth/callback",
		"cursor:anysphere.cursor-mcp/oauth/callback",
		"vscode://anysphere.cursor-mcp/oauth/callback",
		"vscode://dynamicauthprovider/redirect",
		"https://cursor.com/agents/mcp/oauth/callback",
		"https://www.cursor.com/agents/mcp/oauth/callback?to=x",
		"https://www.cursor.com.example.net/agents/mcp/oauth/callback",
		"http://www.cursor.com/agents/mcp/oauth/callback",
		"https://vscode.dev/redirect/",
		"https://vscode.dev/redirect?url=x",
		"https://vscode.dev:8443/redirect",
		"https://other.vscode.dev/redirect",
		"http://vscode.dev/redirect",
	} {
		t.Run(uri, func(t *testing.T) {
			if code, resp := register(t, newDCRHandler(), cursorLocal, uri); code != http.StatusBadRequest || resp.ClientID != "" {
				t.Fatalf("expected 400 and no client, got %d %q", code, resp.ClientID)
			}
		})
	}
}

func TestDCR_NoClientHasOnlyAddressesThatAreLeftOut(t *testing.T) {
	for uri := range clientExtraRedirectURIs {
		if code, _ := register(t, newDCRHandler(), uri); code != http.StatusBadRequest {
			t.Errorf("%s alone: expected 400, got %d", uri, code)
		}
	}
	if code, _ := register(t, newDCRHandler(), cursorApp, cursorWeb); code != http.StatusBadRequest {
		t.Errorf("both of Cursor's: expected 400, got %d", code)
	}
}

func TestAuthorize_SendsNothingToAnAddressThatWasLeftOut(t *testing.T) {
	h := newDCRHandler()
	_, client := register(t, h, cursorApp, cursorWeb, cursorLocal)
	authorize := func(redirect string) *httptest.ResponseRecorder {
		q := url.Values{"client_id": {client.ClientID}, "response_type": {"code"}, "scope": {"openid"}, "state": {"a-state-that-is-long-enough"}, "redirect_uri": {redirect},
			"code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"}}
		rec := httptest.NewRecorder()
		h.handleAuthorize(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil))
		return rec
	}
	for _, redirect := range []string{cursorApp, cursorWeb} {
		rec := authorize(redirect)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: expected a plain 400, got %d to %q", redirect, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := authorize(cursorLocal); !strings.HasSuffix(rec.Header().Get("Location"), "/login?oauth_pending=1") {
		t.Errorf("the loopback address should ask for consent, got %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}
