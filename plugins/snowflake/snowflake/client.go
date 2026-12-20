package snowflake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Every call the plugin makes goes through Snowflake's SQL API v2 (POST /api/v2/statements, then GET on the statement for polling and further partitions), so the same code runs against Snowflake, fakesnow and an HTTP fake. Statements are fixed templates that start with a /* marmot:<name> */ marker, which identifies them in Snowflake's query history and lets a fake match them.

const (
	statementsPath = "/api/v2/statements"
	userAgent      = "marmot-plugin-snowflake"
	// maxAttempts bounds the tries of one request that Snowflake answers 429, 503 or 504, or that fails on the network.
	maxAttempts = 6
	// maxResponseBytes caps one response body, so a misbehaving endpoint cannot exhaust memory.
	maxResponseBytes = 256 << 20
)

// authenticator returns the bearer token to send and the value of X-Snowflake-Authorization-Token-Type that names its kind.
type authenticator interface {
	token(now time.Time) (value, kind string, err error)
}

// client runs statements over the SQL API.
type client struct {
	base      *url.URL
	http      *http.Client
	auth      authenticator
	warehouse string
	role      string
	// timeout is the statement timeout in seconds that Snowflake enforces.
	timeout int
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
}

// binding is one positional bind variable of a statement.
type binding struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

func text(v string) binding { return binding{Type: "TEXT", Value: v} }

// statement is one SQL statement and the context it runs in.
type statement struct {
	SQL      string
	Database string
	Schema   string
	Bindings []binding
	// QueryTag is set as the session's QUERY_TAG for a tool's change, so Snowflake's query history ties it to the task run that made it.
	QueryTag string
}

// column is one entry of a result's rowType.
type column struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Scale     int    `json:"scale"`
	Precision int    `json:"precision"`
	Nullable  bool   `json:"nullable"`
}

type apiResponse struct {
	Code               string `json:"code"`
	Message            string `json:"message"`
	SQLState           string `json:"sqlState"`
	StatementHandle    string `json:"statementHandle"`
	StatementStatusURL string `json:"statementStatusUrl"`
	ResultSetMetaData  *struct {
		NumRows       int64    `json:"numRows"`
		Format        string   `json:"format"`
		RowType       []column `json:"rowType"`
		PartitionInfo []struct {
			RowCount int64 `json:"rowCount"`
		} `json:"partitionInfo"`
	} `json:"resultSetMetaData"`
	Data [][]*string `json:"data"`
}

// APIError is a refusal from Snowflake: a statement that failed, a credential it did not accept or a request it would not serve.
type APIError struct {
	Status   int
	Code     string
	SQLState string
	Message  string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("Snowflake answered %d: %s (code %s)", e.Status, msg, e.Code)
	}
	return fmt.Sprintf("Snowflake answered %d: %s", e.Status, msg)
}

// result is a statement's columns and every row of every partition read.
type result struct {
	Columns []column
	Rows    [][]*string
}

// exec runs a statement and returns all of its rows.
func (c *client) exec(ctx context.Context, st statement) (*result, error) {
	res := &result{}
	err := c.run(ctx, st, func(cols []column, rows [][]*string) (bool, error) {
		res.Columns = cols
		res.Rows = append(res.Rows, rows...)
		return true, nil
	})
	return res, err
}

// run submits a statement, waits for it, and hands each partition of its result to each in order until each returns false, when the statement is cancelled.
func (c *client) run(ctx context.Context, st statement, each func(cols []column, rows [][]*string) (bool, error)) error {
	resp, err := c.submit(ctx, st)
	if err != nil {
		return err
	}
	if resp.ResultSetMetaData == nil {
		return fmt.Errorf("Snowflake returned no result metadata for statement %s", marker(st.SQL))
	}
	cols := resp.ResultSetMetaData.RowType
	more, err := each(cols, resp.Data)
	if err != nil || !more {
		c.cancel(ctx, resp.StatementHandle)
		return err
	}
	for i := 1; i < len(resp.ResultSetMetaData.PartitionInfo); i++ {
		path := statementsPath + "/" + url.PathEscape(resp.StatementHandle) + "?partition=" + strconv.Itoa(i)
		part, err := c.get(ctx, path)
		if err != nil {
			return fmt.Errorf("reading partition %d of statement %s: %w", i, marker(st.SQL), err)
		}
		more, err := each(cols, part.Data)
		if err != nil {
			return err
		}
		if !more {
			c.cancel(ctx, resp.StatementHandle)
			return nil
		}
	}
	return nil
}

type submitBody struct {
	Statement  string             `json:"statement"`
	Timeout    int                `json:"timeout,omitempty"`
	Database   string             `json:"database,omitempty"`
	Schema     string             `json:"schema,omitempty"`
	Warehouse  string             `json:"warehouse,omitempty"`
	Role       string             `json:"role,omitempty"`
	Bindings   map[string]binding `json:"bindings,omitempty"`
	Parameters map[string]string  `json:"parameters,omitempty"`
}

// submit posts a statement and waits for it to finish, polling while Snowflake runs it asynchronously.
func (c *client) submit(ctx context.Context, st statement) (*apiResponse, error) {
	body := submitBody{
		Statement: st.SQL,
		Timeout:   c.timeout,
		Database:  st.Database,
		Schema:    st.Schema,
		Warehouse: c.warehouse,
		Role:      c.role,
	}
	if len(st.Bindings) > 0 {
		body.Bindings = make(map[string]binding, len(st.Bindings))
		for i, b := range st.Bindings {
			body.Bindings[strconv.Itoa(i+1)] = b
		}
	}
	if st.QueryTag != "" {
		body.Parameters = map[string]string{"query_tag": st.QueryTag}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	// The request id makes a retried POST the same request to Snowflake, so a statement whose answer was lost is never run twice.
	requestID := newRequestID()
	status, raw, err := c.do(ctx, http.MethodPost, statementsPath+"?requestId="+requestID, payload)
	if err != nil {
		return nil, fmt.Errorf("running statement %s: %w", marker(st.SQL), err)
	}
	resp, err := decode(status, raw)
	if err != nil {
		return nil, fmt.Errorf("statement %s: %w", marker(st.SQL), err)
	}
	if status == http.StatusAccepted {
		if resp, err = c.poll(ctx, resp); err != nil {
			return nil, fmt.Errorf("statement %s: %w", marker(st.SQL), err)
		}
	}
	return resp, nil
}

// poll asks for a running statement's status until it finishes, waiting a little longer each time.
func (c *client) poll(ctx context.Context, resp *apiResponse) (*apiResponse, error) {
	path := resp.StatementStatusURL
	if path == "" || !strings.HasPrefix(path, "/") {
		path = statementsPath + "/" + url.PathEscape(resp.StatementHandle)
	}
	wait := 200 * time.Millisecond
	for {
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
		next, err := c.get(ctx, path)
		if err != nil {
			return nil, err
		}
		if next.ResultSetMetaData != nil || next.Data != nil {
			return next, nil
		}
		wait = min(wait*2, 2*time.Second)
	}
}

// get reads a statement's status or one partition of its result. It returns a response without result metadata while the statement is still running.
func (c *client) get(ctx context.Context, path string) (*apiResponse, error) {
	status, raw, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := decode(status, raw)
	if err != nil {
		return nil, err
	}
	if status == http.StatusAccepted {
		return &apiResponse{StatementHandle: resp.StatementHandle, StatementStatusURL: resp.StatementStatusURL}, nil
	}
	return resp, nil
}

// cancel asks Snowflake to stop a statement whose remaining rows are not wanted. It is best effort: the statement times out anyway.
func (c *client) cancel(ctx context.Context, handle string) {
	if handle == "" {
		return
	}
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	_, _, _ = c.do(ctx, http.MethodPost, statementsPath+"/"+url.PathEscape(handle)+"/cancel", []byte("{}"))
}

// decode reads a SQL API answer: 200 and 202 carry a statement, anything else is a refusal.
func decode(status int, raw []byte) (*apiResponse, error) {
	var resp apiResponse
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &resp); err != nil && (status == http.StatusOK || status == http.StatusAccepted) {
			return nil, fmt.Errorf("decoding Snowflake's answer: %w", err)
		}
	}
	if status == http.StatusOK || status == http.StatusAccepted {
		return &resp, nil
	}
	return nil, &APIError{Status: status, Code: resp.Code, SQLState: resp.SQLState, Message: resp.Message}
}

// do sends one request, retrying it while Snowflake answers 429, 503 or 504 or the network fails, and returns the final status and body.
func (c *client) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var lastErr error
	for attempt := 1; ; attempt++ {
		target := c.base.String() + path
		if attempt > 1 && method == http.MethodPost && strings.HasPrefix(path, statementsPath+"?") {
			target += "&retry=true"
		}
		status, raw, header, err := c.once(ctx, method, target, body)
		if err == nil && status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable && status != http.StatusGatewayTimeout {
			return status, raw, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0, nil, ctx.Err()
			}
			lastErr = err
		} else {
			lastErr = &APIError{Status: status, Message: http.StatusText(status)}
		}
		if attempt >= maxAttempts {
			return 0, nil, lastErr
		}
		if err := c.sleep(ctx, backoff(attempt, header)); err != nil {
			return 0, nil, err
		}
	}
}

func (c *client) once(ctx context.Context, method, target string, body []byte) (int, []byte, http.Header, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	token, kind, err := c.auth.token(c.now())
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Snowflake-Authorization-Token-Type", kind)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, raw, resp.Header, nil
}

// backoff is how long to wait before another attempt: the Retry-After Snowflake sent, capped at 30 seconds, or a doubling delay from half a second.
func backoff(attempt int, header http.Header) time.Duration {
	if header != nil {
		if s, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After"))); err == nil && s >= 0 {
			return min(time.Duration(s)*time.Second, 30*time.Second)
		}
	}
	return min(time.Duration(math.Pow(2, float64(attempt-1)))*500*time.Millisecond, 8*time.Second)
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

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// marker returns the /* marmot:<name> */ marker a statement starts with, to name it in errors without echoing its text.
func marker(sql string) string {
	s := strings.TrimSpace(sql)
	if strings.HasPrefix(s, "/* marmot:") {
		if end := strings.Index(s, "*/"); end > 0 {
			name, _, _ := strings.Cut(strings.TrimSpace(s[len("/* marmot:"):end]), " ")
			return name
		}
	}
	return "query"
}
