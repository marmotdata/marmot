package auth

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/rs/zerolog/log"
)

// Registration is unauthenticated and every accepted request becomes a row, so
// the bounds below are what stops anyone from filling the database with it.
const (
	maxDCRBodyBytes    = 4 << 10
	maxDCRRedirectURIs = 5
	maxRedirectURILen  = 256
)

// isLoopbackRedirectURI reports whether raw is a plain http redirect URI on this machine. The consent screen shows it, so it must say plainly where the code goes: userinfo before the host or a fragment would let a client make it read like another address.
func isLoopbackRedirectURI(raw string) bool {
	if len(raw) > maxRedirectURILen {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !plainRedirectURI(raw, u) {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAllowedExternalRedirectURI reports whether raw is an https redirect URI on an allowlisted host.
func isAllowedExternalRedirectURI(raw string, allowedHosts []string) bool {
	if len(allowedHosts) == 0 || len(raw) > maxRedirectURILen {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	if !plainRedirectURI(raw, u) {
		return false
	}
	for _, entry := range allowedHosts {
		if redirectHostMatches(entry, u) {
			return true
		}
	}
	return false
}

// plainRedirectURI reports whether a redirect URI has no userinfo and no fragment, which RFC 6749 forbids.
func plainRedirectURI(raw string, u *url.URL) bool {
	return u.User == nil && u.Fragment == "" && !strings.Contains(raw, "#") && u.Opaque == ""
}

// redirectHostMatches reports whether an allowlist entry matches the URI host; an explicit :443 counts as no port since the scheme is always https here.
func redirectHostMatches(entry string, u *url.URL) bool {
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return false
	}
	port := u.Port()
	if port == "443" {
		port = ""
	}
	if host, entryPort, err := net.SplitHostPort(strings.ToLower(entry)); err == nil {
		if entryPort == "443" {
			entryPort = ""
		}
		return host == hostname && port == entryPort
	}
	return strings.ToLower(entry) == hostname && port == ""
}

// clientExtraRedirectURIs are addresses that known clients register beside a loopback one, for sign-ins that Marmot does not serve unless the host is allowed. Such an address is left out of the registration instead of refusing the client: nothing is ever sent to it. Compared exactly, as the clients write them.
var clientExtraRedirectURIs = map[string]bool{
	// Cursor: https://cursor.com/docs/mcp and https://forum.cursor.com/t/171867
	"cursor://anysphere.cursor-mcp/oauth/callback":     true,
	"https://www.cursor.com/agents/mcp/oauth/callback": true,
	// VS Code: https://code.visualstudio.com/api/extension-guides/ai/mcp and fetchDynamicRegistration in its source
	"https://vscode.dev/redirect":          true,
	"https://insiders.vscode.dev/redirect": true,
}

// acceptedRedirectURIs returns the addresses to register, which is none when any is refused.
func acceptedRedirectURIs(uris, allowedHosts []string) []string {
	var accepted []string
	for _, uri := range uris {
		switch {
		case isLoopbackRedirectURI(uri) || isAllowedExternalRedirectURI(uri, allowedHosts):
			accepted = append(accepted, uri)
		case !clientExtraRedirectURIs[uri]:
			return nil
		}
	}
	return accepted
}

type dcrRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
}

type dcrResponse struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

func (h *Handler) handleDCR(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDCRBodyBytes)

	var req dcrRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if len(req.RedirectURIs) == 0 {
		respondOAuthError(w, http.StatusBadRequest, "invalid_client_metadata",
			"redirect_uris is required")
		return
	}

	if len(req.RedirectURIs) > maxDCRRedirectURIs {
		respondOAuthError(w, http.StatusBadRequest, "invalid_client_metadata",
			fmt.Sprintf("at most %d redirect_uris are accepted", maxDCRRedirectURIs))
		return
	}

	redirectURIs := acceptedRedirectURIs(req.RedirectURIs, h.config.Auth.DCR.AllowedRedirectHosts)
	if len(redirectURIs) == 0 {
		respondOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri",
			"redirect_uris must be loopback http URLs (http://localhost, http://127.0.0.1, or http://[::1]) or https URLs on a host listed in auth.dcr.allowed_redirect_hosts")
		return
	}

	if len(req.ClientName) > 128 {
		req.ClientName = req.ClientName[:128]
	}
	// The name is now stored, and Postgres refuses invalid UTF-8, which a byte cut or a hostile client can produce.
	req.ClientName = strings.ToValidUTF8(req.ClientName, "")

	if req.TokenEndpointAuthMethod != "" && req.TokenEndpointAuthMethod != "none" {
		respondOAuthError(w, http.StatusBadRequest, "invalid_client_metadata",
			"token_endpoint_auth_method must be \"none\" for public clients")
		return
	}

	clientID := uuid.New().String()

	client := &marmotOAuth2.ClientRecord{
		ID:            clientID,
		Name:          req.ClientName,
		RedirectURIs:  redirectURIs,
		GrantTypes:    []string{"authorization_code"},
		ResponseTypes: []string{"code"},
		Scopes:        []string{"openid"},
	}

	if err := h.oauthProvider.Store.RegisterClient(r.Context(), client); err != nil {
		log.Error().Err(err).Msg("Failed to store dynamically registered OAuth client")
		respondOAuthError(w, http.StatusInternalServerError, "server_error",
			"Could not register the client")
		return
	}

	resp := dcrResponse{
		ClientID:                clientID,
		ClientName:              req.ClientName,
		RedirectURIs:            redirectURIs,
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(resp)
}
