package keycloak

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Nerzal/gocloak/v14"
)

// pageSize is what every list asks for. Tests lower it to exercise paging.
var pageSize = 100

const (
	// maxPages bounds one list, so a server that keeps sending full pages cannot keep a run going for ever.
	maxPages = 1000
	// requestTimeout bounds one request.
	requestTimeout = 60 * time.Second
	// adminAPIScope is the client scope that puts the Admin REST API in a token's audience. Keycloak versions that have it refuse admin calls without it; older ones do not know it.
	adminAPIScope = "kc-admin-api"
)

// api wraps gocloak, a maintained Go client for Keycloak. gocloak signs in (client credentials or an admin's password), builds every request and decodes most answers into its typed models; lists whose models leave out what the plugin needs (a group's sub-group count, an admin event's ID) are decoded into the plugin's own small types over gocloak's authenticated request.
type api struct {
	kc    *gocloak.GoCloak
	base  string
	token string
}

// newAPI signs in to the configured realm. A service account first asks for the kc-admin-api scope, which recent Keycloak versions require for the Admin REST API, and signs in without it on a server that does not know the scope.
func newAPI(ctx context.Context, config *Config, transport http.RoundTripper, userAgent string) (*api, error) {
	kc := gocloak.NewClient(config.URL)
	rc := kc.RestyClient()
	rc.SetTimeout(requestTimeout)
	rc.SetHeader("User-Agent", userAgent)
	rc.SetRetryCount(0)
	rc.SetRedirectPolicy(noRedirects{})
	if transport != nil {
		rc.SetTransport(transport)
	}
	var (
		jwt *gocloak.JWT
		err error
	)
	switch config.method() {
	case methodPassword:
		jwt, err = kc.LoginAdmin(ctx, config.Username, config.Password, config.Realm)
	default:
		jwt, err = kc.LoginClient(ctx, config.ClientID, config.ClientSecret, config.Realm, "openid "+adminAPIScope)
		if err != nil && strings.Contains(err.Error(), "invalid_scope") {
			jwt, err = kc.LoginClient(ctx, config.ClientID, config.ClientSecret, config.Realm)
		}
	}
	if err != nil {
		return nil, wrap("signing in to Keycloak realm "+config.Realm, err)
	}
	if jwt == nil || jwt.AccessToken == "" {
		return nil, fmt.Errorf("signing in to Keycloak realm %s: Keycloak sent no access token", config.Realm)
	}
	return &api{kc: kc, base: config.URL, token: jwt.AccessToken}, nil
}

// noRedirects refuses redirects, so a token is never sent on to another address.
type noRedirects struct{}

func (noRedirects) Apply(req *http.Request, via []*http.Request) error {
	return errors.New("Keycloak answered with a redirect; set url to the address it redirects to")
}

// apiError is a call Keycloak answered with an error status.
type apiError struct {
	op     string
	status int
	msg    string
}

func (e *apiError) Error() string {
	if e.status == 0 {
		return e.op + ": " + e.msg
	}
	msg := fmt.Sprintf("%s: Keycloak answered %d", e.op, e.status)
	switch e.status {
	case http.StatusUnauthorized:
		msg += " (the sign-in was refused or the token lacks the Admin REST API audience)"
	case http.StatusForbidden:
		msg += " (the account lacks a realm-management role this needs)"
	}
	return msg
}

// statusOf returns the HTTP status of a Keycloak error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

// wrap turns what gocloak returned into an apiError that carries the status, without the server's message, which can echo what was sent.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var ge *gocloak.APIError
	if errors.As(err, &ge) {
		msg := ""
		if ge.Code == 0 {
			msg = capText(oneLine(ge.Message), 300)
		}
		return &apiError{op: op, status: ge.Code, msg: msg}
	}
	return &apiError{op: op, msg: capText(oneLine(err.Error()), 300)}
}

// getJSON reads one Admin REST API path under a realm into out, through gocloak's authenticated request.
func (a *api) getJSON(ctx context.Context, op, realm string, query url.Values, out any, path ...string) error {
	u := strings.TrimRight(a.base, "/") + "/admin/realms/" + url.PathEscape(realm)
	for _, p := range path {
		u += "/" + url.PathEscape(p)
	}
	resp, err := a.kc.GetRequestWithBearerAuth(ctx, a.token).SetQueryParamsFromValues(query).Get(u)
	if err != nil {
		return &apiError{op: op, msg: capText(oneLine(err.Error()), 300)}
	}
	if resp.IsError() {
		return &apiError{op: op, status: resp.StatusCode()}
	}
	if err := json.Unmarshal(resp.Body(), out); err != nil {
		return fmt.Errorf("%s: decoding the answer: %w", op, err)
	}
	return nil
}

// pages reads every page of a first/max list. call reads the page starting at first and returns how many items it held.
func pages(op string, call func(first, max int) (int, error)) error {
	first := 0
	for range maxPages {
		n, err := call(first, pageSize)
		if err != nil {
			return err
		}
		if n < pageSize {
			return nil
		}
		first += n
	}
	return fmt.Errorf("%s: more than %d pages", op, maxPages)
}

func ptr[T any](v T) *T { return &v }

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func boolOf(p *bool) bool { return p != nil && *p }

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// oneLine drops control characters and folds whitespace, so text from Keycloak cannot forge log lines or break a list.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func itoa(i int) string { return strconv.Itoa(i) }
