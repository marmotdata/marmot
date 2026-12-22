package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// answerAPI is a Messages API that answers each request with the next of
// its responses, and the last one from then on.
type answerAPI struct {
	responses []apiResponse
	calls     atomic.Int32
}

type apiResponse struct {
	status  int
	headers map[string]string
	body    string
}

func (a *answerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	i := int(a.calls.Add(1)) - 1
	res := a.responses[min(i, len(a.responses)-1)]
	for k, v := range res.headers {
		w.Header().Set(k, v)
	}
	if res.headers["Content-Type"] == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(res.status)
	_, _ = io.WriteString(w, res.body)
}

const busyBody = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`

// newRetryingModel is a model with the client's own retries, as it runs in
// production.
func newRetryingModel(t *testing.T, api *answerAPI) ChatModel {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	m, err := NewAnthropicModel(AnthropicConfig{APIKey: "sk-ant-test", Model: "claude-test", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// sendWithin sends one turn, failing the test rather than hanging when
// the client waits far longer than it should.
func sendWithin(t *testing.T, m ChatModel, stream bool) (*Reply, time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var reply *Reply
	var err error
	if stream {
		chat, cerr := m.Chat("conv-busy", "s", nil, nil)
		if cerr != nil {
			t.Fatal(cerr)
		}
		reply, err = chat.SendStream(ctx, Turn{Text: "hi"}, nil)
	} else {
		reply, err = m.Start("s", nil).Send(ctx, Turn{Text: "hi"})
	}
	if ctx.Err() != nil {
		t.Fatalf("the call was still waiting after 30s: %v", err)
	}
	return reply, time.Since(start), err
}

func TestALongRetryAfterFailsAtOnceWithTheWait(t *testing.T) {
	cases := map[string]struct {
		stream  bool
		status  int
		headers map[string]string
		wait    time.Duration
	}{
		"429 asking for an hour":           {status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "3600"}, wait: time.Hour},
		"429 asking for an hour, streamed": {stream: true, status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "3600"}, wait: time.Hour},
		"529 asking in milliseconds":       {status: 529, headers: map[string]string{"retry-after-ms": "90000"}, wait: 90 * time.Second},
		"429 that says retry anyway":       {status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "60", "x-should-retry": "true"}, wait: time.Minute},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			api := &answerAPI{responses: []apiResponse{
				{status: tc.status, headers: tc.headers, body: busyBody},
				{status: http.StatusOK, body: message("end_turn", `{"type":"text","text":"too late"}`, 1, 1)},
			}}
			_, took, err := sendWithin(t, newRetryingModel(t, api), tc.stream)
			if !errors.Is(err, ErrRateLimited) {
				t.Fatalf("err = %v, want ErrRateLimited", err)
			}
			var busy *RateLimitError
			if !errors.As(err, &busy) || busy.StatusCode != tc.status {
				t.Errorf("status = %+v", busy)
			}
			if wait, ok := RetryAfter(err); !ok || wait != tc.wait {
				t.Errorf("RetryAfter = %s %v, want %s", wait, ok, tc.wait)
			}
			var apiErr *anthropic.Error
			if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.status {
				t.Errorf("the client's error is lost: %v", err)
			}
			if n := api.calls.Load(); n != 1 {
				t.Errorf("sent %d times, want once", n)
			}
			if took > 2*time.Second {
				t.Errorf("took %s", took)
			}
		})
	}
}

func TestAShortRetryAfterIsRetried(t *testing.T) {
	api := &answerAPI{responses: []apiResponse{
		{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "1"}, body: busyBody},
		{status: http.StatusOK, body: message("end_turn", `{"type":"text","text":"Here."}`, 1, 1)},
	}}
	reply, _, err := sendWithin(t, newRetryingModel(t, api), false)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "Here." || api.calls.Load() != 2 {
		t.Errorf("reply = %q after %d calls", reply.Text, api.calls.Load())
	}
}

func TestServerErrorsAreRetriedAsBefore(t *testing.T) {
	api := &answerAPI{responses: []apiResponse{
		{status: http.StatusInternalServerError, body: `{"type":"error","error":{"type":"api_error","message":"boom"}}`},
	}}
	_, _, err := sendWithin(t, newRetryingModel(t, api), false)
	if err == nil || errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
		t.Errorf("err = %v", err)
	}
	if n := api.calls.Load(); n != 1+modelMaxRetries {
		t.Errorf("sent %d times, want %d", n, 1+modelMaxRetries)
	}
}

func TestALongRetryAfterOnAServerErrorIsNotWaitedFor(t *testing.T) {
	api := &answerAPI{responses: []apiResponse{
		{status: http.StatusServiceUnavailable, headers: map[string]string{"Retry-After": "3600"}, body: `{"type":"error","error":{"type":"api_error","message":"down"}}`},
	}}
	_, _, err := sendWithin(t, newRetryingModel(t, api), false)
	if err == nil || errors.Is(err, ErrRateLimited) || api.calls.Load() != 1 {
		t.Fatalf("err = %v after %d calls", err, api.calls.Load())
	}
}

func TestSuggestedWait(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		headers map[string]string
		want    time.Duration
		ok      bool
	}{
		"none":               {nil, 0, false},
		"seconds":            {map[string]string{"Retry-After": "30"}, 30 * time.Second, true},
		"milliseconds first": {map[string]string{"retry-after-ms": "1500", "Retry-After": "30"}, 1500 * time.Millisecond, true},
		"bad milliseconds":   {map[string]string{"retry-after-ms": "soon", "Retry-After": "30"}, 30 * time.Second, true},
		"an HTTP date":       {map[string]string{"Retry-After": "Wed, 09 Dec 2026 11:00:00 UTC"}, time.Hour, true},
		"a date gone by":     {map[string]string{"Retry-After": "Wed, 09 Dec 2026 09:00:00 UTC"}, 0, true},
		"negative":           {map[string]string{"Retry-After": "-5"}, 0, true},
		"something else":     {map[string]string{"Retry-After": "later"}, 0, false},
	}
	for name, tc := range cases {
		h := http.Header{}
		for k, v := range tc.headers {
			h.Set(k, v)
		}
		if got, ok := suggestedWait(h, now); got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %s %v, want %s %v", name, got, ok, tc.want, tc.ok)
		}
	}
}
