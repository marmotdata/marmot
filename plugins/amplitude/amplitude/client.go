package amplitude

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
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-amplitude"
	// maxPages stops a listing that never ends, such as a server that repeats its cursor.
	maxPages = 1000
	// chartPageSize is the most charts the Developer API returns per page.
	chartPageSize = 200
)

// Region hosts. The analytics host serves the Taxonomy and Behavioral Cohorts APIs with the project's API key and secret key; the Developer API serves saved charts with a personal access token.
var regionHosts = map[string]struct{ analytics, developer string }{
	"us": {"https://amplitude.com", "https://developer-api.amplitude.com"},
	"eu": {"https://analytics.eu.amplitude.com", "https://developer-api.eu.amplitude.com"},
}

// apiError is a failed Amplitude call. Its message is Amplitude's own, never the request, so a key cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Amplitude: %d %s", e.Status, e.Message)
}

type client struct {
	analytics *url.URL
	developer *url.URL
	apiKey    string
	secretKey string
	token     string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, analytics, developer *url.URL, apiKey, secretKey, token string) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the credentials to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		analytics: analytics,
		developer: developer,
		apiKey:    apiKey,
		secretKey: secretKey,
		token:     token,
		http:      httpClient,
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

// request is one GET to Amplitude. Every call the plugin makes reads, so every one is retried.
type request struct {
	developer bool
	path      string
	query     url.Values
	// form is sent as an application/x-www-form-urlencoded body, which the Taxonomy API reads event_type from on a GET.
	form url.Values
}

func (c *client) get(ctx context.Context, r request, out any) error {
	base := c.analytics
	if r.developer {
		base = c.developer
	}
	u := *base
	u.Path = strings.TrimRight(base.Path, "/") + r.path
	u.RawPath = ""
	u.RawQuery = r.query.Encode()
	var body []byte
	if r.form != nil {
		body = []byte(r.form.Encode())
	}

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		if body == nil {
			req.Body, req.ContentLength = http.NoBody, 0
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if r.developer {
			req.Header.Set("Authorization", "Bearer "+c.token)
		} else {
			req.SetBasicAuth(c.apiKey, c.secretKey)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Amplitude: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Amplitude response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Amplitude response is larger than %d bytes", maxResponseBytes)
		}

		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < maxRetries {
			wait := backoff(attempt)
			if secs, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && secs >= 0 {
				wait = time.Duration(secs) * time.Second
			}
			if wait > maxBackoff {
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Amplitude asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &apiError{Status: resp.StatusCode, Message: clean(errorMessage(raw, resp.StatusCode))}
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding Amplitude %s: %w", r.path, err)
		}
		return nil
	}
}

// errorMessage reads the Taxonomy API's errors list or the Developer API's problem details, falling back to the status text.
func errorMessage(raw []byte, status int) string {
	var body struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Error  any    `json:"error"`
		Detail string `json:"detail"`
		Title  string `json:"title"`
	}
	if json.Unmarshal(raw, &body) == nil {
		switch {
		case len(body.Errors) > 0 && body.Errors[0].Message != "":
			return body.Errors[0].Message
		case body.Detail != "":
			return body.Detail
		case body.Title != "":
			return body.Title
		}
		if s, ok := body.Error.(string); ok && s != "" {
			return s
		}
	}
	return http.StatusText(status)
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from Amplitude and strips control characters, so it can go into an error and a log line.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if len(s) > maxErrorMessage {
		s = s[:maxErrorMessage] + "..."
	}
	return s
}

// taxonomyEnvelope is how every Taxonomy API response is wrapped.
type taxonomyEnvelope[T any] struct {
	Success bool `json:"success"`
	Data    T    `json:"data"`
	Errors  []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func taxonomy[T any](ctx context.Context, c *client, r request) (T, error) {
	var env taxonomyEnvelope[T]
	if err := c.get(ctx, r, &env); err != nil {
		return env.Data, err
	}
	if !env.Success {
		msg := "the request did not succeed"
		if len(env.Errors) > 0 && env.Errors[0].Message != "" {
			msg = env.Errors[0].Message
		}
		return env.Data, &apiError{Status: http.StatusOK, Message: clean(msg)}
	}
	return env.Data, nil
}

type eventType struct {
	EventType string `json:"event_type"`
	Category  *struct {
		Name string `json:"name"`
	} `json:"category"`
	Description           *string  `json:"description"`
	DisplayName           *string  `json:"display_name"`
	IsActive              bool     `json:"is_active"`
	IsHiddenFromDropdowns bool     `json:"is_hidden_from_dropdowns"`
	Tags                  []string `json:"tags"`
	Owner                 *string  `json:"owner"`
}

// property is an event property or a user property as the Taxonomy API describes it. Only definitions are read, never values.
type property struct {
	EventProperty   string     `json:"event_property"`
	UserProperty    string     `json:"user_property"`
	Description     *string    `json:"description"`
	Type            *string    `json:"type"`
	Regex           *string    `json:"regex"`
	EnumValues      enumValues `json:"enum_values"`
	IsArrayType     bool       `json:"is_array_type"`
	IsRequired      bool       `json:"is_required"`
	IsHidden        bool       `json:"is_hidden"`
	Classifications []string   `json:"classifications"`
	Deleted         bool       `json:"deleted"`
}

func (p property) name() string {
	if p.EventProperty != "" {
		return p.EventProperty
	}
	return p.UserProperty
}

// enumValues accepts the allowed values as the comma-separated string the Taxonomy API documents, or as a list.
type enumValues []string

func (e *enumValues) UnmarshalJSON(b []byte) error {
	var s *string
	if err := json.Unmarshal(b, &s); err == nil {
		*e = nil
		if s != nil {
			for _, v := range strings.Split(*s, ",") {
				if v = strings.TrimSpace(v); v != "" {
					*e = append(*e, v)
				}
			}
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("enum_values is neither a string nor a list of strings")
	}
	*e = nil
	for _, v := range list {
		if v = strings.TrimSpace(v); v != "" {
			*e = append(*e, v)
		}
	}
	return nil
}

func (c *client) listEventTypes(ctx context.Context) ([]eventType, error) {
	return taxonomy[[]eventType](ctx, c, request{path: "/api/2/taxonomy/event"})
}

func (c *client) listEventProperties(ctx context.Context, event string) ([]property, error) {
	return taxonomy[[]property](ctx, c, request{path: "/api/2/taxonomy/event-property", form: url.Values{"event_type": {event}}})
}

func (c *client) listUserProperties(ctx context.Context) ([]property, error) {
	return taxonomy[[]property](ctx, c, request{path: "/api/2/taxonomy/user-property"})
}

// cohort is a cohort as the Behavioral Cohorts API lists it. Sync metadata is never asked for, and the definition is read only to summarise it.
type cohort struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description *string         `json:"description"`
	Archived    bool            `json:"archived"`
	Hidden      bool            `json:"hidden"`
	Published   bool            `json:"published"`
	Owners      []string        `json:"owners"`
	Size        *float64        `json:"size"`
	CreatedAt   *int64          `json:"createdAt"`
	Definition  json.RawMessage `json:"definition"`
}

func (c *client) listCohorts(ctx context.Context) ([]cohort, error) {
	var out struct {
		Cohorts []cohort `json:"cohorts"`
	}
	if err := c.get(ctx, request{path: "/api/3/cohorts"}, &out); err != nil {
		return nil, err
	}
	return out.Cohorts, nil
}

type chart struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description *string         `json:"description"`
	ChartType   string          `json:"chart_type"`
	CreatedAt   *string         `json:"created_at"`
	CreatedBy   *string         `json:"created_by"`
	URL         string          `json:"url"`
	Archived    bool            `json:"archived"`
	Definition  json.RawMessage `json:"definition"`
}

func (c *client) listCharts(ctx context.Context, projectID string) ([]chart, error) {
	var all []chart
	cursor := ""
	for page := 0; page < maxPages; page++ {
		q := url.Values{"limit": {strconv.Itoa(chartPageSize)}, "sort": {"name"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out struct {
			Data       []chart `json:"data"`
			Pagination struct {
				NextCursor *string `json:"next_cursor"`
			} `json:"pagination"`
		}
		if err := c.get(ctx, request{developer: true, path: "/v1/projects/" + url.PathEscape(projectID) + "/charts", query: q}, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Data...)
		if out.Pagination.NextCursor == nil || *out.Pagination.NextCursor == "" || *out.Pagination.NextCursor == cursor {
			return all, nil
		}
		cursor = *out.Pagination.NextCursor
	}
	return nil, fmt.Errorf("listing charts did not end after %d pages", maxPages)
}

func (c *client) getChart(ctx context.Context, projectID, chartID string) (chart, error) {
	var out struct {
		Data chart `json:"data"`
	}
	err := c.get(ctx, request{developer: true, path: "/v1/projects/" + url.PathEscape(projectID) + "/charts/" + url.PathEscape(chartID), query: url.Values{"include_definition": {"true"}}}, &out)
	return out.Data, err
}
