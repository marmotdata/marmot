package assistant

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func same(t *testing.T, h *harness, e *events) {
	t.Helper()
	now, _ := onScreen(e)
	stored := strings.Join(replies(t, h, e), "")
	t.Logf("events %v errors %q", e.list, errorCodes(e))
	if strings.TrimSpace(now) != strings.TrimSpace(stored) {
		t.Errorf("on screen %q, stored %q", now, stored)
	}
}

// Stop is pressed while the text of a failed turn is being taken off the screen.
func TestEndStopWhileTheLastReplyIsTakenBack(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.streaming(t, wholeCall, brokenOff)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// conversation, message, turn, then text and retract three times
	e := &stopAt{n: 9, cancel: cancel}
	_ = h.svc.Send(ctx, h.alice, "", "What is lineage?", nil, e)
	same(t, h, &e.events)
}

// The turn runs out of time with part of an answer on screen.
func TestEndATurnThatRunsOutOfTime(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.cfg.TurnTimeout = 3 * time.Second
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked++
		w.Header().Set("Content-Type", "text/event-stream")
		if asked == 1 {
			_, _ = io.WriteString(w, wholeCall)
			return
		}
		_, _ = io.WriteString(w, strings.SplitAfter(brokenOff, "\n\n")[0])
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	m, err := llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL, Model: "gpt-oss:20b"})
	if err != nil {
		t.Fatal(err)
	}
	h.models.res = &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: "c", Name: "Streaming", ContextTokens: 200_000}}
	e := &events{}
	_ = h.svc.Send(t.Context(), h.alice, "", "What is lineage?", nil, e)
	same(t, h, e)
}
