package common

import (
	"bytes"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAHandlerThatPanicsIsAnsweredInPlainWords(t *testing.T) {
	var logged, std bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	stdlog.SetOutput(&std)
	t.Cleanup(func() { log.Logger = before; stdlog.SetOutput(io.Discard) })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /whole/{name}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "3")
		w.Header().Set(RequestIDHeader, "req-123")
		panic("the row of Ada")
	})
	mux.HandleFunc("GET /part", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		assert.NoError(t, http.NewResponseController(w).Flush())
		panic("the row of Ada")
	})
	mux.HandleFunc("GET /abort", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("GET /taken", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack() //nolint:forcetypeassert // as a websocket library does
		if assert.NoError(t, err) {
			_, _ = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
			_ = conn.Close()
		}
	})
	srv := httptest.NewServer(AnswerFaults(mux))
	get := func(path string) (*http.Response, string, error) {
		res, err := http.Get(srv.URL + path) //nolint:noctx // a test
		if err != nil {
			return nil, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res, string(body), err
	}

	res, body, err := get("/whole/ada")
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, res.StatusCode)
	assert.JSONEq(t, `{"error":"Something went wrong inside Marmot","request_id":"req-123"}`, body)

	res, body, err = get("/part")
	require.Error(t, err, "an answer that broke off does not look whole")
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "half", body)

	_, _, err = get("/abort")
	require.Error(t, err)

	res, _, err = get("/taken")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.StatusCode)

	srv.Close()
	assert.Equal(t, 2, strings.Count(logged.String(), `"stack"`), "each fault once, and an answer that is ended on purpose is none")
	assert.Empty(t, std.String(), "net/http has nothing left to log")
	assert.NotContains(t, strings.ToLower(logged.String()), "ada")
	assert.Contains(t, logged.String(), `"route":"GET /whole/{name}"`)
	assert.Contains(t, logged.String(), `"request_id":"req-123"`, "which whoever was answered can name")
	assert.Contains(t, logged.String(), "faults_test.go", "and where it happened")
}
