package trello

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitIsWaitedOut(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	var waits []time.Duration
	s := f.source()
	s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	_, err := s.Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, waits, "Retry-After is honoured")
}

func TestRateLimitGivesUpAfterRetries(t *testing.T) {
	f := newFake(t)
	f.limited = 100
	_, err := f.source().Discover(context.Background(), f.config(nil))
	assert.Equal(t, 429, statusOf(err))
}

func TestEmptyWindowHoldsBackTheNextRequest(t *testing.T) {
	f := newFake(t)
	f.headers["X-Rate-Limit-Api-Token-Remaining"] = "0"
	f.headers["X-Rate-Limit-Api-Token-Interval-Ms"] = "10000"
	c := newClient(context.Background(), f.srv.URL+"/1", testKey, testToken, "test")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	var out []workspace
	require.NoError(t, c.get(context.Background(), "/members/me/organizations", nil, &out))
	assert.Empty(t, waits)
	require.NoError(t, c.get(context.Background(), "/members/me/organizations", nil, &out))
	assert.Equal(t, []time.Duration{10 * time.Second}, waits, "a window with nothing left is waited out before the next request")
}

func TestWritesAreNotRetriedAfterAnOutage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testKey, testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	err := c.write(context.Background(), http.MethodPost, "/cards", nil, nil)
	assert.Equal(t, 503, statusOf(err))
	assert.Equal(t, 1, calls, "a write that may have happened is never sent twice")
	calls = 0
	_ = c.get(context.Background(), "/boards/x", nil, nil)
	assert.Equal(t, maxRetries+1, calls, "a read is retried")
}
