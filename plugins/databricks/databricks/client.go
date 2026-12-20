package databricks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// tokenPath is a workspace's OAuth token endpoint, for both machine-to-machine sign-in and swapping Marmot's identity token.
const tokenPath = "/oidc/v1/token" //nolint:gosec // G101: a URL path, not a credential

// maxResponseBytes caps one response body, so a misbehaving server cannot exhaust the plugin's memory.
const maxResponseBytes = 64 << 20

// maxAttempts bounds the tries of one request the workspace asks the plugin to retry.
const maxAttempts = 4

// maxRetryWait caps how long the plugin waits before a retry, whatever Retry-After says.
const maxRetryWait = 30 * time.Second

// apiError is the body Databricks returns with a 4xx or 5xx status.
type apiError struct {
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

// httpError is a non-2xx response, kept typed so callers can tell a missing object from a broken workspace.
type httpError struct {
	Status    int
	ErrorCode string
	Message   string
}

func (e *httpError) Error() string {
	if e.ErrorCode != "" {
		return fmt.Sprintf("Databricks API error (status %d, %s): %s", e.Status, e.ErrorCode, e.Message)
	}
	return fmt.Sprintf("Databricks API error (status %d): %s", e.Status, e.Message)
}

// errConnectionNotExchanged is returned for a connected pipeline whose connection Marmot did not trade for a token.
var errConnectionNotExchanged = errors.New("this pipeline is connected to Databricks, which this Marmot cannot use; set a personal access token or a service principal instead")

// client talks to one workspace.
type client struct {
	host       string
	httpClient *http.Client
	// bearer returns the token for each request: a personal access token, or one an OAuth token source renews.
	bearer    func() (string, error)
	pageSize  int
	userAgent string
	sleep     func(ctx context.Context, d time.Duration) error
}

// newClient signs in the way the config says. origin, when set, is the task run a tool or trigger acts for, and goes into the User-Agent of every request so the workspace's audit log ties each call to it.
func (s *Source) newClient(ctx context.Context, config *Config, rawConfig pluginsdk.RawConfig, origin string) (*client, error) {
	httpClient := pluginsdk.HTTPClient(ctx)
	if s.httpClient != nil {
		copied := *s.httpClient
		httpClient = &copied
	}
	httpClient.Timeout = 60 * time.Second

	c := &client{
		host:       config.Host,
		httpClient: httpClient,
		pageSize:   config.PageSize,
		userAgent:  "marmot-plugin-databricks",
		sleep:      s.sleeper(),
	}
	if origin != "" {
		// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
		c.userAgent = fmt.Sprintf("marmot-plugin-databricks (origin %s)", origin)
	}

	switch {
	case config.Connection != "" && config.Token == "":
		return nil, errConnectionNotExchanged
	case config.Token != "":
		token := config.Token
		c.bearer = func() (string, error) { return token, nil }
	case pluginsdk.Federated(rawConfig):
		bearer, err := config.identityBearer(ctx, pluginsdk.Audience(rawConfig), httpClient)
		if err != nil {
			return nil, err
		}
		c.bearer = bearer
	default:
		cc := clientcredentials.Config{
			ClientID:     config.ClientID,
			ClientSecret: config.ClientSecret,
			TokenURL:     config.Host + tokenPath,
			Scopes:       []string{"all-apis"},
			AuthStyle:    oauth2.AuthStyleInHeader,
		}
		tokens := oauth2.ReuseTokenSource(nil, cc.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, httpClient)))
		c.bearer = func() (string, error) {
			token, err := tokens.Token()
			if err != nil {
				return "", fmt.Errorf("signing in as the service principal: %w", err)
			}
			return token.AccessToken, nil
		}
	}
	return c, nil
}

// get sends a GET with query parameters and decodes the JSON answer into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

// post sends a POST with a JSON body and decodes the JSON answer into out.
func (c *client) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, nil, body, out)
}

// do performs one request. A 429, or a 503 on a read, is retried after the wait the workspace asks for, up to maxAttempts; a write is never retried on a 5xx, since it may have taken effect.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	reqURL := c.host + path
	if len(query) > 0 {
		reqURL += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}

	for attempt := 1; ; attempt++ {
		status, header, respBody, err := c.send(ctx, method, reqURL, payload)
		if err != nil {
			return err
		}
		retryable := status == http.StatusTooManyRequests || (status == http.StatusServiceUnavailable && method == http.MethodGet)
		if retryable && attempt < maxAttempts {
			if err := c.sleep(ctx, retryAfter(header, attempt)); err != nil {
				return err
			}
			continue
		}
		if status >= 400 {
			he := &httpError{Status: status, Message: strings.TrimSpace(string(respBody))}
			var apiErr apiError
			if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Message != "" {
				he.ErrorCode, he.Message = apiErr.ErrorCode, apiErr.Message
			}
			if len(he.Message) > 512 {
				he.Message = he.Message[:512]
			}
			return he
		}
		if out == nil || len(bytes.TrimSpace(respBody)) == 0 {
			return nil
		}
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("parsing response from %s: %w", path, err)
		}
		return nil
	}
}

func (c *client) send(ctx context.Context, method, reqURL string, payload []byte) (int, http.Header, []byte, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, reader)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token, err := c.bearer()
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("calling %s: %w", req.URL.Path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("reading response from %s: %w", req.URL.Path, err)
	}
	if len(respBody) > maxResponseBytes {
		return 0, nil, nil, fmt.Errorf("response from %s is larger than %d bytes", req.URL.Path, maxResponseBytes)
	}
	return resp.StatusCode, resp.Header, respBody, nil
}

// retryAfter reads the Retry-After header in seconds, falling back to an exponential wait, and caps it.
func retryAfter(header http.Header, attempt int) time.Duration {
	wait := time.Duration(1<<(attempt-1)) * time.Second
	if s, err := strconv.Atoi(header.Get("Retry-After")); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	return min(wait, maxRetryWait)
}

// maxPages bounds how many pages one listing follows, so a server that keeps handing out tokens cannot stop discovery finishing.
const maxPages = 1000

// errTooManyPages fails a listing that never ends rather than return part of it as if it were whole.
var errTooManyPages = errors.New("the listing did not end within the page limit")

// pager describes one paged listing: where its items are and how it names its page size and token.
type pager struct {
	path     string
	itemsKey string
	sizeKey  string
	// tokenKey is the request parameter carrying the token; the answer always names it next_page_token.
	tokenKey string
	query    url.Values
	// stopOnHasMore stops when has_more is false, for the Jobs API, which may send a token with it.
	stopOnHasMore bool
	// maxSize caps the page size for an endpoint that takes fewer than page_size items a page.
	maxSize int
}

// list follows a paged listing to its end. A page whose token repeats the one just sent, or is empty, ends it.
func list[T any](ctx context.Context, c *client, p pager) ([]T, error) {
	var all []T
	token := ""
	for pages := 0; pages < maxPages; pages++ {
		q := url.Values{}
		for k, v := range p.query {
			q[k] = v
		}
		if p.sizeKey != "" {
			size := c.pageSize
			if p.maxSize > 0 && size > p.maxSize {
				size = p.maxSize
			}
			q.Set(p.sizeKey, strconv.Itoa(size))
		}
		if token != "" {
			q.Set(p.tokenKey, token)
		}

		var page map[string]json.RawMessage
		if err := c.get(ctx, p.path, q, &page); err != nil {
			return nil, err
		}
		if raw, ok := page[p.itemsKey]; ok && len(raw) > 0 && string(raw) != "null" {
			var items []T
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, fmt.Errorf("parsing %s from %s: %w", p.itemsKey, p.path, err)
			}
			all = append(all, items...)
		}

		next := ""
		if raw, ok := page["next_page_token"]; ok {
			_ = json.Unmarshal(raw, &next)
		}
		if p.stopOnHasMore {
			var hasMore bool
			if raw, ok := page["has_more"]; ok {
				_ = json.Unmarshal(raw, &hasMore)
			}
			if !hasMore {
				return all, nil
			}
		}
		if next == "" || next == token {
			return all, nil
		}
		token = next
	}
	return nil, fmt.Errorf("%s: %w", p.path, errTooManyPages)
}
