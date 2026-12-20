package dremio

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
)

// client calls the Dremio REST API. Dremio Software serves it under /api/v3 and Dremio Cloud under /v0/projects/<project>; everything else is the same.
type client struct {
	base    *url.URL
	project string
	http    *http.Client

	token              string
	username, password string

	mu      sync.Mutex
	session string

	sleep func(context.Context, time.Duration) error
}

const (
	maxAttempts  = 5
	maxBodyBytes = 64 << 20
	// resultsPage is the most rows Dremio returns from one job results request.
	resultsPage = 500
)

// APIError is a response Dremio refused.
type APIError struct {
	Method  string
	Path    string
	Status  int
	Message string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("Dremio answered %s %s with %d %s", e.Method, e.Path, e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// endpointMissing reports a 404 for a route this Dremio does not serve, such as an edition-only endpoint, rather than for a missing object. Dremio answers a missing route with JAX-RS's generic message and a missing object with one that names it.
func endpointMissing(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Message == "HTTP 404 Not Found"
}

func isNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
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

// cloud reports whether the client talks to Dremio Cloud.
func (c *client) cloud() bool { return c.project != "" }

// v3 is the path of a v3 API resource, such as "/catalog".
func (c *client) v3(path string) string {
	if c.cloud() {
		return "/v0/projects/" + c.project + path
	}
	return "/api/v3" + path
}

// authorization is the Authorization header: a personal access token as a bearer token, or a session token from signing in with a password.
func (c *client) authorization(ctx context.Context, renew bool) (string, error) {
	if c.token != "" {
		return "Bearer " + c.token, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == "" || renew {
		token, err := c.login(ctx)
		if err != nil {
			return "", err
		}
		c.session = token
	}
	return "_dremio" + c.session, nil
}

// login trades the username and password for a session token.
func (c *client) login(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]string{"userName": c.username, "password": c.password})
	var out struct {
		Token string `json:"token"`
	}
	if err := c.send(ctx, http.MethodPost, "/apiv2/login", body, "", &out); err != nil {
		return "", fmt.Errorf("signing in to Dremio as %s: %w", c.username, err)
	}
	if out.Token == "" {
		return "", errors.New("signing in to Dremio: the answer carried no token")
	}
	return out.Token, nil
}

// do calls the API with authentication, signing in again once when a session token has expired.
func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	auth, err := c.authorization(ctx, false)
	if err != nil {
		return err
	}
	err = c.send(ctx, method, path, body, auth, out)
	var apiErr *APIError
	if c.token == "" && errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
		if auth, err = c.authorization(ctx, true); err != nil {
			return err
		}
		return c.send(ctx, method, path, body, auth, out)
	}
	return err
}

func (c *client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// send makes one request, retrying throttling and unavailable answers with backoff. Only idempotent requests and refusals that ran nothing are retried: a 429 or 503 means Dremio did not take the request.
func (c *client) send(ctx context.Context, method, path string, body []byte, auth string, out any) error {
	u := *c.base
	if i := strings.IndexByte(path, '?'); i >= 0 {
		u.RawQuery = path[i+1:]
		path = path[:i]
	}
	u.RawPath = path
	p, err := url.PathUnescape(path)
	if err != nil {
		return err
	}
	u.Path = p
	backoff := 500 * time.Millisecond
	for attempt := 1; ; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("calling Dremio %s %s: %w", method, path, err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("reading Dremio's answer to %s %s: %w", method, path, err)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable ||
			(method == http.MethodGet && (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout))
		if retryable && attempt < maxAttempts {
			wait := backoff
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && s <= 60 {
				wait = time.Duration(s) * time.Second
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			backoff *= 2
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			apiErr := &APIError{Method: method, Path: path, Status: resp.StatusCode}
			var e struct {
				ErrorMessage string `json:"errorMessage"`
			}
			if json.Unmarshal(raw, &e) == nil {
				apiErr.Message = e.ErrorMessage
			}
			return apiErr
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(out); err != nil {
			return fmt.Errorf("decoding Dremio's answer to %s %s: %w", method, path, err)
		}
		return nil
	}
}

// pathSegments escapes each level of a dataset path for a by-path URL.
func pathSegments(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// job is the state of a SQL job.
type job struct {
	JobState           string `json:"jobState"`
	RowCount           int64  `json:"rowCount"`
	ErrorMessage       string `json:"errorMessage"`
	StartedAt          string `json:"startedAt"`
	EndedAt            string `json:"endedAt"`
	QueryType          string `json:"queryType"`
	QueueName          string `json:"queueName"`
	CancellationReason string `json:"cancellationReason"`
}

// finalJobStates are the states a job never leaves.
var finalJobStates = map[string]bool{"COMPLETED": true, "CANCELED": true, "FAILED": true}

type resultColumn struct {
	Name string    `json:"name"`
	Type fieldType `json:"type"`
}

type resultPage struct {
	RowCount int64            `json:"rowCount"`
	Schema   []resultColumn   `json:"schema"`
	Rows     []map[string]any `json:"rows"`
}

// JobError is a job that ended without completing.
type JobError struct {
	ID      string
	State   string
	Message string
}

func (e *JobError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Dremio job %s ended %s", e.ID, e.State)
	}
	return fmt.Sprintf("Dremio job %s ended %s: %s", e.ID, e.State, e.Message)
}

// submit starts a SQL job.
func (c *client) submit(ctx context.Context, sql string, sqlContext []string) (string, error) {
	in := map[string]any{"sql": sql}
	if len(sqlContext) > 0 {
		in["context"] = sqlContext
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, c.v3("/sql"), in, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("Dremio accepted the statement but returned no job ID")
	}
	return out.ID, nil
}

func (c *client) jobStatus(ctx context.Context, id string) (*job, error) {
	var j job
	if err := c.get(ctx, c.v3("/job/"+url.PathEscape(id)), &j); err != nil {
		return nil, err
	}
	return &j, nil
}

func (c *client) cancelJob(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, c.v3("/job/"+url.PathEscape(id)+"/cancel"), nil, nil)
}

// wait polls a job until it ends or the timeout passes, cancelling it on a timeout or when ctx ends, so an abandoned query does not keep running in Dremio.
func (c *client) wait(ctx context.Context, id string, timeout time.Duration) (*job, error) {
	deadline := time.Now().Add(timeout)
	delay := 100 * time.Millisecond
	for {
		j, err := c.jobStatus(ctx, id)
		if err != nil {
			return nil, err
		}
		if finalJobStates[j.JobState] {
			if j.JobState != "COMPLETED" {
				msg := j.ErrorMessage
				if msg == "" {
					msg = j.CancellationReason
				}
				return j, &JobError{ID: id, State: j.JobState, Message: msg}
			}
			return j, nil
		}
		if time.Now().After(deadline) {
			_ = c.cancelJob(context.WithoutCancel(ctx), id)
			return nil, fmt.Errorf("Dremio job %s did not finish within %s and was cancelled", id, timeout)
		}
		if err := c.sleep(ctx, delay); err != nil {
			_ = c.cancelJob(context.WithoutCancel(ctx), id)
			return nil, err
		}
		if delay < 2*time.Second {
			delay *= 2
		}
	}
}

func (c *client) results(ctx context.Context, id string, offset, limit int64) (*resultPage, error) {
	var page resultPage
	path := fmt.Sprintf("%s?offset=%d&limit=%d", c.v3("/job/"+url.PathEscape(id)+"/results"), offset, limit)
	if err := c.get(ctx, path, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// rows runs a statement and returns at most max rows of its result.
func (c *client) rows(ctx context.Context, sql string, timeout time.Duration, max int64) (*resultPage, error) {
	id, err := c.submit(ctx, sql, nil)
	if err != nil {
		return nil, err
	}
	if _, err := c.wait(ctx, id, timeout); err != nil {
		return nil, err
	}
	all := &resultPage{}
	for offset := int64(0); offset < max; {
		limit := min(int64(resultsPage), max-offset)
		page, err := c.results(ctx, id, offset, limit)
		if err != nil {
			return nil, err
		}
		if offset == 0 {
			all.Schema, all.RowCount = page.Schema, page.RowCount
		}
		all.Rows = append(all.Rows, page.Rows...)
		offset += int64(len(page.Rows))
		if len(page.Rows) == 0 || offset >= page.RowCount {
			break
		}
	}
	return all, nil
}
