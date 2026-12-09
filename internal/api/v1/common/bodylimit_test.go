package common

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testLimits = BodyLimits{Default: BodyLimit{Bytes: 16, Setting: "test.limit"}}

// chunkedRequest has no declared length, so only reading it finds the limit.
func chunkedRequest(method, body string) *http.Request {
	r := httptest.NewRequest(method, "/api/v1/things", io.NopCloser(strings.NewReader(body)))
	r.ContentLength = -1
	return r
}

func decodeInto(w http.ResponseWriter, r *http.Request, status int) {
	var v any
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		RespondError(w, status, "Invalid request body")
		return
	}
	RespondJSON(w, http.StatusOK, v)
}

func TestLimitRequestBodiesReplacesErrorAnswers(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		h := LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(RequestIDHeader, "req-123")
			decodeInto(w, r, status)
		}), testLimits)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, chunkedRequest(http.MethodPost, `{"a":"`+strings.Repeat("x", 64)+`"}`))

		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		var body ErrorResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		assert.Equal(t, "Request body is over the 16 bytes limit set by test.limit", body.Error)
		assert.Equal(t, "req-123", body.RequestID)
	}
}

func TestLimitRequestBodiesLeavesOtherAnswersAlone(t *testing.T) {
	// A body within the limit is served as usual.
	h := LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { decodeInto(w, r, http.StatusBadRequest) }), testLimits)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, chunkedRequest(http.MethodPost, `{"a":1}`))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"a":1}`, rec.Body.String())

	// A handler that answers 413 itself keeps its own words.
	h = LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		RespondError(w, http.StatusRequestEntityTooLarge, "own words")
	}), testLimits)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, chunkedRequest(http.MethodPost, strings.Repeat("x", 64)))
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Contains(t, rec.Body.String(), "own words")

	// A handler with a smaller limit of its own keeps its answer, because the server's limit was never reached.
	h = LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4)
		decodeInto(w, r, http.StatusBadRequest)
	}), testLimits)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, chunkedRequest(http.MethodPost, `{"a":"xxxxxxxx"}`))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// A handler that succeeded has acted on what it read, so its answer stands.
	h = LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}), testLimits)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, chunkedRequest(http.MethodPost, strings.Repeat("x", 64)))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

func TestLimitRequestBodiesRefusesDeclaredLengthUnread(t *testing.T) {
	called := false
	h := LimitRequestBodies(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }), testLimits)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/things", strings.NewReader(strings.Repeat("x", 17))))
	assert.False(t, called)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Equal(t, "close", rec.Header().Get("Connection"))
}

func TestLimitRequestBodiesSkipsReads(t *testing.T) {
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/v1/things", strings.NewReader(strings.Repeat("x", 64))),
		httptest.NewRequest(http.MethodHead, "/api/v1/things", strings.NewReader(strings.Repeat("x", 64))),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/things", strings.NewReader(strings.Repeat("x", 64)))
			r.Header.Set("Upgrade", "websocket")
			return r
		}(),
	} {
		var gotWriter http.ResponseWriter
		rec := httptest.NewRecorder()
		h := LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotWriter = w
			b, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Len(t, b, 64)
		}), testLimits)
		h.ServeHTTP(rec, r)
		assert.Same(t, rec, gotWriter, "%s %s got a wrapped writer", r.Method, r.Header.Get("Upgrade"))
	}
}

// A websocket handshake is always a GET, so an Upgrade header on a request with a body earns it nothing.
func TestLimitRequestBodiesHoldsBodiesWithUpgradeHeader(t *testing.T) {
	for _, upgrade := range []string{"websocket", "x"} {
		r := chunkedRequest(http.MethodPost, `{"a":"`+strings.Repeat("x", 64)+`"}`)
		r.Header.Set("Upgrade", upgrade)
		rec := httptest.NewRecorder()
		h := LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { decodeInto(w, r, http.StatusBadRequest) }), testLimits)
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "Upgrade: %s", upgrade)
	}
}

func TestLimitRequestBodiesKeepsFlushing(t *testing.T) {
	h := LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("event"))
		assert.NoError(t, http.NewResponseController(w).Flush())
	}), testLimits)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, chunkedRequest(http.MethodPost, `{}`))
	assert.True(t, rec.Flushed)
}

// Connection: close ends a whole HTTP/2 connection, every other stream on it included, so only HTTP/1 answers carry it.
func TestLimitRequestBodiesClosesOnlyHTTP1Connections(t *testing.T) {
	for _, tc := range []struct {
		major int
		want  string
	}{{1, "close"}, {2, ""}} {
		for _, chunked := range []bool{false, true} {
			var r *http.Request
			if chunked {
				r = chunkedRequest(http.MethodPost, `{"a":"`+strings.Repeat("x", 64)+`"}`)
			} else {
				r = httptest.NewRequest(http.MethodPost, "/api/v1/things", strings.NewReader(strings.Repeat("x", 64)))
			}
			r.ProtoMajor = tc.major
			rec := httptest.NewRecorder()
			LimitRequestBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { decodeInto(w, r, http.StatusBadRequest) }), testLimits).ServeHTTP(rec, r)
			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Equal(t, tc.want, rec.Header().Get("Connection"), "HTTP/%d chunked=%v", tc.major, chunked)
		}
	}
}
