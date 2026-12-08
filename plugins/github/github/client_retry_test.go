package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadsWaitOutASecondaryRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusForbidden, "You have exceeded a secondary rate limit")
			return
		}
		writeJSON(w, 200, map[string]any{"login": "acme"})
	}))
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL, testToken, "test")
	require.NoError(t, err)

	var a account
	require.NoError(t, c.do(context.Background(), http.MethodGet, "/users/acme", nil, nil, &a))
	assert.Equal(t, "acme", a.Login)
	assert.EqualValues(t, 2, calls.Load())

	calls.Store(0)
	err = c.do(context.Background(), http.MethodPost, "/repos/acme/x/pulls", nil, map[string]any{}, nil)
	assert.Equal(t, http.StatusForbidden, statusOf(err), "a write is never retried")
	assert.EqualValues(t, 1, calls.Load())
}

func TestRateLimitWait(t *testing.T) {
	resp := func(status int, h map[string]string) *http.Response {
		r := &http.Response{StatusCode: status, Header: http.Header{}}
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	assert.Zero(t, rateLimitWait(resp(403, nil)), "a plain 403 is a permission error")
	assert.Zero(t, rateLimitWait(resp(403, map[string]string{"Retry-After": "3600"})), "too long to wait")
	assert.Positive(t, rateLimitWait(resp(429, nil)))
	assert.Positive(t, rateLimitWait(resp(403, map[string]string{"Retry-After": "2"})))
}

// TestGraphQLWaitsOutARateLimitAnsweredWith200 answers the first query as GitHub reports a GraphQL primary rate limit: HTTP 200 with a RATE_LIMITED error and x-ratelimit-remaining 0, and the query must be asked again once x-ratelimit-reset has passed (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api).
func TestGraphQLWaitsOutARateLimitAnsweredWith200(t *testing.T) {
	var calls atomic.Int32
	var reset atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			at := time.Now().Add(time.Second).Unix()
			reset.Store(at)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(at, 10))
			writeJSON(w, 200, map[string]any{"errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded"}}})
			return
		}
		assert.GreaterOrEqual(t, time.Now().Unix(), reset.Load(), "asked again before the reset")
		writeJSON(w, 200, map[string]any{"data": map[string]any{"viewer": map[string]any{"login": "acme"}}})
	}))
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL, testToken, "test")
	require.NoError(t, err)

	var out struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	require.NoError(t, c.graphql(context.Background(), "query{viewer{login}}", nil, &out))
	assert.Equal(t, "acme", out.Viewer.Login)
	assert.EqualValues(t, 2, calls.Load())
}

// TestGraphQLDoesNotRetryOtherErrors keeps any other GraphQL error a failure of the query, asked once.
func TestGraphQLDoesNotRetryOtherErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve to a node"}}})
	}))
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL, testToken, "test")
	require.NoError(t, err)

	var out map[string]any
	require.Error(t, c.graphql(context.Background(), "query{node(id:\"x\"){id}}", nil, &out))
	assert.EqualValues(t, 1, calls.Load())
}
