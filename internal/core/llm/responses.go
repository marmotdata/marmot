package llm

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// responsesHistoryProtocol marks a history written with OpenAI's Responses API.
const responsesHistoryProtocol = "openai-responses"

// The kinds of item a conversation is made of there.
const (
	itemMessage    = "message"
	itemReasoning  = "reasoning"
	itemCall       = "function_call"
	itemCallOutput = "function_call_output"
)

// responsesModel is a model at OpenAI's own address, which is spoken to through its Responses API. It is asked to store nothing, so every request holds the whole conversation.
type responsesModel struct{ *openAIModel }

var _ SeededModel = (*responsesModel)(nil)

func (m *responsesModel) Start(system string, tools []ToolDef) Conversation {
	c, _ := m.Chat(uuid.NewString(), system, tools, nil) //nolint:errcheck // with no history there is nothing that can fail
	return c
}

// Chat implements ChatModel. It also continues a history kept from when this address was spoken to through chat completions.
func (m *responsesModel) Chat(scope, system string, tools []ToolDef, history json.RawMessage) (Chat, error) {
	var stored responsesHistory
	if trimmed := bytes.TrimSpace(history); len(trimmed) > 0 && trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &stored); err != nil {
			return nil, fmt.Errorf("reading the conversation's history: %w", err)
		}
		if stored.Protocol == responsesHistoryProtocol {
			history = nil
		}
	}
	chat, err := m.openAIModel.Chat(scope, system, tools, history)
	if err != nil {
		return nil, err
	}
	c := m.from(chat)
	c.items = append(c.items, stored.Items...)
	return c, nil
}

// Seed implements SeededModel.
func (m *responsesModel) Seed(scope, system string, tools []ToolDef, past []Exchange) (Chat, error) {
	chat, err := m.openAIModel.Seed(scope, system, tools, past)
	if err != nil {
		return nil, err
	}
	return m.from(chat), nil
}

// from is a chat completions conversation that nothing was sent of yet, as one of this API.
func (m *responsesModel) from(chat Chat) *responsesConversation {
	old := chat.(*openAIConversation) //nolint:errcheck,forcetypeassert // openAIModel makes nothing else
	c := &responsesConversation{model: m, seed: old.seed, system: "Conversation " + old.scope + ".\n\n" + old.system, names: old.names}
	for _, t := range old.tools {
		c.tools = append(c.tools, responsesTool{Type: t.Type, openAIFunction: t.Function})
	}
	for _, msg := range old.messages {
		text := ""
		if msg.Content != nil {
			text = *msg.Content
		}
		if msg.Role == "tool" {
			c.items = append(c.items, responsesItem{Type: itemCallOutput, CallID: msg.ToolCallID, Output: &text, IsError: msg.IsError})
			continue
		}
		if text == "" && len(msg.ToolCalls) == 0 {
			text = noReply
		}
		if text != "" {
			c.items = append(c.items, saidItem(msg.Role, text))
		}
		for _, call := range msg.ToolCalls {
			c.items = append(c.items, responsesItem{Type: itemCall, CallID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
	}
	return c
}

type responsesHistory struct {
	Protocol string          `json:"protocol"`
	Items    []responsesItem `json:"items"`
}

// responsesItem is a piece of a conversation: something said, reasoning, a call or its output.
type responsesItem struct {
	Type   string `json:"type"`
	ID     string `json:"id,omitempty"`
	Status string `json:"status,omitempty"`

	Role string `json:"role,omitempty"`
	// Phase tells a word said before a call from an answer. It is the model's own and has to come back.
	Phase string `json:"phase,omitempty"`
	// Content is a string, or parts as the model sent them.
	Content json.RawMessage `json:"content,omitempty"`

	// Summary is empty unless a summary was asked for, which Marmot never does, and yet has to be there.
	Summary json.RawMessage `json:"summary,omitempty"`
	// EncryptedContent is the model's reasoning, which only OpenAI can read.
	EncryptedContent string `json:"encrypted_content,omitempty"`

	CallID    string  `json:"call_id,omitempty"`
	Name      string  `json:"name,omitempty"`
	Arguments string  `json:"arguments,omitempty"`
	Output    *string `json:"output,omitempty"`

	// IsError is kept in the stored history only, so TrimResults can report it; it is never sent.
	IsError bool `json:"is_error,omitempty"`
}

// saidItem is text as an item. Only what the API sent itself goes back with an id.
func saidItem(role, text string) responsesItem {
	content, _ := json.Marshal(text) //nolint:errcheck // a string always marshals
	return responsesItem{Type: itemMessage, Role: role, Content: content}
}

// text is what a message says, and whether it is a refusal.
func (i responsesItem) text() (string, bool) {
	var plain string
	if json.Unmarshal(i.Content, &plain) == nil {
		return plain, false
	}
	var parts []struct {
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	}
	_ = json.Unmarshal(i.Content, &parts) //nolint:errcheck // what is not a message's content says nothing
	var out strings.Builder
	refused := false
	for _, p := range parts {
		out.WriteString(p.Text + p.Refusal)
		refused = refused || p.Refusal != ""
	}
	return out.String(), refused
}

type responsesTool struct {
	Type string `json:"type"`
	openAIFunction
	// Strict is sent although it is false: left out, OpenAI rewrites the schema so that every property is required.
	Strict bool `json:"strict"`
}

type responsesRequest struct {
	Model string          `json:"model"`
	Input []responsesItem `json:"input"`
	Tools []responsesTool `json:"tools,omitempty"`
	// Store is false, so that OpenAI does not keep the reply. It is sent, as OpenAI takes its absence for true.
	Store           bool                `json:"store"`
	MaxOutputTokens int64               `json:"max_output_tokens"`
	Reasoning       *responsesReasoning `json:"reasoning,omitempty"`
	Stream          bool                `json:"stream,omitempty"`
}

type responsesReasoning struct {
	Effort string `json:"effort"`
}

type responsesReply struct {
	Object            string          `json:"object"`
	Model             string          `json:"model"`
	Status            string          `json:"status"`
	Output            []responsesItem `json:"output"`
	Error             json.RawMessage `json:"error"`
	IncompleteDetails struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Usage *responsesUsage `json:"usage"`
}

type responsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
}

// tokens is u as a Reply has it, empty when the server did not say. Reasoning is part of the output and cached input part of the input.
func (u *responsesUsage) tokens() TokenUsage {
	if u == nil {
		return TokenUsage{}
	}
	return TokenUsage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.InputTokensDetails.CachedTokens, CacheWrite: u.InputTokensDetails.CacheWriteTokens}
}

type responsesEvent struct {
	Type        string         `json:"type"`
	OutputIndex int            `json:"output_index"`
	Item        responsesItem  `json:"item"`
	Delta       string         `json:"delta"`
	Response    responsesReply `json:"response"`
}

type responsesConversation struct {
	// seed is set until the server has taken a history another model began
	seed   *seeding
	model  *responsesModel
	system string
	tools  []responsesTool
	names  []string
	items  []responsesItem
}

func (c *responsesConversation) History() (json.RawMessage, error) {
	raw, err := json.Marshal(responsesHistory{Protocol: responsesHistoryProtocol, Items: c.items})
	if err != nil {
		return nil, fmt.Errorf("writing the conversation's history: %w", err)
	}
	return raw, nil
}

func (c *responsesConversation) TrimResults(trim func(PastResult) (string, bool)) {
	tools := map[string]string{}
	for _, item := range c.items {
		if item.Type == itemCall {
			tools[item.CallID] = item.Name
		}
	}
	age, first, inGroup := 0, len(c.items), false
	for i := len(c.items) - 1; i >= 0; i-- {
		item := &c.items[i]
		if item.Type != itemCallOutput {
			if inGroup {
				age++
				inGroup = false
			}
			continue
		}
		inGroup = true
		content := *item.Output
		if next, change := trim(PastResult{CallID: item.CallID, Tool: tools[item.CallID], Content: content, IsError: item.IsError, Age: age}); change && next != content {
			item.Output, first = &next, i
		}
	}
	c.items = append(slices.Clone(c.items[:first]), withoutReasoning(c.items[first:])...)
}

// withoutReasoning is items with the model's reasoning left out. It is bound to all that came before it: once that has changed, newer models are not given it and older ones go on from thoughts about what is no longer there. What came with it loses its id, by which OpenAI would miss it.
func withoutReasoning(items []responsesItem) []responsesItem {
	out := make([]responsesItem, 0, len(items))
	for _, item := range items {
		if item.Type == itemReasoning {
			continue
		}
		if item.ID != "" {
			item.ID, item.Status = "", ""
			if item.Type == itemMessage {
				text, _ := item.text()
				phase := item.Phase
				item = saidItem(item.Role, text)
				item.Phase = phase
			}
		}
		out = append(out, item)
	}
	return out
}

func holdsReasoning(items []responsesItem) bool {
	return slices.ContainsFunc(items, func(i responsesItem) bool { return i.Type == itemReasoning })
}

// next is the history with turn appended, not yet kept.
func (c *responsesConversation) next(turn Turn) ([]responsesItem, error) {
	if c.seed != nil {
		var err error
		if turn, err = c.seed.answer(turn); err != nil {
			return nil, err
		}
	}
	turn = plainTurn(turn)
	if len(turn.Results) == 0 && turn.Text == "" {
		return nil, errors.New("empty turn")
	}
	items := slices.Clone(c.items)
	for _, r := range turn.Results {
		content := r.Content
		items = append(items, responsesItem{Type: itemCallOutput, CallID: r.CallID, Output: &content, IsError: r.IsError})
	}
	if turn.Text != "" {
		items = append(items, saidItem("user", turn.Text))
	}
	return responsesAnswered(items), nil
}

func (c *responsesConversation) request(items []responsesItem, stream bool) responsesRequest {
	// The system prompt leads the conversation: what is sent as instructions is put after it by newer models, where it is never cached
	input := append([]responsesItem{saidItem("developer", c.system)}, items...)
	for i := range input {
		input[i].IsError = false
	}
	req := responsesRequest{Model: c.model.cfg.Model, Input: input, Tools: c.tools, MaxOutputTokens: c.model.maxOutput, Stream: stream}
	if effort := c.model.cfg.Effort; effort != "" {
		req.Reasoning = &responsesReasoning{Effort: effort}
	}
	return req
}

// ask sends items and returns those that were answered. Reasoning OpenAI cannot read, as after a change of account, is left out and the rest sent once more.
func (c *responsesConversation) ask(ctx context.Context, items []responsesItem, stream bool) ([]responsesItem, *http.Response, error) {
	resp, err := c.model.post(ctx, c.request(items, stream))
	var status *StatusError
	if errors.As(err, &status) && status.StatusCode == http.StatusBadRequest && status.unreadableReasoning && holdsReasoning(items) {
		log.Info().Str("model", c.model.cfg.Model).Msg("OpenAI could not read the model's earlier reasoning, so the conversation is sent again without it")
		items = withoutReasoning(items)
		resp, err = c.model.post(ctx, c.request(items, stream))
	}
	if err != nil {
		if c.seed != nil {
			err = c.seed.refused(err)
		}
		return nil, nil, err
	}
	return items, resp, nil
}

// Send implements Conversation.
func (c *responsesConversation) Send(ctx context.Context, turn Turn) (*Reply, error) {
	return askAgain(ctx, c.model.cfg.Model, turn, nil, func(ctx context.Context, turn Turn, _ func(string)) (*Reply, error) {
		return c.sendOnce(ctx, turn)
	})
}

// SendStream implements Chat.
func (c *responsesConversation) SendStream(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	return askAgain(ctx, c.model.cfg.Model, turn, onText, c.streamOnce)
}

func (c *responsesConversation) sendOnce(ctx context.Context, turn Turn) (*Reply, error) {
	items, err := c.next(turn)
	if err != nil {
		return nil, err
	}
	items, resp, err := c.ask(ctx, items, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	var out responsesReply
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxStreamLine)).Decode(&out); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return nil, fmt.Errorf("responses api: reading the reply: %w", ErrNotAModelAPI)
		}
		return nil, cutShort(fmt.Errorf("responses api: reading the reply: %w", err), TokenUsage{})
	}
	if out.Status == "failed" {
		return nil, c.model.brokeOff(resp.StatusCode, out.Error, out.Usage.tokens())
	}
	if out.Object != "response" {
		return nil, fmt.Errorf("responses api: the answer holds no reply: %w", ErrNotAModelAPI)
	}
	return c.keep(items, out), nil
}

// streamOnce is sendOnce, calling onText with the text as it arrives.
func (c *responsesConversation) streamOnce(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	items, err := c.next(turn)
	if err != nil {
		return nil, err
	}
	items, resp, err := c.ask(ctx, items, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below

	done := map[int]responsesItem{}
	saying := -1
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxStreamLine)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "data:")
		if data = strings.TrimSpace(data); !ok || data == "[DONE]" {
			continue
		}
		var event responsesEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return nil, cutShort(fmt.Errorf("responses api: reading the streamed reply: %w", err), TokenUsage{})
		}
		switch event.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if event.Delta == "" || onText == nil {
				continue
			}
			if saying >= 0 && saying != event.OutputIndex {
				onText(betweenMessages)
			}
			saying = event.OutputIndex
			onText(event.Delta)
		case "response.output_item.done":
			// Reasoning is whole only here
			done[event.OutputIndex] = event.Item
		case "error":
			return nil, c.model.brokeOff(resp.StatusCode, streamedError(data), TokenUsage{})
		case "response.failed":
			return nil, c.model.brokeOff(resp.StatusCode, event.Response.Error, event.Response.Usage.tokens())
		case "response.completed", "response.incomplete":
			out := event.Response
			if len(done) > 0 {
				// A message that was cut off may be told of only here. A call that was is not one to run
				for i, item := range out.Output {
					if _, told := done[i]; !told && item.Type != itemCall {
						done[i] = item
					}
				}
				out.Output = nil
				for _, i := range slices.Sorted(maps.Keys(done)) {
					out.Output = append(out.Output, done[i])
				}
			}
			return c.keep(items, out), nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, cutShort(fmt.Errorf("responses api: reading the streamed reply: %w", err), TokenUsage{})
	}
	return nil, cutShort(fmt.Errorf("responses api: %w", errNoEnd), TokenUsage{})
}

// betweenMessages parts two messages of one reply.
const betweenMessages = "\n\n"

// streamedError is the error an event tells, whose fields are the event's own.
func streamedError(data string) json.RawMessage {
	var event struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(data), &event) == nil && len(event.Error) > 0 && string(event.Error) != "null" {
		return event.Error
	}
	return json.RawMessage(data)
}

// keep adds an answered turn and its reply to the history and builds the Reply.
func (c *responsesConversation) keep(items []responsesItem, out responsesReply) *Reply {
	reply := &Reply{Model: out.Model, Usage: out.Usage.tokens()}
	var (
		texts   []string
		refused bool
		// unsealed is set when reasoning came without what is sent back of it
		unsealed bool
	)
	// last is the end of what is kept: reasoning that nothing follows is refused when it comes back
	kept, last := items, len(items)
	for _, item := range out.Output {
		switch item.Type {
		case itemReasoning:
			if item.EncryptedContent == "" {
				unsealed = true
				continue
			}
			if len(item.Summary) == 0 {
				item.Summary = json.RawMessage(`[]`)
			}
			kept = append(kept, item)
		case itemMessage:
			text, isRefusal := item.text()
			refused = refused || isRefusal
			if strings.TrimSpace(text) == "" {
				continue
			}
			texts = append(texts, text)
			kept = append(kept, item)
			last = len(kept)
		case itemCall:
			item.CallID = cmp.Or(item.CallID, "call_"+uuid.NewString())
			item.Name = toolName(item.Name, c.names)
			input := callInput(item.Arguments)
			reply.Calls = append(reply.Calls, ToolCall{ID: item.CallID, Name: item.Name, Input: input})
			item.Arguments = string(objectInput(input))
			kept = append(kept, item)
			last = len(kept)
		}
	}
	kept = kept[:last]
	if unsealed {
		kept = slices.Concat(items, withoutReasoning(kept[len(items):]))
	}
	if last == len(items) {
		kept = append(kept, saidItem("assistant", noReply))
	}
	reply.Text = strings.Join(texts, betweenMessages)
	c.seed, c.items = nil, kept

	switch reason := out.IncompleteDetails.Reason; {
	case refused:
		reply.Stop, reply.Detail = StopRefusal, "refusal"
	case out.Status == "incomplete" && reason == "max_output_tokens":
		reply.Stop = StopMaxTokens
	case out.Status == "incomplete" && reason == "content_filter":
		reply.Stop, reply.Detail = StopRefusal, reason
	case out.Status != "completed":
		reply.Stop, reply.Detail = StopOther, cmp.Or(reason, out.Status)
	case len(reply.Calls) > 0:
		reply.Stop = StopToolUse
	default:
		reply.Stop = StopEnd
	}
	return reply
}
