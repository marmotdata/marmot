package airtable

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitIsRetriedAfterRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"errors":[{"error":"RATE_LIMIT_REACHED"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"bases":[]}`))
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	c.interval = 0
	_, err := listBases(context.Background(), c)
	require.NoError(t, err)
	assert.Equal(t, int32(2), calls.Load())
	assert.Equal(t, []time.Duration{2 * time.Second}, slept)
}

func TestRateLimitWithoutRetryAfterWaitsThirtySeconds(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}
	assert.Equal(t, 30*time.Second, retryWait(resp))
	resp.Header.Set("Retry-After", "600")
	assert.Zero(t, retryWait(resp), "a wait over a minute is reported, not slept through")
	assert.Zero(t, retryWait(&http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}}))
}

func TestWritesAreNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.interval = 0
	err := c.write(context.Background(), http.MethodPatch, "/v0/meta/bases/x/tables/y", map[string]string{"description": "d"}, nil)
	assert.Equal(t, http.StatusServiceUnavailable, statusOf(err))
	assert.Equal(t, int32(1), calls.Load())
}

func TestRequestsArePaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bases":[]}`))
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	var slept time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	for range 3 {
		_, err := listBases(context.Background(), c)
		require.NoError(t, err)
	}
	// The stub does not really sleep, so the second request is booked one interval after the first and the third two after it: three intervals of waiting in all, less the little time that passed.
	assert.Greater(t, slept, 2*minInterval)
	assert.LessOrEqual(t, slept, 3*minInterval)
}
