package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/api/v1/runs"
	"github.com/marmotdata/marmot/internal/api/v1/users"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testAPIKey = "body-limit-test-key"

// stubUsers answers the two calls the routes under test make before their handlers read a body; any other call panics on the nil embedded service, which would show a route doing more than expected.
type stubUsers struct{ user.Service }

func (stubUsers) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != testAPIKey {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "user-1", Username: "tester"}, nil
}

func (stubUsers) Authenticate(context.Context, string, string) (*user.User, error) {
	return nil, user.ErrInvalidPassword
}

// countingBody counts how many bytes a handler took from its request body.
type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// bodyLimitServer serves the real users routes, one unauthenticated and one authenticated, plus a stand-in for the run batch route, through newMainHandler as runMarmot does, and counts the bytes each handler reads.
func bodyLimitServer(t *testing.T, cfg *config.Config) (string, *atomic.Int64) {
	t.Helper()
	read := &atomic.Int64{}
	count := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			r.Body = countingBody{ReadCloser: r.Body, n: read}
			next(w, r)
		}
	}

	mux := http.NewServeMux()
	for _, route := range users.NewHandler(stubUsers{}, nil, cfg).Routes() {
		if route.Path != "/api/v1/users/login" && route.Path != "/api/v1/users/preferences" {
			continue
		}
		handler := count(route.Handler)
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		mux.HandleFunc(route.Method+" "+route.Path, handler)
	}
	runBatch := count(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
		common.RespondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// RegisterRoutes serves every route with and without a trailing slash, so the stand-in does too.
	mux.HandleFunc("POST /api/v1/runs/assets/batch", runBatch)
	mux.HandleFunc("POST /api/v1/runs/assets/batch/{$}", runBatch)

	handler, err := newMainHandler(mux, cfg)
	require.NoError(t, err)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), read
}

// repeatReader yields the same byte forever.
type repeatReader byte

func (b repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// jsonBody is size bytes of a JSON object whose one string never ends, so a decoder has to read all of it before it can fail.
func jsonBody(size int64) io.Reader {
	prefix := `{"username":"`
	return io.MultiReader(strings.NewReader(prefix), io.LimitReader(repeatReader('a'), size-int64(len(prefix))))
}

// send writes a request over its own connection and reads the answer; the body is written from a goroutine whose write errors are ignored, because the server may answer and close before it has taken all of it, and a client that stops at the first failed write would never see that answer.
func send(t *testing.T, addr, method, path string, size int64, chunked bool, header http.Header) (int, common.ErrorResponse) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(30*time.Second)))

	req, err := http.NewRequest(method, "http://"+addr+path, io.NopCloser(jsonBody(size)))
	require.NoError(t, err)
	req.Header = header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = size
	if chunked {
		req.ContentLength = -1
	}
	go func() { _ = req.Write(conn) }()

	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var body common.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// A body over the server's limit is refused with 413 and the usual JSON error on any route, signed in or not, whether its length is declared or it is sent chunked, and no handler reads more than the limit of it.
func TestRequestBodyOverDefaultLimitIsRefused(t *testing.T) {
	cfg := &config.Config{}
	addr, read := bodyLimitServer(t, cfg)
	const limit = 10 << 20
	const size = limit + 2<<20

	signedIn := http.Header{"X-Api-Key": []string{testAPIKey}}
	for _, tc := range []struct {
		name   string
		method string
		path   string
		header http.Header
	}{
		{"login", http.MethodPost, "/api/v1/users/login", nil},
		{"login with upgrade header", http.MethodPost, "/api/v1/users/login", http.Header{"Upgrade": []string{"websocket"}}},
		{"preferences", http.MethodPut, "/api/v1/users/preferences", signedIn},
	} {
		for _, chunked := range []bool{false, true} {
			name := tc.name + "/declared length"
			if chunked {
				name = tc.name + "/chunked"
			}
			t.Run(name, func(t *testing.T) {
				read.Store(0)
				status, body := send(t, addr, tc.method, tc.path, size, chunked, tc.header)
				assert.Equal(t, http.StatusRequestEntityTooLarge, status)
				assert.Contains(t, body.Error, "limit")
				assert.LessOrEqual(t, read.Load(), int64(limit), "the handler read more of the body than the limit allows")
			})
		}
	}
}

// A body under the limit still reaches the handler whole.
func TestRequestBodyUnderDefaultLimitIsServed(t *testing.T) {
	cfg := &config.Config{}
	addr, _ := bodyLimitServer(t, cfg)

	status, body := send(t, addr, http.MethodPost, "/api/v1/users/login", 64<<10, false, nil)
	assert.Equal(t, http.StatusBadRequest, status, body.Error)

	status, body = send(t, addr, http.MethodPut, "/api/v1/users/preferences", 64<<10, true, http.Header{"X-Api-Key": []string{testAPIKey}})
	assert.Equal(t, http.StatusBadRequest, status, body.Error)
}

// An ingestion run sends every asset it found in one request, so the run batch route takes bodies well over the default limit.
func TestRunBatchTakesBodiesOverTheDefaultLimit(t *testing.T) {
	cfg := &config.Config{}
	addr, read := bodyLimitServer(t, cfg)
	const size = 24 << 20

	for _, chunked := range []bool{false, true} {
		read.Store(0)
		status, body := send(t, addr, http.MethodPost, "/api/v1/runs/assets/batch", size, chunked, nil)
		assert.Equal(t, http.StatusOK, status, body.Error)
		assert.Equal(t, int64(size), read.Load())
	}
}

// Both limits follow their settings, and the answer names the setting to raise.
func TestRequestBodyLimitsFollowConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.MaxRequestBodyBytes = 64 << 10
	cfg.Server.MaxIngestBodyBytes = 1 << 20
	addr, read := bodyLimitServer(t, cfg)

	for _, chunked := range []bool{false, true} {
		read.Store(0)
		status, body := send(t, addr, http.MethodPost, "/api/v1/users/login", 128<<10, chunked, nil)
		assert.Equal(t, http.StatusRequestEntityTooLarge, status)
		assert.Equal(t, "Request body is over the 64 KiB limit set by server.max_request_body_bytes", body.Error)
		assert.LessOrEqual(t, read.Load(), int64(64<<10))

		read.Store(0)
		status, body = send(t, addr, http.MethodPost, "/api/v1/runs/assets/batch", 512<<10, chunked, nil)
		assert.Equal(t, http.StatusOK, status, body.Error)
		assert.Equal(t, int64(512<<10), read.Load())

		read.Store(0)
		status, body = send(t, addr, http.MethodPost, "/api/v1/runs/assets/batch/", 2<<20, chunked, nil)
		assert.Equal(t, http.StatusRequestEntityTooLarge, status)
		assert.Equal(t, "Request body is over the 1 MiB limit set by server.max_ingest_body_bytes", body.Error)
		assert.LessOrEqual(t, read.Load(), int64(1<<20))
	}
}

// The ingest limit is keyed on the path the CLI posts to, so it only reaches the server's run batch route while the two agree.
func TestIngestLimitPathIsTheRunBatchRoute(t *testing.T) {
	limits := bodyLimits(&config.Config{})
	var found bool
	for _, route := range runs.NewHandler(nil, nil, nil, nil, &config.Config{}).Routes() {
		if route.Method == http.MethodPost && route.Path == apiRunsAssetsBatch {
			found = true
		}
	}
	require.True(t, found, "no POST %s route is registered, so the ingest limit applies to nothing", apiRunsAssetsBatch)
	assert.Equal(t, config.DefaultMaxIngestBodyBytes, limits.Routes[apiRunsAssetsBatch].Bytes)
}

func TestBodyTimeoutsComeFromSettings(t *testing.T) {
	limits := bodyLimits(&config.Config{})
	assert.Equal(t, time.Duration(config.DefaultRequestBodyTimeout)*time.Second, limits.Default.Timeout)
	assert.Equal(t, "server.request_body_timeout", limits.Default.TimeoutSetting)
	assert.Equal(t, time.Duration(config.DefaultIngestBodyTimeout)*time.Second, limits.Routes[apiRunsAssetsBatch].Timeout)
	assert.Equal(t, "server.ingest_body_timeout", limits.Routes[apiRunsAssetsBatch].TimeoutSetting)

	cfg := &config.Config{}
	cfg.Server.RequestBodyTimeout = 5
	cfg.Server.IngestBodyTimeout = 900
	limits = bodyLimits(cfg)
	assert.Equal(t, 5*time.Second, limits.Default.Timeout)
	assert.Equal(t, 900*time.Second, limits.Routes[apiRunsAssetsBatch].Timeout)
}

func TestStalledBodyIsAnsweredWithRequestTimeout(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.RequestBodyTimeout = 1
	addr, _ := bodyLimitServer(t, cfg)

	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, "POST /api/v1/users/login HTTP/1.1\r\nHost: marmot\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"username\":")
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "a login body that stops arriving should be answered rather than waited for")
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	var body common.ErrorResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, "Request body did not arrive within the 1 second set by server.request_body_timeout", body.Error)
}
