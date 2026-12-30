package assistant

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// streaming puts a chat completions server that streams replies, one after another, behind the harness.
func (h *harness) streaming(t *testing.T, replies ...string) *int {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, replies[min(asked, len(replies))-1])
	}))
	t.Cleanup(srv.Close)
	m, err := llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL, Model: "gpt-oss:20b"})
	if err != nil {
		t.Fatal(err)
	}
	h.models.res = &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: "c", Name: "Streaming", ContextTokens: 200_000}}
	return &asked
}

const (
	brokenOff  = "data: {\"choices\":[{\"delta\":{\"content\":\"Lineage shows what a table is made from and what reads it. \"}}]}\n\ndata: {\"error\":{\"message\":\"Sorry about that!\"},\"usage\":{\"prompt_tokens\":70,\"completion_tokens\":3}}\n\n"
	brokenCall = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"call_api\",\"arguments\":\"{\\\"operation\\\":\\\"getUsersMe\\\"}\"}}]}}]}\n\ndata: {\"error\":{\"message\":\"Sorry about that!\"}}\n\n"
	wholeCall  = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c0\",\"function\":{\"name\":\"call_api\",\"arguments\":\"{\\\"operation\\\":\\\"getUsersMe\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"
	wholeReply = "data: {\"choices\":[{\"delta\":{\"content\":\"Lineage is how data flows.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
)

// onScreen is what the panel shows of a reply being written, and all it ever showed.
func onScreen(e *events) (now, ever string) {
	for i, name := range e.list {
		switch name {
		case "text":
			t := e.data[i].(map[string]string)["text"]
			now, ever = now+t, ever+t
		case "retract":
			now = ""
		}
	}
	return now, ever
}

func TestABrokenOffReplyIsReplacedOnScreen(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	asked := h.streaming(t, wholeCall, brokenOff, brokenCall, wholeReply)
	e := &events{}
	// Text is held back until something was looked up, so there is a lookup first
	if err := h.svc.Send(t.Context(), h.alice, "", "What is lineage?", nil, e); err != nil {
		t.Fatal(err)
	}
	if got := errorCodes(e); len(got) != 0 || *asked != 4 {
		t.Errorf("errors %q after %d requests, want none after 4", got, *asked)
	}
	now, ever := onScreen(e)
	if !strings.Contains(ever, "made from") {
		t.Fatalf("nothing of the first reply was shown, so this tests nothing: %q", ever)
	}
	if strings.Contains(now, "made from") {
		t.Errorf("the panel was left with %q", now)
	}
	if got := replies(t, h, e); !slices.Equal(got, []string{"Lineage is how data flows."}) {
		t.Errorf("replies = %q", got)
	}
	me := 0
	for _, r := range h.api.requests {
		if strings.HasSuffix(r.path, "/users/me") {
			me++
		}
	}
	if me != 1 {
		t.Errorf("the lookup ran %d times, want once: the second was in a reply that broke off", me)
	}
	var in, out int64
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT input_tokens, output_tokens FROM assistant_turns`).Scan(&in, &out); err != nil {
		t.Fatal(err)
	}
	if in != 150 || out != 6 {
		t.Errorf("counted %d in and %d out, want 150 and 6", in, out)
	}
}

func TestATurnEndsWhenEveryReplyBreaksOff(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	asked := h.streaming(t, brokenOff)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What is lineage?", nil, e); err != nil {
		t.Fatal(err)
	}
	if got := errorCodes(e); !slices.Equal(got, []string{"model_failed"}) || *asked != 3 {
		t.Errorf("errors %q after %d requests, want model_failed after 3", got, *asked)
	}
	var in int64
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT input_tokens FROM assistant_turns`).Scan(&in); err != nil {
		t.Fatal(err)
	}
	if in != 210 {
		t.Errorf("counted %d tokens in, want 210", in)
	}
}
