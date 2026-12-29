package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/config"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// anthropicAPI is Anthropic's own API, the only address an identity token is sent to.
const anthropicAPI = "https://api.anthropic.com"

const (
	// signInTimeout bounds one exchange of an identity token.
	signInTimeout = 30 * time.Second
	// maxSignInAnswer is far more than an access token takes.
	maxSignInAnswer = 1 << 20
	// maxIdentityToken is the longest token Anthropic accepts.
	maxIdentityToken = 16 << 10
)

// signedToken is the form of a signed JWT.
var signedToken = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// FederationConfig is Claude workload identity federation: the OIDC token in IdentityTokenFile is exchanged for short-lived access tokens. The file is read for each exchange, so a token the kubelet replaces is picked up without a restart.
type FederationConfig struct {
	IdentityTokenFile string
	RuleID            string
	OrganizationID    string
	// ServiceAccountID may be empty, because the rule decides it.
	ServiceAccountID string
	// WorkspaceID may be empty when the rule covers one workspace.
	WorkspaceID string
}

// FederationError is a sign-in with a workload identity that failed. It repeats nothing of the identity token or of what the server answered.
type FederationError struct {
	// File says what is wrong with the identity token's file, without its path. It is empty when the token was sent.
	File string
	// StatusCode is what Anthropic answered with. 200 is an answer that held no access token.
	StatusCode int
}

func (e *FederationError) Error() string {
	if e.File != "" {
		return "signing in with the workload identity: the identity token file " + e.File
	}
	if e.StatusCode == http.StatusOK {
		return "signing in with the workload identity: the answer holds no access token"
	}
	return fmt.Sprintf("signing in with the workload identity: status %d", e.StatusCode)
}

// AnthropicsOwn reports whether baseURL is Anthropic's own API, which is also what an empty one means.
func AnthropicsOwn(baseURL string) bool {
	if baseURL == "" {
		return true
	}
	u, err := url.Parse(baseURL)
	return err == nil && ownAnthropic(u) && strings.Trim(u.Path, "/") == "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func ownAnthropic(u *url.URL) bool {
	return u.Scheme == "https" && strings.EqualFold(strings.TrimSuffix(u.Host, ":443"), "api.anthropic.com")
}

// ReadIdentityToken reads the OIDC token in a file. Anything else than one token is a *FederationError, so that another secret whose path was given by mistake is never sent.
func ReadIdentityToken(path string) (string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is operator configuration
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return "", &FederationError{File: fmt.Sprintf("could not be read: %v", err)}
	}
	token := strings.TrimSpace(string(raw))
	switch {
	case token == "":
		return "", &FederationError{File: "is empty"}
	case len(token) > maxIdentityToken, !signedToken.MatchString(token):
		return "", &FederationError{File: "does not hold an OIDC token (JWT)"}
	}
	return token, nil
}

// signIns holds one sign-in per workload identity. A model is built for every conversation, and Anthropic takes an identity token once only, so they have to share the access token it gave.
var signIns sync.Map

func signIn(fed FederationConfig) option.RequestOption {
	kept, _ := signIns.LoadOrStore(fed, option.WithFederationTokenProvider(
		func(context.Context) (string, error) { return ReadIdentityToken(fed.IdentityTokenFile) },
		option.FederationOptions{
			FederationRuleID: fed.RuleID,
			OrganizationID:   fed.OrganizationID,
			ServiceAccountID: fed.ServiceAccountID,
			WorkspaceID:      fed.WorkspaceID,
		},
	))
	return kept.(option.RequestOption) //nolint:errcheck,forcetypeassert // nothing else is stored
}

// federationHTTPClient makes the requests of every model that signs in with a workload identity. It has to be one client, because the SDK keeps an access token per client.
var federationHTTPClient = sync.OnceValue(func() *http.Client {
	return federationClient(modelHTTPClient().Transport)
})

func federationClient(next http.RoundTripper) *http.Client {
	return &http.Client{Transport: &federationTransport{next: next}, CheckRedirect: checkRedirect}
}

// federationTransport sends requests to Anthropic's own API only, and makes each exchange of an identity token to its end.
type federationTransport struct {
	next http.RoundTripper
}

func (t *federationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !ownAnthropic(req.URL) {
		closeRequest(req)
		return nil, &RedirectError{To: req.URL.Scheme + "://" + req.URL.Host}
	}
	if req.URL.Path != config.TokenEndpoint {
		return t.next.RoundTrip(req) //nolint:wrapcheck // the client says what was asked
	}
	if err := req.Context().Err(); err != nil {
		closeRequest(req)
		return nil, err //nolint:wrapcheck // the caller's own
	}
	// Not ended with the caller's request: the token is used up once sent, and others wait for the same answer
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), signInTimeout)
	defer cancel()
	res, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, err //nolint:wrapcheck // the client says what was asked
	}
	defer res.Body.Close() //nolint:errcheck // nothing is left to read
	if res.StatusCode != http.StatusOK {
		return nil, &FederationError{StatusCode: res.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSignInAnswer))
	if err != nil {
		return nil, fmt.Errorf("reading the access token: %w", err)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" || answer.ExpiresIn <= 0 || answer.TokenType != "" && !strings.EqualFold(answer.TokenType, "Bearer") {
		return nil, &FederationError{StatusCode: http.StatusOK}
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

func closeRequest(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}
