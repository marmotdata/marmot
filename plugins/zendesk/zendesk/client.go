package zendesk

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
	"github.com/rs/zerolog/log"
)

const (
	// pageSize is how many records one cursor-paginated page asks for, the most Zendesk allows.
	pageSize = 100
	// maxPages bounds one list, so a cursor that never ends cannot keep a run going for ever.
	maxPages         = 2000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable account.
	maxBackoff = 60 * time.Second
	// maxUsersPerLookup is the most IDs one users/show_many call takes.
	maxUsersPerLookup = 100
)

// apiError is a failed REST call. Its message is Zendesk's own, never the request, so a credential cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Zendesk: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// credentials is how the client signs in: an agent's email with an API token, or an OAuth access token.
type credentials struct {
	email      string
	apiToken   string
	oauthToken string
}

type client struct {
	creds     credentials
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, creds credentials, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the credential to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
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

func endpoint(base *url.URL, path string, q url.Values) *url.URL {
	u := *base
	u.Path = path
	u.RawQuery = ""
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	return &u
}

// page is the envelope of one list page: the records under their own key, cursor pagination's meta and, from an endpoint that only pages by offset, next_page.
type page struct {
	Meta *struct {
		HasMore     bool   `json:"has_more"`
		AfterCursor string `json:"after_cursor"`
	} `json:"meta"`
	NextPage *string `json:"next_page"`
}

// list reads every page of a list endpoint, passing each record under key to each. It asks for cursor pagination and follows meta.after_cursor while meta.has_more says there is more. An endpoint that answers with offset pagination is followed through next_page, which must stay on the same host and path.
func (c *client) list(ctx context.Context, base *url.URL, path, key string, q url.Values, each func(json.RawMessage) error) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("page[size]", strconv.Itoa(pageSize))
	next := endpoint(base, path, q)
	for n := 0; next != nil; n++ {
		if n == maxPages {
			return fmt.Errorf("listing %s: more than %d pages", path, maxPages)
		}
		var raw map[string]json.RawMessage
		if err := c.get(ctx, next, &raw); err != nil {
			return err
		}
		var records []json.RawMessage
		if v, ok := raw[key]; ok {
			if err := json.Unmarshal(v, &records); err != nil {
				return fmt.Errorf("decoding %s: %w", path, err)
			}
		}
		for _, r := range records {
			if err := each(r); err != nil {
				return err
			}
		}
		var p page
		if v, ok := raw["meta"]; ok {
			_ = json.Unmarshal(v, &p.Meta)
		}
		if v, ok := raw["next_page"]; ok {
			_ = json.Unmarshal(v, &p.NextPage)
		}
		next = nil
		switch {
		case p.Meta != nil:
			if p.Meta.HasMore {
				if p.Meta.AfterCursor == "" {
					return fmt.Errorf("listing %s: Zendesk said there is more but gave no cursor", path)
				}
				q.Set("page[after]", p.Meta.AfterCursor)
				next = endpoint(base, path, q)
			}
		case p.NextPage != nil && *p.NextPage != "":
			u, err := base.Parse(*p.NextPage)
			if err != nil || u.Scheme != base.Scheme || u.Host != base.Host || u.Path != path {
				return fmt.Errorf("listing %s: Zendesk's next page points elsewhere", path)
			}
			next = u
		}
	}
	return nil
}

// listAll decodes every record of a list into T.
func listAll[T any](ctx context.Context, c *client, base *url.URL, path, key string, q url.Values) ([]T, error) {
	var out []T
	err := c.list(ctx, base, path, key, q, func(raw json.RawMessage) error {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("decoding %s: %w", path, err)
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

// get reads one resource. Reads are retried after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, u *url.URL, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, http.MethodGet, u, nil, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", u.Path).Msg("Zendesk asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method string, u *url.URL, body, out any) error {
	_, err := c.send(ctx, method, u, body, out)
	return err
}

// userNames looks up the display names of users, a hundred at a time. Only the name is kept: never an email address, phone number or anything else Zendesk holds about a person.
func (c *client) userNames(ctx context.Context, base *url.URL, ids []int64) (map[int64]string, error) {
	names := map[int64]string{}
	for start := 0; start < len(ids); start += maxUsersPerLookup {
		batch := ids[start:min(start+maxUsersPerLookup, len(ids))]
		parts := make([]string, len(batch))
		for i, id := range batch {
			parts[i] = strconv.FormatInt(id, 10)
		}
		var out struct {
			Users []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"users"`
		}
		if err := c.get(ctx, endpoint(base, "/api/v2/users/show_many", url.Values{"ids": {strings.Join(parts, ",")}}), &out); err != nil {
			return nil, err
		}
		for _, u := range out.Users {
			if n := oneLine(u.Name); n != "" {
				names[u.ID] = n
			}
		}
	}
	return names, nil
}

func (c *client) authorize(req *http.Request) {
	if c.creds.oauthToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.creds.oauthToken)
		return
	}
	// An API token signs in as "<email>/token" with the token as the password.
	req.SetBasicAuth(c.creds.email+"/token", c.creds.apiToken)
}

func (c *client) send(ctx context.Context, method string, u *url.URL, body, out any) (time.Duration, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("encoding a Zendesk request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return 0, fmt.Errorf("building a Zendesk request: %w", err)
	}
	c.authorize(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Zendesk: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Zendesk response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Zendesk: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return retryWait(resp), &apiError{Status: resp.StatusCode, Message: errorMessage(resp.StatusCode, raw)}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Zendesk response: %w", err)
	}
	return 0, nil
}

// errorMessage reads Zendesk's error body, which is {"error": "...", "description": "..."} on most endpoints and {"error": {"title": "...", "message": "..."}} on some.
func errorMessage(status int, raw []byte) string {
	var env struct {
		Error       json.RawMessage `json:"error"`
		Description string          `json:"description"`
	}
	msg := ""
	if json.Unmarshal(raw, &env) == nil {
		var s string
		var o struct {
			Title   string `json:"title"`
			Message string `json:"message"`
		}
		switch {
		case json.Unmarshal(env.Error, &s) == nil && s != "":
			msg = strings.TrimSpace(s + " " + env.Description)
		case json.Unmarshal(env.Error, &o) == nil && (o.Title != "" || o.Message != ""):
			msg = strings.TrimSpace(o.Title + " " + o.Message)
		}
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return capText(oneLine(msg), maxErrorMessage)
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Zendesk sends Retry-After, in seconds, with a 429 from its rate limits.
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
