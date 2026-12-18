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

// exchange calls the token URL with the client authenticated by HTTP Basic, as RFC 6749 section 2.3.1 asks every server to accept. Errors carry the provider's error code at most, never the response body, which could echo a credential.
func (s *Service) exchange(ctx context.Context, tokenURL string, a *app, form url.Values) (*tokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProvider, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(a.clientID), url.QueryEscape(a.clientSecret))
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: calling %s failed", ErrProvider, redactURL(tokenURL))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return nil, fmt.Errorf("%w: reading the answer of %s failed", ErrProvider, redactURL(tokenURL))
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error != "" && len(e.Error) < 64 && !strings.ContainsAny(e.Error, " \n") {
			return nil, fmt.Errorf("%w: %s answered %d %s", ErrProvider, redactURL(tokenURL), resp.StatusCode, e.Error)
		}
		return nil, fmt.Errorf("%w: %s answered %d", ErrProvider, redactURL(tokenURL), resp.StatusCode)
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

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "the token URL"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// newHTTPClient dials only addresses Marmot may reach for a community plugin, checked on the address actually dialled so a name that resolves somewhere else at connect time gains nothing, and follows no redirect.
func newHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !sandbox.HostReachable(ap.Addr(), allowPrivate) {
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
