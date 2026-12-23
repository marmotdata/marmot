package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Exchange is one turn and the reply to it, as any protocol can hold it.
type Exchange struct {
	Turn  Turn
	Reply Reply
}

// SeededModel opens a conversation that already holds exchanges another model had. Both protocol clients are one.
type SeededModel interface {
	ChatModel
	// Seed opens a conversation that begins with past, oldest first. The next Send carries the results of the calls in the last reply, named by the ids that reply gave them.
	//
	// The history is written so that any server takes it. Reasoning is not carried. Tool call ids are rewritten to call00001, call00002 and so on, which is what PastResult then names. Every call is answered: one past holds no result for is given an error result that says so. An error means past is not a conversation, such as a result for a call nobody made. Store History only once a Send has been answered: before that it does not say which ids the results of the last calls will name.
	Seed(scope, system string, tools []ToolDef, past []Exchange) (Chat, error)
}

var (
	_ SeededModel = (*anthropicModel)(nil)
	_ SeededModel = (*openAIModel)(nil)
)

// ErrSeedRefused means the server refused the first request of a seeded conversation as malformed, so the model cannot go on from what another one did. The error that matches it holds what the server said. A request that is too long is ErrContextOverflow and not this.
var ErrSeedRefused = errors.New("the model's server did not accept a conversation that another model began")

// noResult answers a call whose result past does not hold.
const noResult = "(There is no result for this call.)"

// seedCall is a call in a seeded history: the id its model gave it and the one it is sent under.
type seedCall struct{ from, to string }

// seeding is what a seeded conversation still needs from its history until the server has taken it.
type seeding struct {
	// calls are those of the last reply, which the first turn answers.
	calls []seedCall
}

// seedID is the id of the nth call. Mistral's models take only nine letters and digits, and Anthropic's API letters, digits, _ and -, so it is nine letters and digits.
func seedID(n int) string { return fmt.Sprintf("call%05d", n) }

// seedPast is past as every protocol can send it (see SeededModel.Seed), with the calls of its last reply. names are the tools offered.
func seedPast(past []Exchange, names []string) ([]Exchange, *seeding, error) {
	if len(past) == 0 {
		return nil, nil, nil
	}
	open := &seeding{}
	made := 0
	out := make([]Exchange, 0, len(past))
	for i, e := range past {
		turn, err := open.answer(e.Turn)
		if err != nil {
			return nil, nil, fmt.Errorf("exchange %d: %w", i+1, err)
		}
		open.calls = nil
		text, _ := StripReasoning(e.Reply.Text)
		reply := Reply{Text: strings.TrimSpace(text)}
		for _, c := range e.Reply.Calls {
			made++
			id := seedID(made)
			open.calls = append(open.calls, seedCall{from: c.ID, to: id})
			reply.Calls = append(reply.Calls, ToolCall{ID: id, Name: seedName(c.Name, names), Input: seedInput(c.Input)})
		}
		if reply.Text == "" && len(reply.Calls) == 0 {
			reply.Text = noReply
		}
		out = append(out, Exchange{Turn: turn, Reply: reply})
	}
	return out, open, nil
}

// answer is turn with its results under the ids their calls are sent under, one for each call and in the calls' order. Two calls that share an id take their results in the order given.
func (s *seeding) answer(turn Turn) (Turn, error) {
	out := Turn{Text: turn.Text}
	used := make([]bool, len(turn.Results))
	for _, call := range s.calls {
		result := ToolResult{Content: noResult, IsError: true}
		for i, r := range turn.Results {
			if !used[i] && r.CallID == call.from {
				used[i], result = true, r
				break
			}
		}
		result.CallID = call.to
		out.Results = append(out.Results, result)
	}
	for i, r := range turn.Results {
		if !used[i] {
			return Turn{}, fmt.Errorf("a result names the call %q, which the reply before it did not make", r.CallID)
		}
	}
	if strings.TrimSpace(out.Text) == "" {
		out.Text = ""
		if len(out.Results) == 0 {
			return Turn{}, errors.New("empty turn")
		}
	}
	return out, nil
}

// refused is err, the failure of a seeded conversation's first request, marked ErrSeedRefused when the server found the request malformed.
func (s *seeding) refused(err error) error {
	var status *StatusError
	if !errors.As(err, &status) || errors.Is(err, ErrContextOverflow) || UnreadableCall(err) {
		return err
	}
	if status.StatusCode != http.StatusBadRequest && status.StatusCode != http.StatusUnprocessableEntity {
		return err
	}
	return fmt.Errorf("%w: %w", ErrSeedRefused, err)
}

// seedName is a tool's name in the letters both APIs allow. A model can name a tool that does not exist, and its own server may have let that through.
func seedName(name string, offered []string) string {
	clean := []byte(toolName(name, offered))
	for i, c := range clean {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			clean[i] = '_'
		}
	}
	if len(clean) == 0 {
		return "unnamed"
	}
	return string(clean[:min(len(clean), 64)])
}

// seedInput is a call's input as a JSON object, which is all the Messages API and Ollama take. Anything else a model wrote is kept whole under one key, so the next model sees why the call failed.
func seedInput(input json.RawMessage) json.RawMessage {
	input = bytes.TrimSpace(input)
	if len(input) == 0 || string(input) == "null" {
		return json.RawMessage(`{}`)
	}
	valid := json.Valid(input)
	if valid && input[0] == '{' {
		return input
	}
	var wrapped any = input
	if !valid {
		wrapped = string(input)
	}
	out, _ := json.Marshal(map[string]any{"input": wrapped}) //nolint:errcheck // a string or valid JSON always marshals
	return out
}
