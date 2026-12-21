package clickup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitWaitsUntilReset(t *testing.T) {
	f := newFake(t)
	now := time.Unix(1767225600, 0)
	f.limited = 2
	f.resetAt = strconv.FormatInt(now.Add(7*time.Second).Unix(), 10)
	var waits []time.Duration
	c := newClient(context.Background(), f.srv.URL+"/api/v2", testToken, "test")
	c.now = func() time.Time { return now }
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	teams, err := listTeams(context.Background(), c)
	require.NoError(t, err)
	assert.Len(t, teams, 1)
	// Each 429 waits until X-RateLimit-Reset; the remaining-zero header also holds the next request until then.
	require.NotEmpty(t, waits)
	for _, w := range waits {
		assert.Equal(t, 7*time.Second, w)
	}
}

func TestRateLimitResetInMilliseconds(t *testing.T) {
	c := &client{}
	resp := &http.Response{Header: http.Header{"X-Ratelimit-Reset": {"1767225607000"}}}
	at, ok := c.resetAt(resp)
	require.True(t, ok)
	assert.Equal(t, int64(1767225607), at.Unix())
}

func TestRateLimitTooFarFails(t *testing.T) {
	f := newFake(t)
	now := time.Unix(1767225600, 0)
	f.limited = 1
	f.resetAt = strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	c := newClient(context.Background(), f.srv.URL+"/api/v2", testToken, "test")
	c.now = func() time.Time { return now }
	c.sleep = func(context.Context, time.Duration) error { t.Fatal("must not sleep through a long wait"); return nil }
	_, err := listTeams(context.Background(), c)
	assert.Equal(t, http.StatusTooManyRequests, statusOf(err))
}

func TestWriteIsNotRetriedOnOutage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	err := c.write(context.Background(), http.MethodPost, "/list/1/task", map[string]any{"name": "x"}, nil)
	assert.Error(t, err)
	assert.Equal(t, 1, calls, "a change that may have happened is never sent again")

	calls = 0
	err = c.get(context.Background(), "/team", nil, nil)
	assert.Error(t, err)
	assert.Equal(t, maxRetries+1, calls, "a read is retried through a brief outage")
}

func TestAuthorizationHeader(t *testing.T) {
	assert.Equal(t, "pk_123_ABC", (&client{token: "pk_123_ABC"}).authorization())
	assert.Equal(t, "Bearer oauth-token", (&client{token: "oauth-token"}).authorization())
	f := newFake(t)
	s := f.source()
	_, err := s.Discover(context.Background(), map[string]any{"token": "oauth-token"})
	require.NoError(t, err)
	assert.Equal(t, "Bearer oauth-token", f.requests[0].Auth)
}

func TestErrorCarriesClickUpMessageOnly(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), map[string]any{"token": "pk_wrong"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Token invalid")
	assert.NotContains(t, err.Error(), "pk_wrong")
}
