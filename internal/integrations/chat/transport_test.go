package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secret = "123456:SECRET-token"

func TestCredentialsNeverPrintTheirTokens(t *testing.T) {
	c := Credentials{Workspace: Workspace{ConnectionID: "c1", Provider: ProviderSlack}, BotToken: secret, AppToken: secret}
	for _, v := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		assert.NotContains(t, fmt.Sprintf(v, c), "SECRET", v)
		assert.NotContains(t, fmt.Sprintf(v, &c), "SECRET", v)
		assert.NotContains(t, fmt.Sprintf(v, struct{ C Credentials }{c}), "SECRET", v)
	}
	b, err := json.Marshal(c)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "SECRET")
	assert.NotContains(t, TokenKey("x", secret), "SECRET")
}

func TestDoNeverNamesTheAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/drop"):
			panic(http.ErrAbortHandler)
		case strings.HasSuffix(r.URL.Path, "/half"):
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("half"))
		case strings.HasSuffix(r.URL.Path, "/long"):
			_, _ = w.Write(make([]byte, maxBody+1))
		case strings.HasSuffix(r.URL.Path, "/moved"):
			http.Redirect(w, r, "https://elsewhere.example/"+secret, http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/busy"):
			w.Header().Set("Retry-After", "1.5")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	client := HTTPClient(time.Second)
	do := func(url string) (int, error) {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		require.NoError(t, err)
		status, _, err := Do(t.Context(), client, req)
		return status, err
	}
	for _, url := range []string{srv.URL + "/bot" + secret + "/drop", srv.URL + "/bot" + secret + "/half", "http://127.0.0.1:1/bot" + secret + "/x"} {
		_, err := do(url)
		require.ErrorIs(t, err, ErrUnreachable)
		assert.NotContains(t, err.Error(), "SECRET")
	}
	_, err := do(srv.URL + "/long")
	require.ErrorIs(t, err, ErrTooLong)
	status, err := do(srv.URL + "/bot" + secret + "/moved")
	require.NoError(t, err)
	assert.Equal(t, http.StatusFound, status, "a redirect is not followed")
	_, err = do(srv.URL + "/busy")
	after, limited := RateLimited(err)
	assert.True(t, limited)
	assert.Equal(t, 1500*time.Millisecond, after)
}

func TestRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{"": time.Second, "x": time.Second, "-1": time.Second, "NaN": time.Second, "0.25": 250 * time.Millisecond, "30": 30 * time.Second, "1e300": time.Hour, "Inf": time.Hour} {
		assert.Equal(t, want, RetryAfter(in), in)
	}
}

func TestRetryWaitsAsLongAsAskedAndNoLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, calls := time.Now(), 0
		require.NoError(t, Retry(t.Context(), 10*time.Second, func(context.Context) error {
			if calls++; calls < 3 {
				return fmt.Errorf("sending: %w", &RateLimitedError{After: 4 * time.Second})
			}
			return nil
		}))
		assert.Equal(t, 8*time.Second, time.Since(start))

		start = time.Now()
		_, limited := RateLimited(Retry(t.Context(), 10*time.Second, func(context.Context) error { return &RateLimitedError{After: 6 * time.Second} }))
		assert.True(t, limited)
		assert.Equal(t, 6*time.Second, time.Since(start), "the second wait would pass the bound, so it is not begun")

		boom, calls := errors.New("boom"), 0
		require.ErrorIs(t, Retry(t.Context(), time.Minute, func(context.Context) error { calls++; return boom }), boom)
		assert.Equal(t, 1, calls)
	})
}

func TestAPIErrorIsFatalOnlyWhenTheCredentialsAreRefused(t *testing.T) {
	require.ErrorIs(t, &APIError{Status: 401}, ErrFatal)
	assert.NotErrorIs(t, &APIError{Status: 403}, ErrFatal)
}

func TestTruncate(t *testing.T) {
	assert.Equal(t, "abc", Truncate("abc", 3))
	assert.Equal(t, "ab…", Truncate("abcd", 3))
	assert.Empty(t, Truncate("abcd", 0))
}

func TestWebsocket(t *testing.T) {
	up := websocket.Upgrader{}
	closed := make(chan int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refuse" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		if r.URL.Path == "/bye" {
			_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4004, "bad token"), time.Now().Add(time.Second))
			return
		}
		for {
			kind, b, err := c.ReadMessage()
			var ce *websocket.CloseError
			if errors.As(err, &ce) {
				closed <- ce.Code
			}
			if err != nil {
				return
			}
			_ = c.WriteMessage(kind, append([]byte("echo "), b...))
		}
	}))
	defer srv.Close()
	ws := "ws" + strings.TrimPrefix(srv.URL, "http")

	c, err := DialWebsocket(t.Context(), ws+"/echo")
	require.NoError(t, err)
	require.NoError(t, c.Write([]byte("hi")))
	b, err := c.Read()
	require.NoError(t, err)
	assert.Equal(t, "echo hi", string(b))
	_ = c.Close(4000)
	assert.Equal(t, 4000, <-closed)

	c, err = DialWebsocket(t.Context(), ws+"/bye")
	require.NoError(t, err)
	_, err = c.Read()
	var ce *CloseError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, 4004, ce.Code)
	_ = c.Close(1000)

	_, err = DialWebsocket(t.Context(), ws+"/refuse?ticket=SECRET")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRET")
}
