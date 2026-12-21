package mixpanel

import (
	"bytes"
	"context"
	"encoding/json"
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
	// maxResponseBytes bounds one response: a project's whole Lexicon comes in a single answer.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	requestTimeout   = 120 * time.Second
	maxRetries       = 4
	// defaultWait is the wait after a 429 without Retry-After. The Lexicon Schemas API allows five requests a minute.
	defaultWait = 15 * time.Second
	// maxBackoff bounds one wait; a longer one is reported, not slept through.
	maxBackoff = 120 * time.Second
)

// regionHosts maps each data residency to the host serving its app and query APIs, as Mixpanel's API reference gives them.
var regionHosts = map[string]string{
	"us": "https://mixpanel.com",
	"eu": "https://eu.mixpanel.com",
	"in": "https://in.mixpanel.com",
}

// apiError is a failed call. Its message is Mixpanel's own, never the request, so the secret cannot end up in it.
type apiError struct {
	Path    string
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Mixpanel %s: %d %s", e.Path, e.Status, e.Message)
}

// client is a small typed client for the parts of Mixpanel's app and query APIs the plugin reads. Mixpanel publishes no Go SDK for them.
type client struct {
	base     *url.URL
	username string
	secret   string
	http     *http.Client
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, username, secret string) (*client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return nil, fmt.Errorf("parsing the Mixpanel address: %w", err)
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: u, username: username, secret: secret, http: h, sleep: sleepCtx}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// schemaEntry is one Lexicon schema. Only the fields the plugin keeps are decoded: contacts (email addresses) and property examples (sample values) are never read.
type schemaEntry struct {
	EntityType string     `json:"entityType"`
	Name       string     `json:"name"`
	Schema     schemaJSON `json:"schemaJson"`
}

type schemaJSON struct {
	Description string                     `json:"description"`
	Required    []string                   `json:"required"`
	Properties  map[string]propertySchema  `json:"properties"`
	RawMetadata map[string]json.RawMessage `json:"metadata"`
}

type entityMeta struct {
	DisplayName  string   `json:"displayName"`
	Tags         []string `json:"tags"`
	Hidden       bool     `json:"hidden"`
	Dropped      bool     `json:"dropped"`
	TeamContacts []string `json:"teamContacts"`
}

type propertySchema struct {
	Type        json.RawMessage            `json:"type"`
	Description string                     `json:"description"`
	Enum        []json.RawMessage          `json:"enum"`
	RawMetadata map[string]json.RawMessage `json:"metadata"`
}

type propertyMeta struct {
	DisplayName string `json:"displayName"`
	Hidden      bool   `json:"hidden"`
	Dropped     bool   `json:"dropped"`
}

// mixpanelMeta decodes the com.mixpanel part of a metadata object into out, ignoring anything else there.
func mixpanelMeta(raw map[string]json.RawMessage, out any) error {
	m, ok := raw["com.mixpanel"]
	if !ok || len(bytes.TrimSpace(m)) == 0 || string(bytes.TrimSpace(m)) == "null" {
		return nil
	}
	return json.Unmarshal(m, out)
}

type funnel struct {
	ID   int64  `json:"funnel_id"`
	Name string `json:"name"`
}

// cohort is a saved cohort. Its count is not decoded: it changes with every new profile.
type cohort struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Created     string `json:"created"`
	IsVisible   int    `json:"is_visible"`
}

// listSchemas reads every Lexicon schema in the project.
func (c *client) listSchemas(ctx context.Context, projectID string) ([]schemaEntry, error) {
	var out struct {
		Status  string        `json:"status"`
		Results []schemaEntry `json:"results"`
	}
	path := "/api/app/projects/" + url.PathEscape(projectID) + "/schemas"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if out.Status != "" && out.Status != "ok" {
		return nil, fmt.Errorf("mixpanel %s answered status %q", path, out.Status)
	}
	return out.Results, nil
}

// listFunnels reads the project's saved funnels: their IDs and names, never their results.
func (c *client) listFunnels(ctx context.Context, projectID, workspaceID string) ([]funnel, error) {
	var out []funnel
	if err := c.do(ctx, http.MethodGet, "/api/query/funnels/list", queryScope(projectID, workspaceID), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// listCohorts reads the project's saved cohorts, never their members.
func (c *client) listCohorts(ctx context.Context, projectID, workspaceID string) ([]cohort, error) {
	var out []cohort
	if err := c.do(ctx, http.MethodPost, "/api/query/cohorts/list", queryScope(projectID, workspaceID), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func queryScope(projectID, workspaceID string) url.Values {
	q := url.Values{"project_id": {projectID}}
	if workspaceID != "" {
		q.Set("workspace_id", workspaceID)
	}
	return q
}

// do sends one read and decodes its answer into out, waiting out a rate limit or a brief outage. Every call the plugin makes is a read, the cohort list included, so each may be retried.
func (c *client) do(ctx context.Context, method, path string, query url.Values, out any) error {
	u := *c.base
	u.Path = c.base.Path + path
	u.RawQuery = query.Encode()
	for attempt := 0; ; attempt++ {
		status, body, wait, err := c.send(ctx, method, &u, path)
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("decoding a Mixpanel response from %s: %w", path, err)
			}
			return nil
		}
		apiErr := errorFor(path, status, body)
		if wait <= 0 || attempt == maxRetries {
			return apiErr
		}
		log.Warn().Dur("wait", wait).Str("path", path).Int("status", status).Msg("Mixpanel asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) send(ctx context.Context, method string, u *url.URL, path string) (int, []byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building a Mixpanel request: %w", err)
	}
	req.SetBasicAuth(c.username, c.secret)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-mixpanel")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling Mixpanel: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading a Mixpanel response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, 0, fmt.Errorf("reading Mixpanel %s: the response is over %d MiB", path, maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, retryWait(resp), nil
}

// retryWait is how long to wait before retrying, or zero when the answer should not be retried.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := defaultWait
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// errorFor turns a non-2xx answer into an apiError carrying Mixpanel's message, which comes as {"error": ..., "status": "error"}.
func errorFor(path string, status int, raw []byte) error {
	e := &apiError{Path: path, Status: status, Message: http.StatusText(status)}
	var env struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil {
		if msg := strings.Join(strings.Fields(env.Error), " "); msg != "" {
			if len(msg) > maxErrorMessage {
				msg = msg[:maxErrorMessage] + "…"
			}
			e.Message = msg
		}
	}
	return e
}
