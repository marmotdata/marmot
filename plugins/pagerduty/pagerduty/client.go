package pagerduty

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
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	usBaseURL = "https://api.pagerduty.com"
	euBaseURL = "https://api.eu.pagerduty.com"
	// acceptHeader pins version 2 of the REST API.
	acceptHeader = "application/vnd.pagerduty+json;version=2"
	// pageSize is the most PagerDuty returns per page.
	pageSize = 100
	// maxOffset is the furthest PagerDuty's classic pagination reaches; a list longer than this cannot be read whole, so it fails the run rather than being cut short.
	maxOffset        = 10000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is PagerDuty's own, never the request, so the key cannot end up in it.
type apiError struct {
	Status  int
	Code    int
	Message string
}

func (e *apiError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("PagerDuty: %d (code %d) %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("PagerDuty: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

type client struct {
	base      string
	token     string
	userAgent string
	// bearer sends the token as an OAuth access token; otherwise it is a REST API key.
	bearer bool
	// from is the acting user's email, sent on every write as PagerDuty requires for account API keys.
	from  string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/"),
		token:     token,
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

// get reads one object. Reads are retried after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, http.MethodGet, path, query, nil, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("PagerDuty asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	if c.from == "" {
		return errors.New("no acting user: set the acting user's email in the tools settings")
	}
	_, err := c.send(ctx, method, path, nil, body, out)
	return err
}

// list reads every page of a classic offset-paginated list, calling each for every item under key. A list longer than PagerDuty's offset limit fails rather than being read in part.
func (c *client) list(ctx context.Context, path, key string, query url.Values, each func(json.RawMessage) error) error {
	offset := 0
	for {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(offset))
		var page map[string]json.RawMessage
		if err := c.get(ctx, path, q, &page); err != nil {
			return err
		}
		var items []json.RawMessage
		if raw, ok := page[key]; ok {
			if err := json.Unmarshal(raw, &items); err != nil {
				return fmt.Errorf("decoding %s: %w", key, err)
			}
		}
		for _, item := range items {
			if err := each(item); err != nil {
				return err
			}
		}
		var more bool
		if raw, ok := page["more"]; ok {
			_ = json.Unmarshal(raw, &more)
		}
		if !more {
			return nil
		}
		if len(items) == 0 {
			return fmt.Errorf("listing %s: PagerDuty said there was more but sent an empty page", key)
		}
		offset += len(items)
		if offset >= maxOffset {
			return fmt.Errorf("listing %s: more than %d, which PagerDuty's pagination cannot read whole", key, maxOffset)
		}
	}
}

type errorEnvelope struct {
	Error struct {
		Message string   `json:"message"`
		Code    int      `json:"code"`
		Errors  []string `json:"errors"`
	} `json:"error"`
}

func (c *client) send(ctx context.Context, method, path string, query url.Values, body, out any) (time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("encoding a PagerDuty request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, fmt.Errorf("building a PagerDuty request: %w", err)
	}
	if c.bearer {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		req.Header.Set("Authorization", "Token token="+c.token)
	}
	req.Header.Set("Accept", acceptHeader)
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && c.from != "" {
		req.Header.Set("From", c.from)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling PagerDuty: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a PagerDuty response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading PagerDuty: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		var env errorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
			e.Code = env.Error.Code
			msg := env.Error.Message
			if len(env.Error.Errors) > 0 {
				msg += ": " + strings.Join(env.Error.Errors, "; ")
			}
			e.Message = capText(stripControl(msg), maxErrorMessage)
		}
		return retryWait(resp), e
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a PagerDuty response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. PagerDuty sends ratelimit-reset, in seconds, with a 429.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	for _, h := range []string{"Ratelimit-Reset", "Retry-After"} {
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get(h))); err == nil && s >= 0 {
			wait = time.Duration(s) * time.Second
			break
		}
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

// stripControl drops control characters, so text from PagerDuty cannot forge log lines.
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
