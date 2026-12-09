package common

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var timeoutLimits = BodyLimits{Default: BodyLimit{Bytes: 1 << 20, Setting: "test.limit", Timeout: 300 * time.Millisecond, TimeoutSetting: "test.timeout"}}

// stalledRequest sends a request that declares a longer body than it sends and then waits, and returns the answer or an error once wait has passed.
func stalledRequest(t *testing.T, addr string, wait time.Duration) (*http.Response, error) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = fmt.Fprint(conn, "POST /api/v1/things HTTP/1.1\r\nHost: marmot\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"a\":")
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(wait)))
	return http.ReadResponse(bufio.NewReader(conn), nil)
}

func TestLimitRequestBodiesAnswersStalledBodiesWithRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(RequestIDHeader, "req-123")
		decodeInto(w, r, http.StatusBadRequest)
	}), timeoutLimits))
	t.Cleanup(srv.Close)

	start := time.Now()
	resp, err := stalledRequest(t, srv.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err, "a body that stops arriving should be answered rather than waited for")
	defer func() { _ = resp.Body.Close() }()
	assert.Less(t, time.Since(start), 3*time.Second)

	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	assert.True(t, resp.Close, "the connection should be closed after a stalled body")
	var body ErrorResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, "Request body did not arrive within the 300ms set by test.timeout", body.Error)
	assert.Equal(t, "req-123", body.RequestID)
}

func TestLimitRequestBodiesUsesEachRoutesTimeout(t *testing.T) {
	limits := timeoutLimits
	limits.Routes = map[string]BodyLimit{"/api/v1/things": {Bytes: 1 << 20, Setting: "test.route_limit", Timeout: 150 * time.Millisecond, TimeoutSetting: "test.route_timeout"}}
	srv := httptest.NewServer(LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { decodeInto(w, r, http.StatusBadRequest) }), limits))
	t.Cleanup(srv.Close)

	resp, err := stalledRequest(t, srv.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	assert.Contains(t, string(b), "test.route_timeout")
}

// Once the whole body has arrived the handler may take as long as it needs, so its request is not cancelled when the body's time runs out.
func TestLimitRequestBodiesLeavesHandlersAloneOnceTheBodyHasArrived(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.ReadAll(r.Body); err != nil {
				RespondError(w, http.StatusBadRequest, "Invalid request body")
				return
			}
			select {
			case <-time.After(3 * timeoutLimits.Default.Timeout):
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
				RespondError(w, http.StatusInternalServerError, "cancelled")
			}
		}), timeoutLimits))
		srv.EnableHTTP2 = http2
		srv.StartTLS()
		t.Cleanup(srv.Close)

		for range 2 {
			resp, err := srv.Client().Post(srv.URL+"/api/v1/things", "application/json", strings.NewReader(`{"a":1}`))
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusNoContent, resp.StatusCode, "HTTP/%d", resp.ProtoMajor)
		}
	}
}

func TestLimitRequestBodiesAnswersStalledHTTP2BodiesWithRequestTimeout(t *testing.T) {
	srv := httptest.NewUnstartedServer(LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { decodeInto(w, r, http.StatusBadRequest) }), timeoutLimits))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	go func() { _, _ = pw.Write([]byte(`{"a":`)) }()

	client := srv.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Post(srv.URL+"/api/v1/things", "application/json", pr)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, 2, resp.ProtoMajor)
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Connection"))
}
