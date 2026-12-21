package glue

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeGlue answers the Glue JSON 1.1 protocol the AWS SDK speaks, so tests run the plugin's real client against it. Each operation is a handler keyed by its X-Amz-Target name; shapes follow the Glue API reference (https://docs.aws.amazon.com/glue/latest/webapi/API_Operations.html), timestamps as epoch seconds.
type fakeGlue struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	handlers map[string]func(in map[string]any) (int, any)
	calls    []fakeCall
}

type fakeCall struct {
	Op        string
	In        map[string]any
	UserAgent string
}

func newFakeGlue(t *testing.T) *fakeGlue {
	t.Helper()
	f := &fakeGlue{t: t, handlers: map[string]func(map[string]any) (int, any){}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGlue) serve(w http.ResponseWriter, r *http.Request) {
	op := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "AWSGlue.")
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{Op: op, In: in, UserAgent: r.Header.Get("User-Agent")})
	h := f.handlers[op]
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	if h == nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"__type": "UnknownOperationException", "message": "no fake for " + op})
		return
	}
	code, body := h(in)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// on sets the answer to one operation.
func (f *fakeGlue) on(op string, h func(in map[string]any) (int, any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[op] = h
}

// answer sets a fixed answer to one operation.
func (f *fakeGlue) answer(op string, body any) {
	f.on(op, func(map[string]any) (int, any) { return http.StatusOK, body })
}

func awsError(code, msg string) (int, any) {
	return http.StatusBadRequest, map[string]any{"__type": code, "message": msg}
}

// called returns the calls made to one operation.
func (f *fakeGlue) called(op string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// config is a plugin config that points at the fake with static keys.
func (f *fakeGlue) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"credentials": map[string]any{"id": "AKIDTEST", "secret": "secret", "region": "eu-west-1", "endpoint": f.srv.URL}}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}
