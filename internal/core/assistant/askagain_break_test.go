package assistant

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// stopAt presses stop at the nth event.
type stopAt struct {
	events
	n      int
	cancel context.CancelFunc
}

func (s *stopAt) Event(name string, data any) {
	s.events.Event(name, data)
	s.n--
	if s.n == 0 {
		s.cancel()
	}
}

func TestBreakStopAtAnyPoint(t *testing.T) {
	second := strings.Replace(brokenOff, "Lineage shows what a table is made from and what reads it. ", "Lineage links assets to each other. ", 1)
	run := func(name string, event, request int, after time.Duration) {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			replies := []string{wholeCall, brokenOff, second, wholeReply}
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				asked++
				if asked == request {
					if after == 0 {
						cancel()
						<-r.Context().Done()
						return
					}
					time.AfterFunc(after, cancel)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, replies[min(asked, len(replies))-1])
			}))
			defer srv.Close()
			m, err := llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL, Model: "gpt-oss:20b"})
			if err != nil {
				t.Fatal(err)
			}
			h.models.res = &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: "c", Name: "Streaming", ContextTokens: 200_000}}
			e := &stopAt{n: event, cancel: cancel}
			_ = h.svc.Send(ctx, h.alice, "", "What is lineage?", nil, e)
			now, _ := onScreen(&e.events)
			stored := strings.Join(replies2(t, h, &e.events), "")
			t.Logf("asked %d screen %q stored %q errors %q events %v", asked, now, stored, errorCodes(&e.events), e.list)
			if strings.TrimSpace(now) != strings.TrimSpace(stored) {
				t.Errorf("on screen %q, stored %q", now, stored)
			}
		})
	}
	for i := 1; i <= 14; i++ {
		run(fmt.Sprintf("event %d", i), i, 0, 0)
	}
	for r := 2; r <= 4; r++ {
		run(fmt.Sprintf("request %d", r), 0, r, 0)
		run(fmt.Sprintf("wait after request %d", r), 0, r, 200*time.Millisecond)
	}
}

func replies2(t *testing.T, h *harness, e *events) []string {
	for _, n := range e.list {
		if n == "conversation" {
			return replies(t, h, e)
		}
	}
	return nil
}

// When every reply breaks off, what is left on screen must be what a reload shows.
func TestBreakWhatIsLeftWhenEveryReplyBreaksOff(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.streaming(t, wholeCall, brokenOff)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What is lineage?", nil, e); err != nil {
		t.Fatal(err)
	}
	now, _ := onScreen(e)
	if stored := strings.Join(replies(t, h, e), ""); strings.TrimSpace(now) != stored {
		t.Errorf("on screen %q, stored %q", now, stored)
	}
}
