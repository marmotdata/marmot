package servicenow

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
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	tablePath = "/api/now/table/"
	tokenPath = "/oauth_token.do" //nolint:gosec // G101: the token endpoint's path, not a credential
	// pageSize is how many records one Table API page asks for.
	pageSize = 500
	// maxPages bounds one list, so a Link header that never ends cannot keep a run going for ever.
	maxPages         = 2000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable instance.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is ServiceNow's own, never the request, so a credential cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("ServiceNow: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// credentials is how the client signs in: a user's password, or an OAuth client's credentials traded for an access token.
type credentials struct {
	username     string
	password     string
	clientID     string
	clientSecret string
}

type client struct {
	base      *url.URL
	creds     credentials
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error

	mu    sync.Mutex
	token string
}

func newClient(ctx context.Context, base *url.URL, creds credentials, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the credential to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      base,
		creds:     creds,
		userAgent: userAgent,
		http:      h,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// row is one Table API record. With sysparm_exclude_reference_link every value is a string, a reference being its sys_id, and a dot-walked field such as support_group.name arrives under that dotted key.
type row map[string]any

// s returns a field as one line of text, or "".
func (r row) s(key string) string {
	switch v := r[key].(type) {
	case string:
		return oneLine(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

// raw returns a field's text as sent, line breaks included.
func (r row) raw(key string) string {
	v, _ := r[key].(string)
	return v
}

// tableQuery builds the parameters of a Table API read.
func tableQuery(query string, fields []string) url.Values {
	q := url.Values{
		"sysparm_exclude_reference_link": {"true"},
		"sysparm_fields":                 {strings.Join(fields, ",")},
	}
	if query != "" {
		q.Set("sysparm_query", query)
	}
	return q
}

// list reads every page of a table, following the Link header's rel="next" as the Table API documents. A next link that leaves the instance or the table fails the read rather than being followed.
func (c *client) list(ctx context.Context, table string, q url.Values, each func(row) error) error {
	q.Set("sysparm_limit", strconv.Itoa(pageSize))
	q.Set("sysparm_offset", "0")
	next := c.endpoint(tablePath+table, q)
	for page := 0; next != nil; page++ {
		if page == maxPages {
			return fmt.Errorf("listing %s: more than %d pages", table, maxPages)
		}
		var out struct {
			Result []row `json:"result"`
		}
		header, err := c.getURL(ctx, next, &out)
		if err != nil {
			return err
		}
		for _, r := range out.Result {
			if err := each(r); err != nil {
				return err
			}
		}
		next = nil
		if link := nextLink(header.Get("Link")); link != "" {
			u, err := c.base.Parse(link)
			if err != nil || u.Scheme != c.base.Scheme || u.Host != c.base.Host || u.Path != tablePath+table {
				return fmt.Errorf("listing %s: ServiceNow's next page link points outside the table", table)
			}
			next = u
		}
	}
	return nil
}

// first reads at most limit records of a table, without following further pages.
func (c *client) first(ctx context.Context, table string, q url.Values, limit int) ([]row, error) {
	q.Set("sysparm_limit", strconv.Itoa(limit))
	var out struct {
		Result []row `json:"result"`
	}
	if _, err := c.getURL(ctx, c.endpoint(tablePath+table, q), &out); err != nil {
		return nil, err
	}
	return out.Result, nil
}

// nextLink returns the rel="next" target of a Link header, or "".
func nextLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		segs := strings.Split(part, ";")
		if len(segs) < 2 {
			continue
		}
		target := strings.TrimSpace(segs[0])
		if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		for _, p := range segs[1:] {
			if strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(p), " ", ""), `rel="next"`) {
				return target[1 : len(target)-1]
			}
		}
	}
	return ""
}

func (c *client) endpoint(path string, q url.Values) *url.URL {
	u := *c.base
	u.Path = path
	u.RawQuery = q.Encode()
	return &u
}

// getURL reads one page. Reads are retried after a rate limit or a brief outage.
func (c *client) getURL(ctx context.Context, u *url.URL, out any) (http.Header, error) {
	for attempt := 0; ; attempt++ {
		header, wait, err := c.send(ctx, http.MethodGet, u, nil, out)
		if wait <= 0 || attempt == maxRetries {
			return header, err
		}
		log.Warn().Dur("wait", wait).Str("path", u.Path).Msg("ServiceNow asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// write sends one change to a table. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	_, _, err := c.send(ctx, method, c.endpoint(path, url.Values{"sysparm_exclude_reference_link": {"true"}}), body, out)
	return err
}

type errorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
	} `json:"error"`
}

func (c *client) authorize(ctx context.Context, req *http.Request) error {
	if c.creds.clientID == "" {
		req.SetBasicAuth(c.creds.username, c.creds.password)
		return nil
	}
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// accessToken trades the OAuth client's credentials for an access token with the client credentials grant, once per process: every plugin call is a fresh process and lasts well inside a token's lifetime.
func (c *client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.creds.clientID}, "client_secret": {c.creds.clientSecret}}
	u := *c.base
	u.Path = tokenPath
	u.RawQuery = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building a ServiceNow token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("signing in to ServiceNow: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading ServiceNow's token response: %w", err)
	}
	var out struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		msg := http.StatusText(resp.StatusCode)
		if out.Error != "" {
			msg = capText(stripControl(strings.TrimSpace(out.Error+" "+out.ErrorDescription)), maxErrorMessage)
		}
		return "", &apiError{Status: resp.StatusCode, Message: "signing in with the OAuth client: " + msg}
	}
	c.token = out.AccessToken
	return c.token, nil
}

func (c *client) send(ctx context.Context, method string, u *url.URL, body, out any) (http.Header, time.Duration, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("encoding a ServiceNow request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, 0, fmt.Errorf("building a ServiceNow request: %w", err)
	}
	if err := c.authorize(ctx, req); err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling ServiceNow: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a ServiceNow response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading ServiceNow: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		var env errorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
			msg := env.Error.Message
			if env.Error.Detail != "" {
				msg += ": " + env.Error.Detail
			}
			e.Message = capText(stripControl(msg), maxErrorMessage)
		}
		return nil, retryWait(resp), e
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return resp.Header, 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, 0, fmt.Errorf("decoding a ServiceNow response: %w", err)
	}
	return resp.Header, 0, nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. ServiceNow sends Retry-After, in seconds, with a 429 from its rate limit rules.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// stripControl drops control characters, so text from ServiceNow cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
