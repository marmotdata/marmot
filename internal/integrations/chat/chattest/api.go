package chattest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Request is one request a client made to the fake web API.
type Request struct {
	Method string
	// Path is without the query, which is in Query.
	Path   string
	Query  string
	Header http.Header
	Body   []byte
	At     time.Time
}

// JSON decodes the request's body into v, and fails the test when it cannot.
func (r Request) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("%s %s sent a body that does not read as JSON: %v\n%s", r.Method, r.Path, err, r.Body)
	}
}

// Reply is what the fake web API answers. Body is sent as JSON unless it is a string.
type Reply struct {
	// Status is 200 when it is 0.
	Status int
	Header map[string]string
	Body   any
	// Hold, when set, is waited for before answering, or until the client goes away.
	Hold <-chan struct{}
	// Drop closes the connection without an answer.
	Drop bool
}

// TooMany is a 429 with a Retry-After header.
func TooMany(after time.Duration) Reply {
	return Reply{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": strconv.FormatFloat(after.Seconds(), 'f', -1, 64)}, Body: map[string]any{"retry_after": after.Seconds()}}
}

// API is a fake web API. Next queues answers for a path ahead of what Handle set up for it, which is how a test makes a request fail once.
type API struct {
	*httptest.Server

	mu       sync.Mutex
	requests []Request
	handlers map[string]func(Request) Reply
	queued   map[string][]Reply
}

// NewAPI starts a fake web API that is closed with the test. A path nothing was set up for answers 404.
func NewAPI(t testing.TB) *API {
	t.Helper()
	a := &API{handlers: map[string]func(Request) Reply{}, queued: map[string][]Reply{}}
	a.Server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.Close)
	return a
}

// Handle answers requests whose path ends in suffix. The longest suffix that matches wins.
func (a *API) Handle(suffix string, f func(Request) Reply) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handlers[suffix] = f
}

// Next queues answers for the next requests whose path ends in suffix.
func (a *API) Next(suffix string, replies ...Reply) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queued[suffix] = append(a.queued[suffix], replies...)
}

// Requests returns the requests so far whose path ends in suffix, or all of them when it is empty.
func (a *API) Requests(suffix string) []Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Request
	for _, r := range a.requests {
		if strings.HasSuffix(r.Path, suffix) {
			out = append(out, r)
		}
	}
	return slices.Clone(out)
}

// WaitRequests waits until there are at least n requests to suffix, and returns them.
func (a *API) WaitRequests(t testing.TB, suffix string, n int) []Request {
	t.Helper()
	if err := Eventually(func() bool { return len(a.Requests(suffix)) >= n }); err != nil {
		t.Fatalf("%d requests to %s, not %d", len(a.Requests(suffix)), suffix, n)
	}
	return a.Requests(suffix)
}

func (a *API) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body) // a client that went away has nothing to be answered
	req := Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body, At: time.Now()}
	reply := a.answer(req)
	if reply.Hold != nil {
		select {
		case <-reply.Hold:
		case <-r.Context().Done():
			return
		}
	}
	if reply.Drop {
		panic(http.ErrAbortHandler)
	}
	for k, v := range reply.Header {
		w.Header().Set(k, v)
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	text, plain := reply.Body.(string)
	if !plain {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if plain {
		_, _ = io.WriteString(w, text) // as above
		return
	}
	_ = json.NewEncoder(w).Encode(reply.Body) // as above
}

func (a *API) answer(req Request) Reply {
	a.mu.Lock()
	a.requests = append(a.requests, req)
	for suffix, q := range a.queued {
		if len(q) > 0 && strings.HasSuffix(req.Path, suffix) {
			a.queued[suffix] = q[1:]
			a.mu.Unlock()
			return q[0]
		}
	}
	best := ""
	var f func(Request) Reply
	for suffix, h := range a.handlers {
		if strings.HasSuffix(req.Path, suffix) && (f == nil || len(suffix) > len(best)) {
			best, f = suffix, h
		}
	}
	a.mu.Unlock()
	if f == nil {
		return Reply{Status: http.StatusNotFound, Body: map[string]string{"message": "nothing is set up for this path"}}
	}
	return f(req)
}
