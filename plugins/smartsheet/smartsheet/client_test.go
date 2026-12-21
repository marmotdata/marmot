package smartsheet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitIsRetriedWithBackoff(t *testing.T) {
	f := newFake(t)
	f.limited = 3
	var waits []time.Duration
	c := newClient(context.Background(), f.srv.URL+"/2.0", testToken, "test")
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	var out struct {
		Version int `json:"version"`
	}
	require.NoError(t, c.get(context.Background(), "/sheets/3001/version", nil, &out))
	assert.Equal(t, 41, out.Version)
	assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, waits)
}

func TestRateLimitErrorCodeAndRetryAfter(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			// Smartsheet's error code 4003 marks the rate limit whatever the status says.
			w.Header().Set("Retry-After", "7")
			apiErr(w, http.StatusServiceUnavailable, errCodeRateLimit, "Rate limit exceeded.")
			return
		}
		writeJSON(w, 200, map[string]any{"version": 1})
	}))
	defer srv.Close()
	var waits []time.Duration
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	// A write refused for the rate limit ran nothing, so it is sent again.
	require.NoError(t, c.write(context.Background(), http.MethodPost, "/x", nil, map[string]any{}, nil))
	assert.Equal(t, []time.Duration{7 * time.Second}, waits)
}

func TestRetryAfterTooLongFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		apiErr(w, http.StatusTooManyRequests, errCodeRateLimit, "Rate limit exceeded.")
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { t.Fatal("slept"); return nil }
	err := c.get(context.Background(), "/x", nil, nil)
	assert.Equal(t, http.StatusTooManyRequests, statusOf(err))
}

func TestWriteIsNotRetriedOnOutage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		apiErr(w, http.StatusServiceUnavailable, errCodeMaintenance, "Smartsheet is undergoing maintenance.")
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	assert.Error(t, c.write(context.Background(), http.MethodPut, "/x", nil, map[string]any{}, nil))
	assert.Equal(t, 1, calls)
	calls = 0
	assert.Error(t, c.get(context.Background(), "/x", nil, nil))
	assert.Equal(t, maxRetries+1, calls, "a read is retried through an outage")
}

func TestErrorCarriesSmartsheetMessageOnly(t *testing.T) {
	f := newFake(t)
	c := newClient(context.Background(), f.srv.URL+"/2.0", "wrong", "test")
	err := c.get(context.Background(), "/workspaces", nil, nil)
	require.Error(t, err)
	assert.Equal(t, "Smartsheet: 401 (error 1002): Your Access Token is invalid.", err.Error())
	assert.NotContains(t, err.Error(), "wrong")
}

func TestIDKeepsEveryDigit(t *testing.T) {
	var v struct {
		ID id `json:"id"`
	}
	require.NoError(t, jsonUnmarshal(`{"id": 9007199254740993}`, &v))
	assert.Equal(t, id("9007199254740993"), v.ID)
}
