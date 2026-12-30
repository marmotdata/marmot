package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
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
	// handBackAbove is how long an access token has to last to be handed back. It is over the two minutes before the end in which the client library asks for a new one with every request.
	handBackAbove = 3 * time.Minute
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

// sendsKey is the context key of how often a message was sent.
type sendsKey struct{}

// joinSignIn sends a message once more when it was refused and the client library let that stand. It does so when another conversation, refused at the same moment, is already signing in again; the message then waits for that sign-in.
func joinSignIn(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	var sends atomic.Int32
	req = req.WithContext(context.WithValue(req.Context(), sendsKey{}, &sends))
	res, err := next(req)
	if err != nil || res.StatusCode != http.StatusUnauthorized || sends.Load() != 1 || req.GetBody == nil {
		return res, err
	}
	body, err := req.GetBody()
	if err != nil {
		return res, nil //nolint:nilerr // the refusal says more
	}
	_ = res.Body.Close()
	req.Body = body
	req.Header.Del("Authorization")
	return next(req)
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

	mu sync.Mutex
	// given holds the access token each exchange got, by the hash of what was sent: the identity token and the settings that go with it.
	given map[[sha256.Size]byte]accessAnswer
}

// accessAnswer is what Anthropic answers an exchange with.
type accessAnswer struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type,omitempty"`
	ExpiresIn   int    `json:"expires_in"`

	until time.Time
}

func (t *federationTransport) keep(sent [sha256.Size]byte, answer accessAnswer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(t.given, func(_ [sha256.Size]byte, a accessAnswer) bool { return now.After(a.until) })
	if t.given == nil {
		t.given = map[[sha256.Size]byte]accessAnswer{}
	}
	answer.until = now.Add(time.Duration(answer.ExpiresIn) * time.Second)
	t.given[sent] = answer
}

// handBack is the answer the same exchange got before, if its access token lasts long enough. The client library drops an access token after one refused message, also one it got since, and Anthropic takes the identity token once only.
func (t *federationTransport) handBack(sent [sha256.Size]byte) (accessAnswer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	answer, ok := t.given[sent]
	left := time.Until(answer.until)
	answer.ExpiresIn = int(left.Seconds())
	return answer, ok && left > handBackAbove
}

func (t *federationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !ownAnthropic(req.URL) {
		closeRequest(req)
		return nil, &RedirectError{To: req.URL.Scheme + "://" + req.URL.Host}
	}
	if req.URL.Path != config.TokenEndpoint {
		if sends, ok := req.Context().Value(sendsKey{}).(*atomic.Int32); ok {
			sends.Add(1)
		}
		return t.next.RoundTrip(req) //nolint:wrapcheck // the client says what was asked
	}
	if err := req.Context().Err(); err != nil {
		closeRequest(req)
		return nil, err //nolint:wrapcheck // the caller's own
	}
	asked, err := io.ReadAll(req.Body)
	closeRequest(req)
	if err != nil {
		return nil, fmt.Errorf("reading the exchange: %w", err)
	}
	sent := sha256.Sum256(asked)
	// Not ended with the caller's request: the token is used up once sent, and others wait for the same answer
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), signInTimeout)
	defer cancel()
	req = req.Clone(ctx)
	req.Body = io.NopCloser(bytes.NewReader(asked))
	res, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // the client says what was asked
	}
	defer res.Body.Close() //nolint:errcheck // nothing is left to read
	if res.StatusCode == http.StatusUnauthorized {
		if answer, ok := t.handBack(sent); ok {
			return answered(req, answer)
		}
	}
	if res.StatusCode != http.StatusOK {
		return nil, &FederationError{StatusCode: res.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSignInAnswer))
	if err != nil {
		return nil, fmt.Errorf("reading the access token: %w", err)
	}
	var answer accessAnswer
	if json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" || answer.ExpiresIn <= 0 || answer.TokenType != "" && !strings.EqualFold(answer.TokenType, "Bearer") {
		return nil, &FederationError{StatusCode: http.StatusOK}
	}
	t.keep(sent, answer)
	return answered(req, answer)
}

func answered(req *http.Request, answer accessAnswer) (*http.Response, error) {
	body, err := json.Marshal(answer) //nolint:gosec // G117: the client library reads the access token from here
	if err != nil {
		return nil, fmt.Errorf("handing on the access token: %w", err)
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}, nil
}

func closeRequest(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}
