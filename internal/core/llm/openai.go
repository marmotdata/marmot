package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// ErrForeignHistory is returned when a stored conversation was written by a model that speaks the other protocol, so it cannot be continued on this one; the caller starts a new conversation instead.
var ErrForeignHistory = errors.New("the conversation was held with a model that speaks another protocol")

// openAIHistoryProtocol marks a history written by the OpenAI-compatible client. An Anthropic history is a JSON array, so the two can never be mistaken for each other.
const openAIHistoryProtocol = "openai-chat"

// maxErrorDetail bounds how much of a model server's error message is kept, which is shown to the person who set the model up and logged.
const maxErrorDetail = 300

// maxErrorBody bounds how much of an error answer is read.
const maxErrorBody = 16 << 10

// maxStreamLine bounds one line of a streamed reply.
const maxStreamLine = 4 << 20

// OpenAIConfig configures a model reached through an OpenAI-compatible chat completions API, such as Ollama, vLLM, LM Studio or LiteLLM.
type OpenAIConfig struct {
	// BaseURL is the API root, ending in /v1 for most servers, for example http://localhost:11434/v1.
	BaseURL string
	// APIKey is sent as a bearer token when set; local servers often need none.
	APIKey string
	// Model is the model name the server knows, for example gpt-oss:20b.
	Model string
	// MaxOutputTokens bounds one reply. Zero means DefaultMaxOutputTokens.
	MaxOutputTokens int64
	// Effort is low, medium or high, sent as reasoning_effort to models that reason. Empty sends none.
	Effort string
	// Connection names the connection among those of this Marmot. What a provider needs back goes to no other.
	Connection string
	// HTTPClient makes the requests. Nil means the shared one, which has no timeout of its own since every call carries modelRequestTimeout, and which refuses link-local and metadata addresses and redirects to another server.
	HTTPClient *http.Client
}

type openAIModel struct {
	cfg      OpenAIConfig
	endpoint string
	// api names what is spoken there, in errors
	api       string
	maxOutput int64
	client    *http.Client
	// deepSeek is set at DeepSeek's own address. It answers a request with tools only when all it thought before is in it, so there the reasoning is part of the history.
	deepSeek bool
}

// NewOpenAIModel returns a ChatModel backed by an OpenAI-compatible chat completions API, or by the Responses API at OpenAI's own address, where the newest models take tools through nothing else. Nothing is read from the environment.
func NewOpenAIModel(cfg OpenAIConfig) (ChatModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("a model is required")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, errors.New("a base URL starting with http:// or https:// is required")
	}
	switch cfg.Effort {
	case "", "low", "medium", "high":
	default:
		return nil, fmt.Errorf("unknown effort %q", cfg.Effort)
	}
	maxOutput := cfg.MaxOutputTokens
	if maxOutput <= 0 {
		maxOutput = int64(DefaultReplyTokens(base))
	}
	client := cfg.HTTPClient
	if client == nil {
		client = modelHTTPClient()
	}
	m := &openAIModel{cfg: cfg, endpoint: base + "/chat/completions", api: "chat completions api", maxOutput: maxOutput, client: client, deepSeek: ownDeepSeek(base)}
	if ownOpenAI(base) {
		m.endpoint, m.api = base+"/responses", "responses api"
		return &responsesModel{m}, nil
	}
	return m, nil
}

func (m *openAIModel) Name() string { return m.cfg.Model }

func (m *openAIModel) Start(system string, tools []ToolDef) Conversation {
	c, _ := m.Chat(uuid.NewString(), system, tools, nil) //nolint:errcheck // with no history there is nothing that can fail
	return c
}

func (m *openAIModel) Chat(scope, system string, tools []ToolDef, history json.RawMessage) (Chat, error) {
	if strings.TrimSpace(scope) == "" {
		return nil, errors.New("a conversation needs a scope")
	}
	system, tools = PlainMarkers(system), plainTools(tools)
	c := &openAIConversation{model: m, system: system, scope: scope}
	if trimmed := bytes.TrimSpace(history); len(trimmed) > 0 {
		if trimmed[0] != '{' {
			return nil, ErrForeignHistory
		}
		var stored openAIHistory
		if err := json.Unmarshal(trimmed, &stored); err != nil {
			return nil, fmt.Errorf("reading the conversation's history: %w", err)
		}
		if stored.Protocol != openAIHistoryProtocol {
			return nil, ErrForeignHistory
		}
		c.messages = stored.Messages
		if !m.deepSeek {
			// What DeepSeek thought is for DeepSeek alone
			for i := range c.messages {
				c.messages[i].Reasoned = ""
			}
		}
		if stored.From != m.origin() {
			c.messages, _ = bareMessages(c.messages)
		}
		// A history kept before arguments were made an object is brought up to that rule, or its conversation could never go on
		for _, m := range c.messages {
			for i := range m.ToolCalls {
				f := &m.ToolCalls[i].Function
				f.Arguments = string(objectInput(json.RawMessage(f.Arguments)))
			}
		}
	}
	for _, t := range tools {
		params := map[string]any{"type": "object", "properties": t.Schema}
		if t.Schema == nil {
			params["properties"] = map[string]any{}
		}
		if len(t.Required) > 0 {
			params["required"] = t.Required
		}
		c.tools = append(c.tools, openAITool{Type: "function", Function: openAIFunction{Name: t.Name, Description: t.Description, Parameters: params}})
		c.names = append(c.names, t.Name)
	}
	return c, nil
}

// Seed implements SeededModel.
func (m *openAIModel) Seed(scope, system string, tools []ToolDef, past []Exchange) (Chat, error) {
	chat, err := m.Chat(scope, system, tools, nil)
	if err != nil {
		return nil, err
	}
	c := chat.(*openAIConversation) //nolint:errcheck,forcetypeassert // Chat returns nothing else
	past, c.seed, err = seedPast(past, c.names)
	if err != nil {
		return nil, fmt.Errorf("seeding the conversation: %w", err)
	}
	for _, e := range past {
		if c.messages, err = c.append(e.Turn); err != nil {
			return nil, fmt.Errorf("seeding the conversation: %w", err)
		}
		reply := openAIMessage{Role: "assistant"}
		if text := e.Reply.Text; text != "" {
			reply.Content = &text
		}
		for _, call := range e.Reply.Calls {
			reply.ToolCalls = append(reply.ToolCalls, openAIToolCall{ID: call.ID, Type: "function", Function: openAIFunctionCall{Name: call.Name, Arguments: string(call.Input)}})
		}
		c.messages = append(c.messages, reply)
	}
	return c, nil
}

type openAIHistory struct {
	Protocol string `json:"protocol"`
	// From is the connection the messages' carried fields came from (openAIModel.origin).
	From     string          `json:"from,omitempty"`
	Messages []openAIMessage `json:"messages"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    *string          `json:"content"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	// IsError is kept in the stored history only, so TrimResults can report it; it is never sent.
	IsError bool `json:"is_error,omitempty"`
	// Reasoned is what DeepSeek thought before this reply. It is stored and goes back to DeepSeek only, and is never shown or logged. It can repeat a result that TrimResults has since cut, and it cannot be cut itself, or DeepSeek refuses the rest.
	Reasoned string `json:"reasoning_content,omitempty"`
	// thought is the reasoning a reply came with in a field its server takes back. It is held in memory only: never stored, shown or logged, and never sent to another model.
	thought thought
	carried
}

// thought is a model's reasoning and the field it came in, which is the one it goes back in.
type thought struct {
	text string
	// content says the field was reasoning_content and not reasoning
	content bool
}

// thoughtIn is the reasoning in a piece of a reply that its server takes back, in the field it came in. What came in reasoning_content goes back only to llama.cpp's server, which reads it there: DeepSeek has a rule of its own (see Reasoned), and others that use that field ignore or refuse it.
func (c *openAIConversation) thoughtIn(resp *http.Response, m openAIChoiceMessage) thought {
	if c.model.deepSeek || m.Reasoning == "" && resp.Header.Get("Server") == llamaServer {
		return thought{text: m.ReasoningContent, content: true}
	}
	return thought{text: m.Reasoning}
}

// llamaServer is how llama.cpp's server names itself in the Server header of every answer.
const llamaServer = "llama.cpp"

// wire is the message as the API takes it, without the fields only the stored history keeps.
func (m openAIMessage) wire() openAIWireMessage {
	m.IsError = false
	return openAIWireMessage{openAIMessage: m, ReasoningContent: m.Reasoned}
}

// openAIWireMessage is a message as it is sent.
type openAIWireMessage struct {
	openAIMessage
	// Reasoning is the model's own, sent back to it (see withThoughts and Reasoned).
	Reasoning        string `json:"reasoning,omitempty"`
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type plainWireMessage openAIWireMessage

// MarshalJSON writes a message whose content came in parts with those as its content.
func (m openAIWireMessage) MarshalJSON() ([]byte, error) {
	parts := m.Parts
	m.Parts = nil
	if len(parts) == 0 {
		return json.Marshal(plainWireMessage(m))
	}
	return json.Marshal(struct {
		plainWireMessage
		Content []json.RawMessage `json:"content"`
	}{plainWireMessage(m), parts})
}

type openAIToolCall struct {
	// Index orders the parts of a streamed call; it is never sent.
	Index    *int               `json:"index,omitempty"`
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function openAIFunctionCall `json:"function"`
	// Extra is what the provider put on the call beside these, by field.
	Extra map[string]json.RawMessage `json:"-"`
}

type openAIFunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string         `json:"type"`
	Function openAIFunction `json:"function"`
}

type openAIFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type openAIRequest struct {
	Model           string              `json:"model"`
	Messages        []openAIWireMessage `json:"messages"`
	Tools           []openAITool        `json:"tools,omitempty"`
	MaxTokens       int64               `json:"max_tokens,omitempty"`
	ReasoningEffort string              `json:"reasoning_effort,omitempty"`
	Thinking        *deepSeekThinking   `json:"thinking,omitempty"`
	Stream          bool                `json:"stream,omitempty"`
	StreamOptions   *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
}

// deepSeekThinking turns DeepSeek's thinking off or on.
type deepSeekThinking struct {
	Type string `json:"type"`
}

type openAIUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
		// CacheWriteTokens is what the provider charges as written to its cache; servers that charge nothing extra for a write leave it out.
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
}

type openAIChoiceMessage struct {
	Content          openAIContent    `json:"content"`
	ToolCalls        []openAIToolCall `json:"tool_calls"`
	ExtraContent     json.RawMessage  `json:"extra_content"`
	ReasoningDetails json.RawMessage  `json:"reasoning_details"`
	// Reasoning arrives as reasoning_content (llama.cpp, DeepSeek, older vLLM) or reasoning (Ollama, OpenRouter, vLLM); it is never part of the answer. What is sent back is for thoughtIn to say.
	ReasoningContent string `json:"reasoning_content"`
	Reasoning        string `json:"reasoning"`
}

type openAIResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message      openAIChoiceMessage `json:"message"`
		Delta        openAIChoiceMessage `json:"delta"`
		FinishReason *string             `json:"finish_reason"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
	// Error is sent in place of a chunk by a server that fails once its reply has begun.
	Error json.RawMessage `json:"error"`
}

// failed reports whether r is an error and no part of a reply.
func (r openAIResponse) failed() bool {
	switch string(bytes.TrimSpace(r.Error)) {
	case "", "null", "{}", `""`, "false":
		return false
	}
	return true
}

// tokens is u as a Reply has it, empty when the server did not say.
func (u *openAIUsage) tokens() TokenUsage {
	if u == nil {
		return TokenUsage{}
	}
	t := TokenUsage{Input: u.PromptTokens, Output: u.CompletionTokens}
	if u.PromptTokensDetails != nil {
		// Both are already part of prompt_tokens
		t.CacheRead, t.CacheWrite = u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.CacheWriteTokens
	}
	return t
}

// brokeOff is reported, an error sent in place of the rest of a reply. The answer had begun, so its status said nothing was wrong.
func (m *openAIModel) brokeOff(status int, reported json.RawMessage, usage TokenUsage) error {
	body, _ := json.Marshal(map[string]json.RawMessage{"error": reported}) //nolint:errcheck // it was read as JSON
	detail := errorDetail(bytes.NewReader(body), m.cfg.APIKey)
	broken := newStatusError(m.api, status, "", detail, nil)
	broken.text = m.api + ": the reply broke off: " + detail
	broken.overflow = contextOverflow(body, detail)
	return &brokeOff{usage: usage, lasting: broken.overflow || lastingError(body), err: broken}
}

type openAIConversation struct {
	// seed is set until the server has taken a history another model began
	seed   *seeding
	model  *openAIModel
	system string
	// scope is unique to this conversation and leads the system prompt, so a prompt cache shared between conversations never matches across them.
	scope    string
	tools    []openAITool
	names    []string
	messages []openAIMessage
	// refusesThoughts is set once the server has answered only when it was not sent its model's reasoning back.
	refusesThoughts bool
}

func (c *openAIConversation) History() (json.RawMessage, error) {
	raw, err := json.Marshal(openAIHistory{Protocol: openAIHistoryProtocol, From: c.model.origin(), Messages: c.messages})
	if err != nil {
		return nil, fmt.Errorf("writing the conversation's history: %w", err)
	}
	return raw, nil
}

func (c *openAIConversation) TrimResults(trim func(PastResult) (string, bool)) {
	tools := map[string]string{}
	for _, m := range c.messages {
		for _, call := range m.ToolCalls {
			tools[call.ID] = call.Function.Name
		}
	}
	age := 0
	inGroup := false
	withheld := len(c.messages)
	for i := len(c.messages) - 1; i >= 0; i-- {
		m := &c.messages[i]
		if m.Role != "tool" {
			if inGroup {
				age++
				inGroup = false
			}
			continue
		}
		inGroup = true
		content := ""
		if m.Content != nil {
			content = *m.Content
		}
		if next, change := trim(PastResult{CallID: m.ToolCallID, Tool: tools[m.ToolCallID], Content: content, IsError: m.IsError, Age: age}); change {
			m.Content = &next
			if next == Withheld {
				withheld = i
			}
		}
	}
	kept, _ := bareMessages(c.messages[withheld:])
	c.messages = append(slices.Clone(c.messages[:withheld]), kept...)
}

// next is the history with turn appended, not yet kept.
func (c *openAIConversation) next(turn Turn) ([]openAIMessage, error) {
	if c.seed != nil {
		var err error
		if turn, err = c.seed.answer(turn); err != nil {
			return nil, err
		}
	}
	return c.append(turn)
}

// append is the history with turn appended as it stands.
func (c *openAIConversation) append(turn Turn) ([]openAIMessage, error) {
	turn = plainTurn(turn)
	if len(turn.Results) == 0 && turn.Text == "" {
		return nil, errors.New("empty turn")
	}
	messages := make([]openAIMessage, 0, len(c.messages)+len(turn.Results)+1)
	messages = append(messages, c.messages...)
	for _, r := range turn.Results {
		content := r.Content
		messages = append(messages, openAIMessage{Role: "tool", Content: &content, ToolCallID: r.CallID, IsError: r.IsError})
	}
	if turn.Text != "" {
		text := turn.Text
		messages = append(messages, openAIMessage{Role: "user", Content: &text})
	}
	return openAIAnswered(messages), nil
}

func (c *openAIConversation) request(messages []openAIMessage, stream bool) openAIRequest {
	system := "Conversation " + c.scope + ".\n\n" + c.system
	wire := make([]openAIWireMessage, 0, len(messages)+1)
	wire = append(wire, openAIMessage{Role: "system", Content: &system}.wire())
	for _, m := range messages {
		wire = append(wire, m.wire())
	}
	req := openAIRequest{
		Model:           c.model.cfg.Model,
		Messages:        c.model.asDocumented(wire),
		Tools:           c.tools,
		MaxTokens:       c.model.maxOutput,
		ReasoningEffort: c.model.cfg.Effort,
		Stream:          stream,
	}
	// A reply without its reasoning, such as one another model gave, is refused while DeepSeek thinks
	if c.model.deepSeek && len(c.tools) > 0 && slices.ContainsFunc(messages, func(m openAIMessage) bool { return m.Role == "assistant" && m.Reasoned == "" }) {
		req.Thinking = &deepSeekThinking{Type: "disabled"}
	}
	// Mistral's specification has no such field and allows no other, and sends the count unasked
	if stream && !ownHost(c.model.endpoint, mistralHost) {
		req.StreamOptions = &struct {
			IncludeUsage bool `json:"include_usage"`
		}{IncludeUsage: true}
	}
	return req
}

// withThoughts puts the model's reasoning back on its messages in the run of tool calls that is open, and reports whether there was any. gpt-oss answers better with it, and Ollama gives it to the model only after the last message of a user, so none is sent from before that. What the harness says during a run is such a message too.
//
// It takes at most half of what is left free for a reply, the oldest going first, since whoever fits a conversation to the model's window goes by History, which does not hold it.
func (c *openAIConversation) withThoughts(req openAIRequest, messages []openAIMessage) (openAIRequest, bool) {
	wire := slices.Clone(req.Messages)
	added := false
	left := c.model.maxOutput / 2 * 7 / 2
	for i := len(messages) - 1; i >= 0 && messages[i].Role != "user"; i-- {
		thought := messages[i].thought
		if left -= int64(utf8.RuneCountInString(thought.text)); left < 0 {
			break
		}
		if thought.text == "" || messages[i].ReasoningDetails != nil {
			continue
		}
		added = true
		// The system prompt comes first
		if thought.content {
			wire[i+1].ReasoningContent = thought.text
		} else {
			wire[i+1].Reasoning = thought.text
		}
	}
	req.Messages = wire
	return req, added
}

// ask sends messages, with the model's reasoning and what else its provider put on them, and returns the request that was answered. One with any of that which the server refuses is sent once more without: servers have no common word for a field they do not take, and one that is too long may fit then.
func (c *openAIConversation) ask(ctx context.Context, messages []openAIMessage, stream bool) (openAIRequest, *http.Response, error) {
	bare, more := bareMessages(messages)
	plain := c.request(bare, stream)
	req, thoughts := plain, false
	if !c.refusesThoughts {
		if more {
			req = c.request(messages, stream)
		}
		req, thoughts = c.withThoughts(req, messages)
	}
	resp, err := c.model.post(ctx, req)
	if (thoughts || more && !c.refusesThoughts) && (refusesRequest(err) || failsOnReasoning(err, req)) {
		req = plain
		if resp, err = c.model.post(ctx, req); err == nil {
			c.refusesThoughts = true
			log.Info().Str("model", c.model.cfg.Model).Msg("The model's server refused a request that held the model's reasoning or signatures and took it without, so this conversation sends none back")
		}
	}
	if err != nil {
		return req, nil, c.failed(err)
	}
	return req, resp, nil
}

// refusesRequest reports whether err is a server finding a request malformed or too long.
func refusesRequest(err error) bool {
	var status *StatusError
	if !errors.As(err, &status) || UnreadableCall(err) {
		return false
	}
	return status.StatusCode == http.StatusBadRequest || status.StatusCode == http.StatusUnprocessableEntity || errors.Is(err, ErrContextOverflow)
}

// failsOnReasoning reports whether err can be llama.cpp's server refusing the reasoning in req: a chat template that turns a message down makes it answer 500, not 400.
func failsOnReasoning(err error, req openAIRequest) bool {
	var status *StatusError
	return errors.As(err, &status) && status.StatusCode == http.StatusInternalServerError &&
		slices.ContainsFunc(req.Messages, func(m openAIWireMessage) bool { return m.ReasoningContent != "" })
}

// answeredBy is the model a reply says it is from. llama.cpp's server calls it by its own name, whatever was asked for.
func answeredBy(resp *http.Response, model string) string {
	if resp.Header.Get("Server") == llamaServer {
		return llamaName(model)
	}
	return model
}

// sendOnce asks for the reply to turn and keeps both.
func (c *openAIConversation) sendOnce(ctx context.Context, turn Turn) (*Reply, error) {
	messages, err := c.next(turn)
	if err != nil {
		return nil, err
	}
	req, resp, err := c.ask(ctx, messages, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	var out openAIResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxStreamLine)).Decode(&out); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return nil, fmt.Errorf("chat completions api: reading the reply: %w", ErrNotAModelAPI)
		}
		return nil, cutShort(fmt.Errorf("chat completions api: reading the reply: %w", err), TokenUsage{})
	}
	if len(out.Choices) == 0 && out.failed() {
		return nil, c.model.brokeOff(resp.StatusCode, out.Error, out.Usage.tokens())
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("chat completions api: the reply has no choices: %w", ErrNotAModelAPI)
	}
	choice := out.Choices[0]
	finish := ""
	if choice.FinishReason != nil {
		finish = *choice.FinishReason
	}
	said := choice.Message
	brought := carried{Parts: said.Content.parts, ExtraContent: given(said.ExtraContent), ReasoningDetails: given(said.ReasoningDetails)}
	reply := c.keep(messages, answeredBy(resp, out.Model), said.Content.text, c.thoughtIn(resp, said), brought, said.ToolCalls, finish, out.Usage)
	reply.CutFrom = c.model.cutFrom(req, reply.Usage.Input)
	return reply, nil
}

// streamOnce is sendOnce, calling onText with the text as it arrives.
func (c *openAIConversation) streamOnce(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	messages, err := c.next(turn)
	if err != nil {
		return nil, err
	}
	req, resp, err := c.ask(ctx, messages, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below

	var (
		text      strings.Builder
		reasoned  strings.Builder
		parts     streamedParts
		inContent bool
		calls     []openAIToolCall
		finish    string
		model     string
		usage     *openAIUsage
	)
	done := false
	var visible ReasoningFilter
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxStreamLine)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			done = true
			break
		}
		var chunk openAIResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil, cutShort(fmt.Errorf("chat completions api: reading the streamed reply: %w", err), usage.tokens())
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
		if chunk.failed() {
			return nil, c.model.brokeOff(resp.StatusCode, chunk.Error, usage.tokens())
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if len(chunk.Choices) == 0 {
			// The count for the whole reply comes after its end
			done = done || chunk.Usage != nil
			continue
		}
		done = false
		choice := chunk.Choices[0]
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			finish = *choice.FinishReason
		}
		if part := c.thoughtIn(resp, choice.Delta); part.text != "" {
			reasoned.WriteString(part.text)
			inContent = part.content
		}
		if err := parts.add(choice.Delta); err != nil {
			return nil, cutShort(fmt.Errorf("chat completions api: reading the streamed reply: %w", err), usage.tokens())
		}
		if d := choice.Delta.Content.text; d != "" {
			text.WriteString(d)
			if onText != nil {
				if s := visible.Write(d); s != "" {
					onText(s)
				}
			}
		}
		calls = mergeCallDeltas(calls, choice.Delta.ToolCalls)
	}
	// Once the server has said how the reply ended, what is cut off is at most its count of tokens
	if err := scanner.Err(); err != nil && (finish == "" || ctx.Err() != nil) {
		return nil, cutShort(fmt.Errorf("chat completions api: reading the streamed reply: %w", err), usage.tokens())
	}
	if !done && finish == "" {
		return nil, cutShort(fmt.Errorf("chat completions api: %w", errNoEnd), usage.tokens())
	}
	if rest, _ := visible.Close(); rest != "" && onText != nil {
		onText(rest)
	}
	reply := c.keep(messages, answeredBy(resp, model), text.String(), thought{reasoned.String(), inContent}, parts.carried(), calls, finish, usage)
	reply.CutFrom = c.model.cutFrom(req, reply.Usage.Input)
	return reply, nil
}

// smallestWindow is the smallest context window a server gives a model by default, Ollama's, so no shorter request is cut.
const smallestWindow = 4096

// cutLogged holds the servers and models whose cut requests were logged, since a model is built anew for every conversation.
var cutLogged sync.Map

// cutFrom is Reply.CutFrom for a request of which the server counted so many tokens, and logs the first of each server and model.
func (m *openAIModel) cutFrom(req openAIRequest, counted int64) int64 {
	sent := req.estimate()
	if counted <= 0 || sent <= smallestWindow || counted*2 >= sent {
		return 0
	}
	if _, told := cutLogged.LoadOrStore(m.endpoint+" "+m.cfg.Model, true); !told {
		server := ""
		if u, err := url.Parse(m.endpoint); err == nil {
			server = u.Host
		}
		log.Warn().Str("server", server).Str("model", m.cfg.Model).Int64("counted", counted).Int64("sent_about", sent).Msg("The model's server read far less than it was sent, so its context window is probably too small and it dropped the oldest messages")
	}
	return sent
}

// estimate is about how many tokens the request takes, erring low. It counts letters and not bytes, and half of the tools, as Ollama's template for gpt-oss writes their schemas in under half of what the JSON takes.
func (r openAIRequest) estimate() int64 {
	n := 0
	if tools, err := json.Marshal(r.Tools); err == nil {
		n = utf8.RuneCount(tools) / 2
	}
	for _, m := range r.Messages {
		if m.Content != nil {
			n += utf8.RuneCountInString(*m.Content)
		}
		n += utf8.RuneCountInString(m.Reasoning) + utf8.RuneCountInString(m.ReasoningContent)
		for _, call := range m.ToolCalls {
			n += utf8.RuneCountInString(call.Function.Name + call.Function.Arguments)
		}
	}
	return int64(n) * 2 / 7
}

// failed is what a call that failed with err returns.
func (c *openAIConversation) failed(err error) error {
	if c.seed != nil {
		return c.seed.refused(err)
	}
	return err
}

// mergeCallDeltas adds the parts of tool calls in one streamed chunk to those already read. A part names its call by index; servers that leave the index out send each call whole, so a part with no index and a new id starts a call of its own. So does a named one with a new id under an index already taken, since some servers give all calls the same.
func mergeCallDeltas(calls []openAIToolCall, deltas []openAIToolCall) []openAIToolCall {
	for _, d := range deltas {
		i := -1
		switch {
		case d.Index != nil:
			for j := len(calls) - 1; j >= 0; j-- {
				if calls[j].Index != nil && *calls[j].Index == *d.Index {
					i = j
					break
				}
			}
			if i >= 0 && d.Function.Name != "" && d.ID != "" && calls[i].ID != "" && d.ID != calls[i].ID {
				i = -1
			}
		case d.ID == "" && len(calls) > 0:
			i = len(calls) - 1
		}
		if i < 0 {
			calls = append(calls, d)
			continue
		}
		if d.ID != "" {
			calls[i].ID = d.ID
		}
		calls[i].Function.Name += d.Function.Name
		calls[i].Function.Arguments += d.Function.Arguments
		if len(d.Extra) > 0 {
			if calls[i].Extra == nil {
				calls[i].Extra = map[string]json.RawMessage{}
			}
			maps.Copy(calls[i].Extra, d.Extra)
		}
	}
	return calls
}

// keep adds an answered turn and its reply to the history and builds the Reply. Reasoning written into content is not kept: replayed there, it leads models such as gpt-oss to write their next reasoning into the answer. reasoned, which came in a field of its own, is kept beside a call, for the requests that go on from it, and so are reasoning_details. The rest of brought is kept with any reply.
func (c *openAIConversation) keep(messages []openAIMessage, model, content string, reasoned thought, brought carried, raw []openAIToolCall, finish string, usage *openAIUsage) *Reply {
	answer, unclosed := StripReasoning(content)
	if unclosed {
		log.Debug().Str("model", c.model.cfg.Model).Msg("Dropped reasoning the model left unclosed at the end of its reply")
	}
	reply := &Reply{Text: answer, Model: model}
	kept := make([]openAIToolCall, 0, len(raw))
	for _, call := range raw {
		id := call.ID
		if id == "" {
			id = "call_" + uuid.NewString()
		}
		name := toolName(call.Function.Name, c.names)
		input := callInput(call.Function.Arguments)
		reply.Calls = append(reply.Calls, ToolCall{ID: id, Name: name, Input: input})
		kept = append(kept, openAIToolCall{ID: id, Type: "function", Function: openAIFunctionCall{Name: name, Arguments: string(objectInput(input))}, Extra: call.Extra})
	}
	if len(kept) == 0 {
		brought.ReasoningDetails = nil
	}
	assistant := openAIMessage{Role: "assistant", ToolCalls: kept, carried: brought}
	if answer != "" || len(kept) == 0 {
		assistant.Content = &answer
	}
	if c.model.deepSeek {
		assistant.Reasoned = PlainMarkers(Scrub(reasoned.text))
	} else if len(kept) > 0 && strings.TrimSpace(reasoned.text) != "" {
		assistant.thought = thought{PlainMarkers(Scrub(reasoned.text)), reasoned.content}
	}
	c.seed = nil
	c.messages = bounded(append(messages, assistant)) // messages is c.messages plus this turn, kept only now that it was answered
	if c.refusesThoughts {
		c.messages, _ = bareMessages(c.messages)
	}

	reply.Usage = usage.tokens()
	switch finish {
	case "stop", "":
		reply.Stop = StopEnd
		if len(reply.Calls) > 0 {
			reply.Stop = StopToolUse
		}
	case "tool_calls", "function_call":
		reply.Stop = StopToolUse
	case "length":
		reply.Stop = StopMaxTokens
	case "content_filter":
		reply.Stop = StopRefusal
		reply.Detail = finish
	default:
		reply.Stop = StopOther
		reply.Detail = finish
	}
	return reply
}

// callInput is a tool call's arguments as JSON. Empty arguments are an empty object; arguments that are not JSON are kept as a JSON string, so the call fails the tool's schema and the model is told why rather than the call being guessed at.
func callInput(arguments string) json.RawMessage {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" {
		return json.RawMessage(`{}`)
	}
	if !json.Valid([]byte(arguments)) {
		quoted, _ := json.Marshal(arguments) //nolint:errcheck // a string always marshals
		return quoted
	}
	return withoutNulls(json.RawMessage(arguments))
}

// objectInput is a call's input as a conversation keeps it: a JSON object, which is all the Messages API and Ollama take, and Ollama refuses every later request that holds anything else. What else a model wrote is kept whole under one key, so the model reading it back sees why the call failed.
func objectInput(input json.RawMessage) json.RawMessage {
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

// post sends one request, retrying after a connection error, a 5xx, a 429 or a 529 as the Anthropic client does, and waiting no longer than the server asks or maxRetryWait allows.
func (m *openAIModel) post(ctx context.Context, body any) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("writing the request: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt <= openRetries(ctx); attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt) * 500 * time.Millisecond
			var busy *RateLimitError
			if errors.As(lastErr, &busy) && busy.RetryAfter > 0 {
				if busy.RetryAfter > maxRetryWait {
					return nil, lastErr
				}
				wait = busy.RetryAfter
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		resp, err := m.once(ctx, payload)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		var status *statusError
		if errors.As(err, &status) && !retryable(status.code) {
			return nil, err
		}
		var redirect *RedirectError
		if ctx.Err() != nil || errors.Is(err, ErrRefusedAddress) || errors.As(err, &redirect) {
			return nil, err
		}
	}
	return nil, lastErr
}

type statusError struct {
	code int
	err  error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func retryable(code int) bool { return code >= 500 || busyStatus(code) }

func (m *openAIModel) once(ctx context.Context, payload []byte) (*http.Response, error) {
	// The timeout covers the whole call, the body included, so it is cancelled only once the caller has read the body.
	callCtx, cancel := context.WithTimeout(ctx, modelRequestTimeout)
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, m.endpoint, bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if m.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.cfg.APIKey)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%s: %w", m.api, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer cancel()
		defer resp.Body.Close()                                       //nolint:errcheck // only the error message is read
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)) //nolint:errcheck // a short read still says something
		detail := errorDetail(bytes.NewReader(raw), m.cfg.APIKey)
		wrapped := newStatusError(m.api, resp.StatusCode, "", detail, nil)
		if busyStatus(resp.StatusCode) {
			busy := &RateLimitError{StatusCode: resp.StatusCode, Err: wrapped}
			busy.RetryAfter, _ = suggestedWait(resp.Header, time.Now())
			return nil, &statusError{code: resp.StatusCode, err: busy}
		}
		wrapped.overflow = contextOverflow(raw, detail)
		wrapped.unreadableReasoning = bytes.Contains(raw, []byte(`"invalid_encrypted_content"`))
		return nil, &statusError{code: resp.StatusCode, err: wrapped}
	}
	resp.Body = cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

var (
	webPage = regexp.MustCompile(`(?i)^\s*(<!--.*?-->\s*)*<(!doctype|html|head|body|\?xml|h1|center|p|div)\b`)
	title   = regexp.MustCompile(`(?is)<title[^>]*>([^<]*)</title>`)
)

// pageTitle is s, or only the title when s is a web page, which proxies and gateways answer errors with. A page without one says nothing.
func pageTitle(s string) string {
	if !webPage.MatchString(s) {
		return s
	}
	if t := title.FindStringSubmatch(s); t != nil {
		return html.UnescapeString(t[1])
	}
	return ""
}

// errorDetail is the message in an error reply, as the OpenAI API and most compatible servers write it ({"error": {"message": ...}} or {"error": "..."}), cut to maxErrorDetail with invisible characters and key, the API key, dropped.
func errorDetail(body io.Reader, key string) string {
	raw, _ := io.ReadAll(io.LimitReader(body, maxErrorBody)) //nolint:errcheck // a short read still says something
	var parsed struct {
		Error json.RawMessage `json:"error"`
	}
	detail := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &parsed) == nil && len(parsed.Error) > 0 {
		var obj struct {
			Message string `json:"message"`
		}
		var s string
		switch {
		case json.Unmarshal(parsed.Error, &obj) == nil && obj.Message != "":
			detail = obj.Message
		case json.Unmarshal(parsed.Error, &s) == nil && s != "":
			detail = s
		}
	}
	// The key goes before the cut, which could leave the start of it
	detail = withoutKey(Scrub(strings.Join(strings.Fields(pageTitle(detail)), " ")), key)
	if r := []rune(detail); len(r) > maxErrorDetail {
		detail = string(r[:maxErrorDetail]) + "…"
	}
	if detail == "" {
		detail = "no message"
	}
	return detail
}
