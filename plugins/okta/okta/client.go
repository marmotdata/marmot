package okta

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	oktasdk "github.com/okta/okta-sdk-golang/v6/okta"
)

const (
	// pageSize is what every list asks for; Okta caps most lists at 200.
	pageSize = 200
	// maxPages bounds one list, so a server that keeps sending a next link cannot keep a run going for ever.
	maxPages = 500
	// requestTimeout bounds one request, retries for rate limits included.
	requestTimeout = 60 * time.Second
)

// Okta OAuth 2.0 scopes, asked for per operation so a service app needs only those its pipeline uses.
const (
	scopeGroupsRead   = "okta.groups.read"
	scopeGroupsManage = "okta.groups.manage"
	scopeUsersRead    = "okta.users.read"
	scopeAppsRead     = "okta.apps.read"
	scopeLogsRead     = "okta.logs.read"
)

// api wraps Okta's official Go SDK. The SDK signs every request (an API token, or a private key JWT traded for an access token with DPoP when the org asks for it), retries rate-limited calls and builds each request; the plugin decodes the raw response body into its own small types, so it never holds more of a user's profile than it reports and a field Okta adds that the SDK's generated models do not know cannot fail a run.
type api struct {
	sdk *oktasdk.APIClient
}

// newAPI builds an SDK client for one operation. Every setting the SDK could otherwise pick up from ~/.okta/okta.yaml or OKTA_CLIENT_* variables is set here, so the plugin's config is the only source.
func newAPI(config *Config, transport http.RoundTripper, userAgent string, scopes []string) (*api, error) {
	hc := &http.Client{Timeout: requestTimeout}
	if transport != nil {
		hc.Transport = transport
	}
	opts := []oktasdk.ConfigSetter{
		oktasdk.WithOrgUrl(config.OrgURL),
		oktasdk.WithHttpClientPtr(hc),
		oktasdk.WithCache(false),
		oktasdk.WithProxyHost(""),
		oktasdk.WithProxyPort(0),
		oktasdk.WithProxyUsername(""),
		oktasdk.WithProxyPassword(""),
		oktasdk.WithUserAgentExtra(userAgent),
		oktasdk.WithRequestTimeout(int64(requestTimeout / time.Second)),
		oktasdk.WithRateLimitMaxRetries(3),
		oktasdk.WithRateLimitMaxBackOff(60),
		oktasdk.WithRateLimitPrevent(false),
		oktasdk.WithDebug(false),
	}
	switch config.method() {
	case methodPrivateKey:
		opts = append(opts,
			oktasdk.WithAuthorizationMode("PrivateKey"),
			oktasdk.WithToken(""),
			oktasdk.WithClientId(config.ClientID),
			oktasdk.WithScopes(scopes),
			oktasdk.WithPrivateKey(config.PrivateKey),
			oktasdk.WithPrivateKeyId(config.PrivateKeyID),
		)
	default:
		opts = append(opts,
			oktasdk.WithAuthorizationMode("SSWS"),
			oktasdk.WithToken(config.APIToken),
		)
	}
	cfg, err := oktasdk.NewConfiguration(opts...)
	if err != nil {
		return nil, fmt.Errorf("configuring the Okta client: %w", err)
	}
	return &api{sdk: oktasdk.NewAPIClient(cfg)}, nil
}

// apiError is a response Okta answered with an error status.
type apiError struct {
	op      string
	status  int
	code    string
	summary string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s: Okta answered %d", e.op, e.status)
	if e.code != "" {
		msg += " " + e.code
	}
	if e.summary != "" {
		msg += ": " + e.summary
	}
	return msg
}

// statusOf returns the HTTP status of an Okta error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

// body checks what one SDK call returned and gives the raw response body. A 2xx answer is used even when the SDK could not decode it into its own models, since the plugin decodes it itself.
func body(op string, resp *oktasdk.APIResponse, callErr error) ([]byte, http.Header, error) {
	if resp == nil || resp.Response == nil {
		if callErr == nil {
			callErr = errors.New("no response")
		}
		return nil, nil, fmt.Errorf("%s: %w", op, callErr)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	_ = resp.Body.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: reading the response: %w", op, err)
	}
	if resp.StatusCode >= 300 {
		e := &apiError{op: op, status: resp.StatusCode}
		var envelope struct {
			ErrorCode    string `json:"errorCode"`
			ErrorSummary string `json:"errorSummary"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			e.code = oneLine(envelope.ErrorCode)
			e.summary = capText(oneLine(envelope.ErrorSummary), 300)
		}
		return nil, nil, e
	}
	return raw, resp.Header, nil
}

// decodeBody decodes a 2xx answer into out.
func decodeBody(op string, resp *oktasdk.APIResponse, callErr error, out any) error {
	raw, _, err := body(op, resp, callErr)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return fmt.Errorf("%s: Okta sent an empty answer", op)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: decoding the answer: %w", op, err)
	}
	return nil
}

// listAll reads every page of a list. call makes one SDK request from the after cursor ("" for the first page); the next cursor comes from the Link header Okta sends with rel="next".
func listAll[T any](op string, call func(after string) (*oktasdk.APIResponse, error)) ([]T, error) {
	var out []T
	after := ""
	seen := map[string]bool{}
	for range maxPages {
		resp, callErr := call(after)
		raw, header, err := body(op, resp, callErr)
		if err != nil {
			return nil, err
		}
		var page []T
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, fmt.Errorf("%s: decoding a page: %w", op, err)
			}
		}
		out = append(out, page...)
		next, ok, err := nextCursor(header)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		if !ok {
			return out, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("%s: Okta sent the same page cursor twice", op)
		}
		seen[next] = true
		after = next
	}
	return nil, fmt.Errorf("%s: more than %d pages", op, maxPages)
}

// nextCursor finds the after cursor of the rel="next" link, if there is one.
func nextCursor(header http.Header) (string, bool, error) {
	for _, value := range header.Values("Link") {
		for _, link := range strings.Split(value, ",") {
			parts := strings.Split(link, ";")
			if len(parts) < 2 {
				continue
			}
			isNext := false
			for _, p := range parts[1:] {
				if strings.ReplaceAll(strings.TrimSpace(p), " ", "") == `rel="next"` {
					isNext = true
				}
			}
			if !isNext {
				continue
			}
			target := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(parts[0]), "<"), ">")
			u, err := url.Parse(target)
			if err != nil {
				return "", false, fmt.Errorf("unreadable next link %q", target)
			}
			after := u.Query().Get("after")
			if after == "" {
				return "", false, fmt.Errorf("next link %q has no after cursor", target)
			}
			return after, true, nil
		}
	}
	return "", false, nil
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// oneLine drops control characters and folds whitespace, so text from Okta cannot forge log lines or break a list.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func decodeJSON(raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decoding the answer: %w", err)
	}
	return nil
}
