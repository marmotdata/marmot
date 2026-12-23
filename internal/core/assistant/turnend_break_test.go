package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// said is one reply of picky's: calls it makes, words, how it stops, or a status it fails with.
type said struct {
	calls  []llm.ToolCall
	text   string
	stop   string
	status int
}

// picky is a model's server, chat completions or Anthropic's, that refuses a history unless every call is answered right after it, once, and every result answers a call.
type picky struct {
	mu        sync.Mutex
	anthropic bool
	script    []said
	faults    []string
	bodies    []string
}

func (s *picky) fault(messages []sentMessage) (out []string) {
	type block struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		UseID string `json:"tool_use_id"`
	}
	owed := map[string]int{}
	settle := func(at int) {
		for id, n := range owed {
			if n > 0 {
				out = append(out, fmt.Sprintf("message %d: call %s has no result", at, id))
			}
		}
		owed = map[string]int{}
	}
	for i, m := range messages {
		var blocks []block
		_ = json.Unmarshal(m.Content, &blocks) //nolint:errcheck // text alone has none
		if m.Role == "tool" {
			blocks = append(blocks, block{Type: "tool_result", UseID: m.CallID})
		}
		if m.Role == "assistant" {
			settle(i)
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				if owed[b.UseID]--; owed[b.UseID] < 0 {
					out = append(out, fmt.Sprintf("message %d: result %s answers no call", i, b.UseID))
				}
			case "tool_use":
				owed[b.ID]++
			}
		}
		if m.Role == "user" {
			settle(i)
		}
		for _, c := range m.ToolCalls {
			owed[c.ID]++
		}
	}
	settle(len(messages))
	return out
}

func (s *picky) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	s.bodies = append(s.bodies, string(raw))
	var body struct {
		Messages []sentMessage `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body) //nolint:errcheck // the clients send JSON
	bad := func(status int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, msg)
	}
	if f := s.fault(body.Messages); len(f) > 0 {
		s.faults = append(s.faults, fmt.Sprintf("request %d: %s", len(s.bodies), strings.Join(f, ", ")))
		bad(http.StatusBadRequest, strings.Join(f, ", "))
		return
	}
	next := said{text: "You are welcome."}
	if len(s.script) > 0 {
		next, s.script = s.script[0], s.script[1:]
	}
	if next.status != 0 {
		bad(next.status, "no")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if s.anthropic {
		send := func(name, data string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
		send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":1}}}`)
		n := 0
		block := func(start, delta string) {
			send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, n, start))
			send("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, n, delta))
			send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, n))
			n++
		}
		stop := "end_turn"
		if next.text != "" {
			block(`{"type":"text","text":""}`, fmt.Sprintf(`{"type":"text_delta","text":%q}`, next.text))
		}
		for _, c := range next.calls {
			stop = "tool_use"
			block(fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":{}}`, c.ID, c.Name), fmt.Sprintf(`{"type":"input_json_delta","partial_json":%q}`, c.Input))
		}
		if next.stop != "" {
			stop = next.stop
		}
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"`+stop+`","stop_sequence":null},"usage":{"output_tokens":3}}`)
		send("message_stop", `{"type":"message_stop"}`)
		return
	}
	stop := "stop"
	delta := map[string]any{"content": next.text}
	var made []map[string]any
	for i, c := range next.calls {
		stop = "tool_calls"
		made = append(made, map[string]any{"index": i, "id": c.ID, "type": "function", "function": map[string]string{"name": c.Name, "arguments": string(c.Input)}})
	}
	if made != nil {
		delta["tool_calls"] = made
	}
	if next.stop != "" {
		stop = next.stop
	}
	d, _ := json.Marshal(delta) //nolint:errchkjson // plain values
	_, _ = fmt.Fprintf(w, "data: {\"model\":\"m\",\"choices\":[{\"delta\":%s,\"finish_reason\":null}]}\n\ndata: {\"model\":\"m\",\"choices\":[{\"delta\":{},\"finish_reason\":%q}]}\n\ndata: {\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n", d, stop)
}

func (s *picky) model(t *testing.T) llm.ChatModel {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	if s.anthropic {
		m, err := llm.NewAnthropicModel(llm.AnthropicConfig{APIKey: "k", Model: "claude-test", BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m, err := llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func find(id string) llm.ToolCall {
	return call(id, "find_operation", map[string]any{"query": "list tags"})
}

func (h *harness) say(t *testing.T, id, text string) *events {
	t.Helper()
	h.clock = h.clock.Add(1e10)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, id, text, nil, e); err != nil {
		t.Fatal(err)
	}
	return e
}

func (h *harness) heldNow(t *testing.T, id string) string {
	t.Helper()
	var raw string
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT held::text FROM assistant_conversations WHERE id::text = $1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func eachProvider(t *testing.T, f func(t *testing.T, anthropic bool)) {
	t.Helper()
	for _, anthropic := range []bool{true, false} {
		t.Run(fmt.Sprintf("anthropic=%v", anthropic), func(t *testing.T) { f(t, anthropic) })
	}
}

func (s *picky) check(t *testing.T) {
	t.Helper()
	for _, f := range s.faults {
		t.Error("the server refused: " + f)
	}
}

// Turns that end at their limit one after another, with parallel calls and ids used again, go on.
func TestLimitAfterLimitGoesOn(t *testing.T) {
	eachProvider(t, func(t *testing.T, anthropic bool) {
		h := newHarness(t, PlanLimits{})
		s := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{find("call_0"), find("call_1")}}, {calls: []llm.ToolCall{find("call_0")}}, {calls: []llm.ToolCall{find("call_0"), find("call_1")}}}}
		h.models.res.Model = s.model(t)
		whole := h.svc.cfg
		h.svc.cfg.MaxSteps = 1
		id := conversationID(t, h.say(t, "", "Which tags do we have?"))
		h.say(t, id, "go on")
		h.say(t, id, "and on")
		h.svc.cfg = whole
		h.say(t, id, "thanks")
		if got := h.heldNow(t, id); got != "[]" {
			t.Errorf("still held after an answer: %s", got)
		}
		h.say(t, id, "thanks again")
		s.check(t)
		if last := s.bodies[len(s.bodies)-1]; strings.Contains(last, "There is no result for this call") || !strings.Contains(last, "thanks again") {
			t.Errorf("a result was lost: %s", last)
		}
	})
}

// The held results are kept through a turn whose model fails, and given once after it.
func TestHeldResultsOutliveAFailedTurn(t *testing.T) {
	eachProvider(t, func(t *testing.T, anthropic bool) {
		h := newHarness(t, PlanLimits{})
		s := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{find("a"), find("b")}}, {status: 403}, {status: 403}}}
		h.models.res.Model = s.model(t)
		whole := h.svc.cfg
		h.svc.cfg.MaxSteps = 1
		id := conversationID(t, h.say(t, "", "Which tags do we have?"))
		held := h.heldNow(t, id)
		h.svc.cfg = whole
		h.say(t, id, "first try")
		h.say(t, id, "second try")
		if got := h.heldNow(t, id); got != held || len(got) < 10 {
			t.Errorf("held = %s, want %s", got, held)
		}
		h.say(t, id, "third try")
		s.check(t)
		if last := s.bodies[len(s.bodies)-1]; strings.Contains(last, "There is no result for this call") {
			t.Errorf("a result was lost: %s", last)
		}
	})
}

// Results held for a history that the next model cannot read are not given to it.
func TestHeldResultsStayBehindOnAnotherProtocol(t *testing.T) {
	eachProvider(t, func(t *testing.T, anthropic bool) {
		h := newHarness(t, PlanLimits{})
		first := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{find("a"), find("b")}}}}
		h.use(first.model(t), "first")
		whole := h.svc.cfg
		h.svc.cfg.MaxSteps = 1
		id := conversationID(t, h.say(t, "", "Which tags do we have?"))
		h.svc.cfg = whole
		second := &picky{anthropic: !anthropic}
		h.use(second.model(t), "second")
		h.say(t, id, "go on")
		h.say(t, id, "thanks")
		second.check(t)
		if len(second.bodies) < 2 || !strings.Contains(second.bodies[0], "Which tags do we have?") {
			t.Errorf("the second model was sent %q", second.bodies)
		}
	})
}

// Every other end a reply with calls can come to leaves a conversation that goes on.
func TestARefusedOrStoppedReplyWithCallsGoesOn(t *testing.T) {
	for _, c := range []struct {
		anthropic bool
		stop      string
	}{{true, "refusal"}, {true, "pause_turn"}, {true, "max_tokens"}, {true, "end_turn"}, {false, "content_filter"}, {false, "length"}, {false, "stop"}, {false, "odd"}} {
		t.Run(fmt.Sprintf("%v/%s", c.anthropic, c.stop), func(t *testing.T) {
			h := newHarness(t, PlanLimits{})
			cut := said{calls: []llm.ToolCall{find("a"), find("b")}, stop: c.stop}
			s := &picky{anthropic: c.anthropic, script: []said{cut, cut}}
			h.models.res.Model = s.model(t)
			id := conversationID(t, h.say(t, "", "Which tags do we have?"))
			h.say(t, id, "thanks")
			h.say(t, id, "thanks again")
			s.check(t)
			if last := s.bodies[len(s.bodies)-1]; !strings.Contains(last, "thanks again") {
				t.Errorf("the conversation did not go on: %s", last)
			}
		})
	}
}

// A change that waits after a turn ended at its limit is decided, or written past, and each call has one result.
func TestAChangeAfterALimitIsDecidedOrWrittenPast(t *testing.T) {
	change := call("c", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]any{"user_description": "Orders placed online."}, "reason": "Describe the table."})
	for _, how := range []string{"approved", "rejected", "written past"} {
		t.Run(how, func(t *testing.T) {
			eachProvider(t, func(t *testing.T, anthropic bool) {
				h := newHarness(t, PlanLimits{})
				s := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{find("a")}}, {calls: []llm.ToolCall{find("b"), change}}, {calls: []llm.ToolCall{find("d")}}}}
				h.models.res.Model = s.model(t)
				h.svc.cfg.MaxSteps = 1
				id := conversationID(t, h.say(t, "", "Describe the orders table"))
				e := h.say(t, id, "go on")
				if done, _ := e.last("done").(map[string]string); done["status"] != "waiting" {
					t.Fatalf("done = %v", done)
				}
				a := pendingAction(t, e)
				if how == "written past" {
					h.say(t, id, "never mind")
				} else if err := h.svc.Decide(t.Context(), h.alice, a.ID, how == "approved", &events{}); err != nil {
					t.Fatal(err)
				}
				// That ended at its limit as well
				h.say(t, id, "thanks")
				s.check(t)
				last := s.bodies[len(s.bodies)-1]
				if strings.Contains(last, "There is no result for this call") {
					t.Errorf("a result was lost: %s", last)
				}
				want := map[string]string{"approved": "HTTP 200", "rejected": "The person declined this change", "written past": "decid"}[how]
				if !strings.Contains(last, want) {
					t.Errorf("the model did not hear what became of the change: %s", last)
				}
			})
		})
	}
}

// The held results keep where they came from, which the gate goes by when they are sent.
func TestResultsHeldAtTheLimitKeepTheirOrigin(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}}), find("c2")), answer("Welcome."))
	h.svc.cfg.MaxSteps = 1
	id := conversationID(t, h.say(t, "", "What is a1?"))
	raw := h.heldNow(t, id)
	h.svc.cfg.MaxSteps = 5
	h.say(t, id, "thanks")
	h.svc.cfg.MaxSteps = 1
	sent := h.models.opened[1].Said[0].Results
	if len(sent) != 2 {
		t.Fatalf("results = %+v", sent)
	}
	for _, r := range sent {
		if r.From.Kind == 0 {
			t.Errorf("a result lost its origin: %+v, held as %s", r, raw)
		}
	}

}

// A conversation whose new model never answered keeps the history of the last one, for the next message to carry over, also when it was the limit that ended the turn.
func TestALimitBeforeANewModelAnswersKeepsTheConversation(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("We have orders and customers."))
	h.use(&renamed{Scripted: h.model, name: "one", mark: "one"}, "first")
	id := conversationID(t, h.say(t, "", "hello there"))
	two := &failsFirst{Scripted: &llmtest.Scripted{Replies: []any{answer("Hello again.")}}, err: errors.New("error parsing tool call: raw='{'")}
	h.use(two, "second")
	h.svc.cfg.MaxSteps = 1
	h.say(t, id, "go on")
	h.svc.cfg.MaxSteps = 5
	h.say(t, id, "and now?")
	if len(two.Turns) == 0 || !strings.Contains(two.Turns[0].Text, "We have orders and customers.") {
		t.Errorf("the new model knows nothing of the conversation: %+v", two.Turns)
	}
}

// failsFirst fails its first send with err and reads no history but its own.
type failsFirst struct {
	*llmtest.Scripted
	err  error
	sent int
}

type failingChat struct {
	llm.Chat
	m *failsFirst
}

func (m *failsFirst) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	if strings.HasPrefix(string(history), `{"one"`) {
		return nil, llm.ErrForeignHistory
	}
	c, err := m.Scripted.Chat(scope, system, tools, nil)
	return failingChat{c, m}, err
}

func (c failingChat) History() (json.RawMessage, error) {
	return json.RawMessage(fmt.Sprintf(`{"two":[%d]}`, len(c.m.Turns))), nil
}

func (c failingChat) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	if c.m.sent++; c.m.sent == 1 {
		return nil, c.m.err
	}
	return c.Chat.SendStream(ctx, turn, onText)
}

// strictGate is a gate that lets no row of a query, nor anything untraced, reach the connection named, and moves the turn to other when that is set.
type strictGate struct {
	*connected
	on    string
	other *modelconn.Resolved
}

type strictSession struct {
	modelconn.Session
	g *strictGate
}

func (g *strictGate) Open(ctx context.Context, o modelconn.Opening) (modelconn.Session, error) {
	s, err := g.connected.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	return strictSession{s, g}, nil
}

func (g *strictGate) Resolve(ctx context.Context, p modelconn.Purpose, id string) (*modelconn.Resolved, error) {
	if g.other != nil && id == g.other.Connection.ID {
		g.res = g.other
	}
	return g.connected.Resolve(ctx, p, id)
}

func (s strictSession) Send(ctx context.Context, t modelconn.Turn, onText func(string)) (*llm.Reply, error) {
	for _, r := range t.Results {
		if s.Connection().Name != s.g.on || r.From.Kind != sensitivity.Rows && r.From.Kind != sensitivity.Untraced {
			continue
		}
		if s.g.other != nil {
			return nil, &modelconn.MoveError{To: s.g.other.Connection, Why: "Read a table with addresses"}
		}
		return nil, &modelconn.RefusedError{Why: "Read a table with addresses", Reason: modelconn.ReasonSensitive, Connection: s.Connection()}
	}
	return s.Session.Send(ctx, t, onText)
}

func rows(id string) llm.ToolCall {
	return call(id, "query_data", map[string]any{"source": "tools", "statement": "SELECT 1"})
}

// Results held at the limit that the gate then refuses are said to be withheld, once each, and the conversation goes on without them.
func TestTheGateRefusesResultsHeldAtTheLimit(t *testing.T) {
	eachProvider(t, func(t *testing.T, anthropic bool) {
		h := dataHarness(t)
		s := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{rows("a"), find("b")}}}}
		h.use(s.model(t), "first")
		whole := h.svc.cfg
		h.svc.cfg.MaxSteps = 1
		id := conversationID(t, h.say(t, "", "What share of the machines is running?"))
		h.svc.cfg = whole

		h.svc.models = &strictGate{connected: h.models, on: "first"}
		e := h.say(t, id, "go on")
		if codes := errorCodes(e); len(codes) != 1 || codes[0] != errSensitiveData.name {
			t.Fatalf("errors = %v", codes)
		}
		if held := h.heldNow(t, id); strings.Contains(held, "| 75 |") || !strings.Contains(held, "was not sent to you") {
			t.Errorf("held = %s", held)
		}
		h.say(t, id, "thanks")
		h.say(t, id, "thanks again")
		s.check(t)
		if last := s.bodies[len(s.bodies)-1]; strings.Contains(last, "| 75 |") || !strings.Contains(last, "was not sent to you") {
			t.Errorf("sent %s", last)
		}
	})
}

// Results held at the limit that may only go to another connection go there with their calls, or stay behind with a history it cannot read.
func TestTheGateMovesResultsHeldAtTheLimit(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same protocol=%v", same), func(t *testing.T) {
			eachProvider(t, func(t *testing.T, anthropic bool) {
				h := dataHarness(t)
				first := &picky{anthropic: anthropic, script: []said{{calls: []llm.ToolCall{rows("a"), find("b")}}}}
				h.use(first.model(t), "first")
				whole := h.svc.cfg
				h.svc.cfg.MaxSteps = 1
				id := conversationID(t, h.say(t, "", "What share of the machines is running?"))
				h.svc.cfg = whole
				second := &picky{anthropic: anthropic == same}
				g := &strictGate{connected: h.models, on: "first", other: &modelconn.Resolved{Model: second.model(t), Connection: modelconn.Connection{ID: "id-second", Name: "second", ContextTokens: 200_000}}}
				h.svc.models = g
				h.say(t, id, "go on")
				h.say(t, id, "thanks")
				first.check(t)
				second.check(t)
				if len(first.bodies) != 1 || len(second.bodies) < 2 {
					t.Fatalf("the first model had %d requests and the second %d", len(first.bodies), len(second.bodies))
				}
				if got := strings.Contains(second.bodies[0], "| 75 |"); got != same {
					t.Errorf("the second model was given the result: %v, want %v", got, same)
				}
			})
		})
	}
}

// A figure that only a held result has is held to it, so the answer that gives it is shown.
func TestAFigureFromAHeldResultIsRead(t *testing.T) {
	h := dataHarness(t, calls(call("q", "query_data", map[string]any{"source": "tools", "statement": "SELECT 1"})), answer("75% of the machines are running."), answer("75% of the machines are running."))
	h.svc.cfg.MaxSteps = 1
	id := conversationID(t, h.say(t, "", "What share of the machines is running?"))
	h.svc.cfg.MaxSteps = 10
	e := h.say(t, id, "go on")
	var got []string
	for _, m := range messagesOf(t, e, "assistant") {
		got = append(got, m["text"])
	}
	if len(got) == 0 || got[len(got)-1] != "75% of the machines are running." {
		t.Errorf("shown = %q", got)
	}

}
