package kestra

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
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
	maxRetries       = 3
	userAgent        = "marmot-plugin-kestra"
)

// apiError is a failed Kestra call. Its message is Kestra's own problem detail, never the request, so the credentials cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Kestra: %d %s", e.Status, e.Message)
}

type client struct {
	baseURL  string
	tenant   string
	username string
	password string
	token    string
	http     *http.Client
	sleep    func(context.Context, time.Duration) error
	// writable is the tools.flows allow-list the write tools are held to.
	writable []string
	// major is the Kestra server's major version, read once from /api/v1/configs when a call depends on it.
	major int
}

func newClient(httpClient *http.Client, cfg *Config) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the credentials to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		baseURL:  strings.TrimRight(cfg.URL, "/"),
		tenant:   cfg.Tenant,
		username: cfg.Username,
		password: cfg.Password,
		token:    cfg.APIToken,
		http:     httpClient,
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

// tenantPath is a path under the tenant's API root, with each segment escaped so a namespace or ID can never reach another route.
func (c *client) tenantPath(segments ...string) string {
	var b strings.Builder
	b.WriteString("/api/v1/")
	b.WriteString(url.PathEscape(c.tenant))
	for _, s := range segments {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

// request is one call: a JSON body or a multipart form, never both.
type request struct {
	method string
	path   string
	query  url.Values
	json   any
	form   [][2]string
}

// do sends one request and decodes the JSON answer into out. Reads are retried on network errors, 429 and 5xx; a write is never retried, since it may have been applied.
func (c *client) do(ctx context.Context, r request, out any) error {
	var payload []byte
	contentType := ""
	switch {
	case r.json != nil:
		var err error
		if payload, err = json.Marshal(r.json); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		contentType = "application/json"
	case r.form != nil:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for _, kv := range r.form {
			if err := w.WriteField(kv[0], kv[1]); err != nil {
				return fmt.Errorf("encoding inputs: %w", err)
			}
		}
		if err := w.Close(); err != nil {
			return fmt.Errorf("encoding inputs: %w", err)
		}
		payload = buf.Bytes()
		contentType = w.FormDataContentType()
	}
	u := c.baseURL + r.path
	if len(r.query) > 0 {
		u += "?" + r.query.Encode()
	}
	read := r.method == http.MethodGet

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, r.method, u, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		} else if c.username != "" {
			req.SetBasicAuth(c.username, c.password)
		}
		// The kill action answers in text/json.
		req.Header.Set("Accept", "application/json, text/json")
		req.Header.Set("User-Agent", userAgent)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if read && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Kestra: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Kestra response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Kestra response is larger than %d bytes", maxResponseBytes)
		}

		if (resp.StatusCode == http.StatusTooManyRequests || (read && resp.StatusCode >= 500)) && attempt < maxRetries {
			if err := c.sleep(ctx, backoff(attempt)); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var problem struct {
				Detail  string `json:"detail"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(raw, &problem)
			msg := problem.Detail
			if msg == "" {
				msg = problem.Message
			}
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return &apiError{Status: resp.StatusCode, Message: clean(msg)}
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding Kestra %s %s: %w", r.method, r.path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from Kestra and strips control characters, so it can go into an error and a log line.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxErrorMessage {
		s = s[:maxErrorMessage] + "..."
	}
	return strings.TrimSpace(s)
}

// serverMajor reads the Kestra major version, which decides the paths of the execution actions: 2.0 moved them under /actions.
func (c *client) serverMajor(ctx context.Context) (int, error) {
	if c.major > 0 {
		return c.major, nil
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if err := c.do(ctx, request{method: http.MethodGet, path: "/api/v1/configs"}, &cfg); err != nil {
		return 0, fmt.Errorf("reading the Kestra version: %w", err)
	}
	major, err := strconv.Atoi(strings.SplitN(strings.TrimPrefix(cfg.Version, "v"), ".", 2)[0])
	if err != nil || major < 1 {
		return 0, fmt.Errorf("unrecognised Kestra version %q; the plugin supports Kestra 1.0 and later", cfg.Version)
	}
	c.major = major
	return major, nil
}

// label is a Kestra label, which the API gives as a list of key and value pairs.
type label struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// labels accepts both shapes Kestra has used for flow labels: a list of pairs and a map.
type labels []label

func (l *labels) UnmarshalJSON(data []byte) error {
	var list []label
	if err := json.Unmarshal(data, &list); err == nil {
		*l = list
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	out := make([]label, 0, len(m))
	for k, v := range m {
		out = append(out, label{Key: k, Value: fmt.Sprint(v)})
	}
	*l = out
	return nil
}

type flowInput struct {
	ID               string   `json:"id"`
	Type             string   `json:"type"`
	Description      string   `json:"description"`
	Required         *bool    `json:"required"`
	Defaults         any      `json:"defaults"`
	Values           []string `json:"values"`
	Options          []string `json:"options"`
	AllowCustomValue bool     `json:"allowCustomValue"`
	ItemType         string   `json:"itemType"`
	Min              *float64 `json:"min"`
	Max              *float64 `json:"max"`
	MinLength        *int     `json:"minLength"`
	MaxLength        *int     `json:"maxLength"`
}

// required reports whether Kestra needs a value: inputs are required unless they say otherwise.
func (i flowInput) required() bool {
	return i.Required == nil || *i.Required
}

// flow is a Kestra flow as the flows API returns it. Tasks, triggers and plugin defaults stay raw: the plugin only reads the properties it knows.
type flow struct {
	ID             string           `json:"id"`
	Namespace      string           `json:"namespace"`
	Revision       int              `json:"revision"`
	Description    string           `json:"description"`
	Disabled       bool             `json:"disabled"`
	Deleted        bool             `json:"deleted"`
	Updated        string           `json:"updated"`
	Labels         labels           `json:"labels"`
	Inputs         []flowInput      `json:"inputs"`
	Tasks          []map[string]any `json:"tasks"`
	Errors         []map[string]any `json:"errors"`
	Finally        []map[string]any `json:"finally"`
	AfterExecution []map[string]any `json:"afterExecution"`
	Triggers       []map[string]any `json:"triggers"`
	PluginDefaults []map[string]any `json:"pluginDefaults"`
}

type flowPage struct {
	Results []flow `json:"results"`
	Total   int    `json:"total"`
}

// listFlows reads every flow of the tenant, page by page. Kestra's namespace filter differs between versions, so namespaces are matched by the caller.
func (c *client) listFlows(ctx context.Context, pageSize int) ([]flow, error) {
	var all []flow
	for page := 1; ; page++ {
		q := url.Values{"page": {strconv.Itoa(page)}, "size": {strconv.Itoa(pageSize)}, "sort": {"namespace:asc", "id:asc"}}
		var p flowPage
		if err := c.do(ctx, request{method: http.MethodGet, path: c.tenantPath("flows", "search"), query: q}, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Results...)
		if len(p.Results) == 0 || len(all) >= p.Total {
			if len(all) < p.Total {
				return nil, fmt.Errorf("Kestra reported %d flows but returned %d", p.Total, len(all))
			}
			return all, nil
		}
	}
}

func (c *client) getFlow(ctx context.Context, namespace, id string) (*flow, error) {
	var f flow
	if err := c.do(ctx, request{method: http.MethodGet, path: c.tenantPath("flows", namespace, id)}, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// setFlowDisabled disables or enables one flow. Kestra records either as a new revision of the flow.
func (c *client) setFlowDisabled(ctx context.Context, namespace, id string, disabled bool) error {
	action := "enable"
	if disabled {
		action = "disable"
	}
	body := []map[string]string{{"namespace": namespace, "id": id}}
	var out struct {
		Count int `json:"count"`
	}
	if err := c.do(ctx, request{method: http.MethodPost, path: c.tenantPath("flows", action, "by-ids"), json: body}, &out); err != nil {
		return err
	}
	if out.Count != 1 {
		return fmt.Errorf("Kestra changed %d flows, want 1", out.Count)
	}
	return nil
}

type stateHistory struct {
	State string `json:"state"`
	Date  string `json:"date"`
}

type executionState struct {
	Current   string         `json:"current"`
	Histories []stateHistory `json:"histories"`
	Duration  string         `json:"duration"`
	StartDate string         `json:"startDate"`
	EndDate   string         `json:"endDate"`
}

type taskRun struct {
	ID       string         `json:"id"`
	TaskID   string         `json:"taskId"`
	Value    string         `json:"value"`
	State    executionState `json:"state"`
	Attempts []any          `json:"attempts"`
}

type execution struct {
	ID           string         `json:"id"`
	Namespace    string         `json:"namespace"`
	FlowID       string         `json:"flowId"`
	FlowRevision int            `json:"flowRevision"`
	State        executionState `json:"state"`
	Labels       labels         `json:"labels"`
	Inputs       map[string]any `json:"inputs"`
	TaskRunList  []taskRun      `json:"taskRunList"`
	OriginalID   string         `json:"originalId"`
	ParentID     string         `json:"parentId"`
}

func (c *client) getExecution(ctx context.Context, id string) (*execution, error) {
	var e execution
	if err := c.do(ctx, request{method: http.MethodGet, path: c.tenantPath("executions", id)}, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

type executionPage struct {
	Results []execution `json:"results"`
	Total   int         `json:"total"`
}

// executionFilter narrows an execution search. Empty fields are not filtered on.
type executionFilter struct {
	Namespace       string
	NamespacePrefix string
	FlowID          string
	States          []string
}

// searchExecutions returns the newest executions matching the filter, at most size of them.
func (c *client) searchExecutions(ctx context.Context, f executionFilter, size int) ([]execution, error) {
	q := url.Values{"page": {"1"}, "size": {strconv.Itoa(size)}, "sort": {"state.startDate:desc"}}
	if f.Namespace != "" {
		q.Set("filters[namespace][EQUALS]", f.Namespace)
	}
	if f.NamespacePrefix != "" {
		q.Set("filters[namespace][PREFIX]", f.NamespacePrefix)
	}
	if f.FlowID != "" {
		q.Set("filters[flowId][EQUALS]", f.FlowID)
	}
	if len(f.States) > 0 {
		q.Set("filters[state][IN]", strings.Join(f.States, ","))
	}
	var p executionPage
	if err := c.do(ctx, request{method: http.MethodGet, path: c.tenantPath("executions", "search"), query: q}, &p); err != nil {
		return nil, err
	}
	return p.Results, nil
}

type logEntry struct {
	TaskID        string `json:"taskId"`
	TaskRunID     string `json:"taskRunId"`
	AttemptNumber int    `json:"attemptNumber"`
	Timestamp     string `json:"timestamp"`
	Level         string `json:"level"`
	Message       string `json:"message"`
}

// executionLogs reads up to size log lines of an execution at minLevel or above, oldest first. Kestra 1 filters by a minLevel parameter and returns every line; Kestra 2 takes a filter and pages.
func (c *client) executionLogs(ctx context.Context, id, minLevel string, size int) ([]logEntry, error) {
	major, err := c.serverMajor(ctx)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if major >= 2 {
		q.Set("filters[level][GREATER_THAN_OR_EQUAL_TO]", minLevel)
		q.Set("page", "1")
		q.Set("size", strconv.Itoa(size))
		q.Set("sort", "timestamp:asc")
	} else {
		q.Set("minLevel", minLevel)
	}
	var out []logEntry
	if err := c.do(ctx, request{method: http.MethodGet, path: c.tenantPath("logs", id), query: q}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// executionAction is the path of an action on one execution: Kestra 2 moved them under /actions.
func (c *client) executionAction(ctx context.Context, id, action string) (string, error) {
	major, err := c.serverMajor(ctx)
	if err != nil {
		return "", err
	}
	if major >= 2 {
		return c.tenantPath("executions", id, "actions", action), nil
	}
	return c.tenantPath("executions", id, action), nil
}

func (c *client) killExecution(ctx context.Context, id string) error {
	path, err := c.executionAction(ctx, id, "kill")
	if err != nil {
		return err
	}
	return c.do(ctx, request{method: http.MethodDelete, path: path, query: url.Values{"isOnKillCascade": {"true"}}}, nil)
}

func (c *client) restartExecution(ctx context.Context, id string) (*execution, error) {
	path, err := c.executionAction(ctx, id, "restart")
	if err != nil {
		return nil, err
	}
	var e execution
	if err := c.do(ctx, request{method: http.MethodPost, path: path}, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// inputValidation is Kestra's own check of a set of inputs against a flow, which neither creates nor changes anything.
type inputValidation struct {
	Inputs []struct {
		Input   flowInput `json:"input"`
		Value   any       `json:"value"`
		Enabled bool      `json:"enabled"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"inputs"`
	Checks []struct {
		Message  string `json:"message"`
		Style    string `json:"style"`
		Behavior string `json:"behavior"`
	} `json:"checks"`
}

func (c *client) validateInputs(ctx context.Context, namespace, id string, form [][2]string) (*inputValidation, error) {
	var v inputValidation
	if form == nil {
		form = [][2]string{}
	}
	if err := c.do(ctx, request{method: http.MethodPost, path: c.tenantPath("executions", namespace, id, "validate"), form: form}, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// createExecution starts a flow without waiting for it, stamping the run and actor as labels.
func (c *client) createExecution(ctx context.Context, namespace, id string, revision int, form [][2]string, execLabels []string) (*execution, error) {
	q := url.Values{"wait": {"false"}, "revision": {strconv.Itoa(revision)}}
	for _, l := range execLabels {
		q.Add("labels", l)
	}
	if form == nil {
		form = [][2]string{}
	}
	var e execution
	if err := c.do(ctx, request{method: http.MethodPost, path: c.tenantPath("executions", namespace, id), query: q, form: form}, &e); err != nil {
		return nil, err
	}
	return &e, nil
}
