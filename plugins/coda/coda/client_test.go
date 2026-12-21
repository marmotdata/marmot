package coda

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitRetry(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	var waits []time.Duration
	s := f.source()
	s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	res, err := s.Discover(context.Background(), map[string]any{"token": testToken, "docs": []string{"docB2"}, "include_content": false})
	require.NoError(t, err)
	assert.NotEmpty(t, res.Assets)
	assert.Equal(t, []time.Duration{time.Second, time.Second}, waits, "Retry-After is honoured")
}

func TestWriteNotRetriedOnOutage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	c := newClient(context.Background(), srv.URL, testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	err := c.write(context.Background(), http.MethodPost, "/x", nil, map[string]any{}, nil)
	require.Error(t, err)
	assert.Equal(t, 1, calls, "a change is never sent twice after an outage")
	calls = 0
	require.Error(t, c.get(context.Background(), "/x", nil, nil))
	assert.Equal(t, maxRetries+1, calls, "a read is retried")
}

func TestDownloadKeepsTokenOnAPIHost(t *testing.T) {
	var auth string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer api.Close()
	c := newClient(context.Background(), api.URL+"/apis/v1", testToken, "test")
	raw, cut, err := c.download(context.Background(), other.URL+"/blob", 4)
	require.NoError(t, err)
	assert.Equal(t, "0123", string(raw))
	assert.True(t, cut)
	assert.Empty(t, auth, "the token never goes to another host")
	_, _, err = c.download(context.Background(), "ftp://x/y", 4)
	assert.Error(t, err)
}

func TestRetryAfter(t *testing.T) {
	d, ok := retryAfter("7", time.Now())
	assert.True(t, ok)
	assert.Equal(t, 7*time.Second, d)
	_, ok = retryAfter("", time.Now())
	assert.False(t, ok)
}
