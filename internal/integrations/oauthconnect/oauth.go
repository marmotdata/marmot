package oauthconnect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

const maxTokenResponse = 1 << 20

// tokenResponse is a token endpoint's answer (RFC 6749 section 5.1).
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// exchange calls the token URL with the client authenticated by HTTP Basic, as RFC 6749 section 2.3.1 asks every server to accept, and once more with the credentials in the form body when the provider answers invalid_client, since some providers take them only there. Errors carry the provider's error code at most, never the response body, which could echo a credential.
func (s *Service) exchange(ctx context.Context, tokenURL string, a *app, form url.Values) (*tokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	status, body, err := s.post(ctx, tokenURL, a, form, true)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK && providerError(body) == "invalid_client" {
		// A provider checks the client before the code or refresh token, so the code has not been spent.
		if status, body, err = s.post(ctx, tokenURL, a, form, false); err != nil {
			return nil, err
		}
	}
	if status != http.StatusOK {
		if code := providerError(body); code != "" {
			return nil, fmt.Errorf("%w: %s answered %d %s", ErrProvider, redactURL(tokenURL), status, code)
		}
		return nil, fmt.Errorf("%w: %s answered %d", ErrProvider, redactURL(tokenURL), status)
	}
	var tok tokenResponse
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" {
		return nil, fmt.Errorf("%w: %s answered without an access token", ErrProvider, redactURL(tokenURL))
	}
	if tok.TokenType != "" && !strings.EqualFold(tok.TokenType, "bearer") {
		return nil, fmt.Errorf("%w: %s issued a %q token, and only bearer tokens are supported", ErrProvider, redactURL(tokenURL), tok.TokenType)
	}
	return &tok, nil
}

// post sends one token request, with the client's credentials in an HTTP Basic header when basic is set and in the form body (client_secret_post) otherwise.
func (s *Service) post(ctx context.Context, tokenURL string, a *app, form url.Values, basic bool) (int, []byte, error) {
	values := url.Values{}
	for k, v := range form {
		values[k] = v
	}
	if !basic {
		values.Set("client_id", a.clientID)
		values.Set("client_secret", a.clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(values.Encode()))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrProvider, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(a.clientID), url.QueryEscape(a.clientSecret))
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: calling %s failed", ErrProvider, redactURL(tokenURL))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: reading the answer of %s failed", ErrProvider, redactURL(tokenURL))
	}
	return resp.StatusCode, body, nil
}

// providerError returns the error code of a token endpoint's refusal when it is a short single word, and nothing otherwise.
func providerError(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error != "" && len(e.Error) < 64 && !strings.ContainsAny(e.Error, " \n") {
		return e.Error
	}
	return ""
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "the token URL"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// newHTTPClient dials only public addresses, checked on the address actually dialled so a name that resolves somewhere else at connect time gains nothing, and follows no redirect. A token URL is never on a private, local or loopback address, whatever plugins.community.allow_private_hosts says: Marmot sends it the client secret and refresh token itself, with no pipeline's owner confirming the endpoint.
func newHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !sandbox.HostReachable(ap.Addr(), false) {
				return fmt.Errorf("the address %s is not one Marmot connects to for a community plugin", address)
			}
			return nil
		},
	}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        10,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
