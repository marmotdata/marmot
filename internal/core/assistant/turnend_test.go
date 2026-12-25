package assistant

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// strict is a model's server that refuses a history with a call no result follows, as Anthropic's and OpenAI's do. It calls find_operation until calls is used up and then answers.
type strict struct {
	t         *testing.T
	calls     int
	anthropic bool
	refused   []string
	last      string
}

type sentMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"tool_call_id"`
	ToolCalls []struct {
		ID string `json:"id"`
	} `json:"tool_calls"`
}

func (s *strict) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, readErr := io.ReadAll(r.Body)
	s.last = string(raw)
	var body struct {
		Messages []sentMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		s.t.Errorf("%s %s from %s with %q: %v, read with %v, headers %v", r.Method, r.URL, r.RemoteAddr, raw, err, readErr, r.Header)
	}
	if owed := unanswered(body.Messages); len(owed) > 0 {
		s.refused = append(s.refused, owed...)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if s.anthropic {
			_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tool_use ids were found without tool_result blocks immediately after: %s"}}`, strings.Join(owed, ", "))
		} else {
			_, _ = fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'. Missing: %s"}}`, strings.Join(owed, ", "))
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	s.calls--
	if s.anthropic {
		block, delta, stop := `{"type":"text","text":""}`, `{"type":"text_delta","text":"You are welcome."}`, "end_turn"
		if s.calls >= 0 {
			block, delta, stop = fmt.Sprintf(`{"type":"tool_use","id":"toolu_%d","name":"find_operation","input":{}}`, s.calls), `{"type":"input_json_delta","partial_json":"{\"query\":\"list tags\"}"}`, "tool_use"
		}
		for _, e := range []struct{ name, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":1}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":` + block + `}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":` + delta + `}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"` + stop + `","stop_sequence":null},"usage":{"output_tokens":3}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, e.data)
		}
		return
	}
	delta, stop := `{"content":"You are welcome."}`, "stop"
	if s.calls >= 0 {
		delta, stop = fmt.Sprintf(`{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":"find_operation","arguments":"{\"query\":\"list tags\"}"}}]}`, s.calls), "tool_calls"
	}
	_, _ = fmt.Fprintf(w, "data: {\"model\":\"m\",\"choices\":[{\"delta\":%s,\"finish_reason\":null}]}\n\ndata: {\"model\":\"m\",\"choices\":[{\"delta\":{},\"finish_reason\":%q}]}\n\ndata: {\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n", delta, stop)
}

// unanswered is the calls of each reply that the message or messages right after it do not answer.
func unanswered(messages []sentMessage) (owed []string) {
	type block struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		UseID string `json:"tool_use_id"`
	}
	blocks := func(m sentMessage) (out []block) {
		_ = json.Unmarshal(m.Content, &out) //nolint:errcheck // text alone has none
		return out
	}
	for i, m := range messages {
		var calls, answers []string
		for _, c := range m.ToolCalls {
			calls = append(calls, c.ID)
		}
		for _, b := range blocks(m) {
			if b.Type == "tool_use" {
				calls = append(calls, b.ID)
			}
		}
		for _, next := range messages[i+1:] {
			if next.Role == "assistant" {
				break
			}
			answers = append(answers, next.CallID)
			for _, b := range blocks(next) {
				answers = append(answers, b.UseID)
			}
			if next.Role == "user" {
				break
			}
		}
		for _, id := range calls {
			if !slices.Contains(answers, id) {
				owed = append(owed, id)
			}
		}
	}
	return owed
}

// A turn that ends at its limit has its last results still to give. The next message gives them, or the provider would refuse it and every one after it. A conversation kept without them before that was so goes on as well.
func TestAConversationGoesOnAfterATurnThatEndedAtItsLimit(t *testing.T) {
	for _, provider := range []string{"anthropic", "openai"} {
		for _, limit := range []string{"steps", "tokens"} {
			for _, lost := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/lost=%v", provider, limit, lost), func(t *testing.T) {
					h := newHarness(t, PlanLimits{})
					server := &strict{t: t, calls: 1, anthropic: provider == "anthropic"}
					srv := httptest.NewServer(server)
					t.Cleanup(srv.Close)
					var err error
					if server.anthropic {
						h.models.res.Model, err = llm.NewAnthropicModel(llm.AnthropicConfig{APIKey: "k", Model: "claude-test", BaseURL: srv.URL})
					} else {
						h.models.res.Model, err = llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
					}
					if err != nil {
						t.Fatal(err)
					}
					whole := h.svc.cfg
					if limit == "steps" {
						h.svc.cfg.MaxSteps = 1
					} else {
						h.svc.cfg.MaxTurnTokens = 1
					}
					e := &events{}
					if err := h.svc.Send(t.Context(), h.alice, "", "Which tags do we have?", nil, e); err != nil {
						t.Fatal(err)
					}
					if done, _ := e.last("done").(map[string]string); done["status"] != "failed" || server.calls != 0 {
						t.Fatalf("the turn did not end at its limit: %v", done)
					}
					h.svc.cfg = whole
					id := conversationID(t, e)
					if lost {
						if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_conversations SET held = '[]' WHERE id::text = $1`, id); err != nil {
							t.Fatal(err)
						}
					}
					for _, text := range []string{"thanks", "thanks again"} {
						h.clock = h.clock.Add(1e10)
						if err := h.svc.Send(t.Context(), h.alice, id, text, nil, &events{}); err != nil {
							t.Fatal(err)
						}
					}
					if len(server.refused) > 0 {
						t.Errorf("the server refused calls without a result: %q", server.refused)
					}
					if had := strings.Contains(server.last, "There is no result for this call"); had != lost {
						t.Errorf("the last message says that a result is missing: %v, want %v", had, lost)
					}
					if !strings.Contains(server.last, "thanks again") || !strings.Contains(server.last, "You are welcome.") {
						t.Errorf("the conversation did not go on: %s", server.last)
					}
				})
			}
		}
	}
}
