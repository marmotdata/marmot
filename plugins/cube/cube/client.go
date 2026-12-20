package cube

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxBody caps how much of one Cube reply is read: a large model's extended meta runs to a few megabytes.
const maxBody = 64 << 20

// tokenLifetime is how long a token the plugin signs stays valid. Each run, tool call and preview signs its own.
const tokenLifetime = 10 * time.Minute

// continueWaitPause is how long to wait before asking again when Cube answers "Continue wait" for a query still running.
var continueWaitPause = time.Second

// client calls one Cube deployment's REST API.
type client struct {
	http      *http.Client
	apiRoot   string
	token     string
	requestID string
}

func newClient(h *http.Client, config *Config, now time.Time) (*client, error) {
	token := strings.TrimSpace(config.APIToken)
	if secret := config.APISecret; secret != "" {
		var err error
		token, err = signToken(secret, config.SecurityContext, now)
		if err != nil {
			return nil, err
		}
	}
	return &client{http: h, apiRoot: config.apiRoot, token: token}, nil
}

// signToken signs an HS256 token with Cube's API secret, the way Cube's own clients do, carrying the configured security context as claims.
func signToken(secret string, securityContext map[string]string, now time.Time) (string, error) {
	claims := map[string]any{}
	for k, v := range securityContext {
		claims[k] = v
	}
	// The token's own timing always wins over a claim of the same name.
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(tokenLifetime).Unix()
	header, err := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	unsigned := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unsigned))
	return unsigned + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

// apiError is a reply Cube refused, with its status and the message it gave.
type apiError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Cube %s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("Cube %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
}

// errorReply is the body Cube sends with a refusal, and with "Continue wait" while a query runs.
type errorReply struct {
	Error any    `json:"error"`
	Type  string `json:"type"`
}

func (r errorReply) message() string {
	switch v := r.Error.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// do sends one request and decodes a 2xx reply into out. A reply of "Continue wait" is returned as errContinueWait.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiRoot+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.requestID != "" {
		// Cube logs the request ID with every query it runs for the request, so a tool's calls can be traced to the task run.
		req.Header.Set("X-Request-Id", c.requestID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Cube %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("Cube %s %s: reading the reply: %w", method, path, err)
	}
	if len(raw) > maxBody {
		return fmt.Errorf("Cube %s %s: the reply is larger than %d MB", method, path, maxBody>>20)
	}
	var e errorReply
	_ = json.Unmarshal(raw, &e)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &apiError{Method: method, Path: path, Status: resp.StatusCode, Message: firstLine(e.message())}
	}
	if e.message() == "Continue wait" {
		return errContinueWait
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("Cube %s %s: decoding the reply: %w", method, path, err)
	}
	return nil
}

var errContinueWait = errors.New("continue wait")

// doWaiting repeats a request while Cube answers "Continue wait", which it does for a query that runs longer than its long-poll window, until ctx ends.
func (c *client) doWaiting(ctx context.Context, method, path string, body, out any) error {
	for {
		err := c.do(ctx, method, path, body, out)
		if !errors.Is(err, errContinueWait) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Cube %s %s: still running when the call ran out of time: %w", method, path, ctx.Err())
		case <-time.After(continueWaitPause):
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}

// metaResponse is /v1/meta?extended=true: every cube and view the token's security context can see.
type metaResponse struct {
	Cubes []metaCube `json:"cubes"`
}

type metaCube struct {
	Name            string           `json:"name"`
	Type            string           `json:"type"`
	Title           string           `json:"title"`
	Description     string           `json:"description"`
	Public          *bool            `json:"public"`
	IsVisible       *bool            `json:"isVisible"`
	Meta            map[string]any   `json:"meta"`
	FileName        string           `json:"fileName"`
	Measures        []metaMember     `json:"measures"`
	Dimensions      []metaMember     `json:"dimensions"`
	Segments        []metaMember     `json:"segments"`
	Hierarchies     []metaHierarchy  `json:"hierarchies"`
	Joins           []metaJoin       `json:"joins"`
	PreAggregations []preAggregation `json:"preAggregations"`
}

// isPublic is the cube's public flag, which older Cube versions sent as isVisible.
func (c metaCube) isPublic() bool {
	if c.Public != nil {
		return *c.Public
	}
	return c.IsVisible == nil || *c.IsVisible
}

func (c metaCube) isView() bool { return c.Type == "view" }

type metaMember struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	ShortTitle  string `json:"shortTitle"`
	Description string `json:"description"`
	Type        string `json:"type"`
	AggType     string `json:"aggType"`
	Format      any    `json:"format"`
	PrimaryKey  bool   `json:"primaryKey"`
	Public      *bool  `json:"public"`
	IsVisible   *bool  `json:"isVisible"`
	AliasMember string `json:"aliasMember"`
}

func (m metaMember) isPublic() bool {
	if m.Public != nil {
		return *m.Public
	}
	return m.IsVisible == nil || *m.IsVisible
}

type metaHierarchy struct {
	Name   string   `json:"name"`
	Title  string   `json:"title"`
	Levels []string `json:"levels"`
}

type metaJoin struct {
	Name         string `json:"name"`
	Relationship string `json:"relationship"`
}

// preAggregation is one pre-aggregation as extended meta describes it. The references are strings such as "[count, total_amount]".
type preAggregation struct {
	Name                   string `json:"name"`
	Type                   string `json:"type"`
	Granularity            string `json:"granularity,omitempty"`
	External               *bool  `json:"external,omitempty"`
	ScheduledRefresh       *bool  `json:"scheduledRefresh,omitempty"`
	TimeDimensionReference string `json:"timeDimensionReference,omitempty"`
	DimensionReferences    string `json:"dimensionReferences,omitempty"`
	MeasureReferences      string `json:"measureReferences,omitempty"`
	SegmentReferences      string `json:"segmentReferences,omitempty"`
	RefreshKey             any    `json:"refreshKey,omitempty"`
	PartitionGranularity   string `json:"partitionGranularity,omitempty"`
}

func (c *client) meta(ctx context.Context) (*metaResponse, error) {
	var m metaResponse
	if err := c.do(ctx, http.MethodGet, "/meta?extended=true", nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// semanticQuery is Cube's JSON query, the shape /load, /sql and /dry-run take.
type semanticQuery struct {
	Measures       []string        `json:"measures,omitempty"`
	Dimensions     []string        `json:"dimensions,omitempty"`
	Segments       []string        `json:"segments,omitempty"`
	TimeDimensions []timeDimension `json:"timeDimensions,omitempty"`
	Filters        []queryFilter   `json:"filters,omitempty"`
	Order          [][2]string     `json:"order,omitempty"`
	Limit          int             `json:"limit,omitempty"`
}

type timeDimension struct {
	Dimension   string   `json:"dimension"`
	Granularity string   `json:"granularity,omitempty"`
	DateRange   []string `json:"dateRange,omitempty"`
}

type queryFilter struct {
	Member   string   `json:"member"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

// sqlResponse is /v1/sql: the SQL Cube would run for a query, without running it.
type sqlResponse struct {
	SQL struct {
		SQL             []json.RawMessage `json:"sql"`
		External        bool              `json:"external"`
		DataSource      string            `json:"dataSource"`
		PreAggregations []struct {
			PreAggregationID string            `json:"preAggregationId"`
			TableName        string            `json:"tableName"`
			SQL              []json.RawMessage `json:"sql"`
		} `json:"preAggregations"`
	} `json:"sql"`
}

// text is the SQL statement of a [statement, params] pair, or "".
func statementText(pair []json.RawMessage) string {
	if len(pair) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(pair[0], &s); err != nil {
		return ""
	}
	return s
}

func statementParams(pair []json.RawMessage) []any {
	if len(pair) < 2 {
		return nil
	}
	var p []any
	_ = json.Unmarshal(pair[1], &p)
	return p
}

func (c *client) generatedSQL(ctx context.Context, q semanticQuery) (*sqlResponse, error) {
	var r sqlResponse
	if err := c.do(ctx, http.MethodPost, "/sql", map[string]any{"query": q}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// loadResponse is /v1/load: the rows of a query, keyed by member name.
type loadResponse struct {
	Data       []map[string]any `json:"data"`
	DataSource string           `json:"dataSource"`
	DBType     string           `json:"dbType"`
	Annotation struct {
		Measures       map[string]annotation `json:"measures"`
		Dimensions     map[string]annotation `json:"dimensions"`
		TimeDimensions map[string]annotation `json:"timeDimensions"`
	} `json:"annotation"`
	UsedPreAggregations map[string]any `json:"usedPreAggregations"`
}

type annotation struct {
	Title      string `json:"title"`
	ShortTitle string `json:"shortTitle"`
	Type       string `json:"type"`
}

func (c *client) load(ctx context.Context, q semanticQuery) (*loadResponse, error) {
	var r loadResponse
	if err := c.doWaiting(ctx, http.MethodPost, "/load", map[string]any{"query": q}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// jobSelector picks the pre-aggregations a build job covers.
type jobSelector struct {
	PreAggregations []string         `json:"preAggregations"`
	Contexts        []map[string]any `json:"contexts"`
	Timezones       []string         `json:"timezones"`
}

// startBuild asks Cube to build pre-aggregations now and returns the job tokens it gives back.
func (c *client) startBuild(ctx context.Context, sel jobSelector) ([]string, error) {
	var tokens []string
	if err := c.do(ctx, http.MethodPost, "/pre-aggregations/jobs", map[string]any{"action": "post", "selector": sel}, &tokens); err != nil {
		return nil, err
	}
	return tokens, nil
}

type jobStatus struct {
	Table  string `json:"table"`
	Status string `json:"status"`
}

// buildStatus reads the state of build jobs by their tokens.
func (c *client) buildStatus(ctx context.Context, tokens []string) (map[string]jobStatus, error) {
	out := map[string]jobStatus{}
	if err := c.do(ctx, http.MethodPost, "/pre-aggregations/jobs", map[string]any{"action": "get", "resType": "object", "tokens": tokens}, &out); err != nil {
		return nil, err
	}
	return out, nil
}
