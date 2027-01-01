package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// DefaultMaxOutputTokens bounds one model reply when the configuration
// does not.
const DefaultMaxOutputTokens = 8000

// modelRequestTimeout bounds one call to the model, retries not included.
const modelRequestTimeout = 5 * time.Minute

// modelMaxRetries is how often a failed call is sent again: after a
// connection error, a 5xx, a 429 or a 529.
const modelMaxRetries = 2

// AnthropicConfig configures the Claude model the agent runs on.
type AnthropicConfig struct {
	APIKey string
	// AuthTokenFile is a file holding a bearer token, used instead of an
	// API key, as for an LLM gateway that trusts a projected Kubernetes
	// service account token. It is read on every request, so a token the
	// kubelet rotates is picked up without a restart.
	AuthTokenFile string
	// Federation, when any of it is set, signs in with a workload identity
	// instead of a key. It goes to Anthropic's own API only.
	Federation FederationConfig
	// Model is the model ID, for example claude-opus-5-5.
	Model string
	// BaseURL overrides the API endpoint. Empty means the public API.
	BaseURL string
	// MaxOutputTokens bounds one reply. Zero means DefaultMaxOutputTokens.
	MaxOutputTokens int64
	// Effort is low, medium, high, xhigh or max. Empty leaves the model's
	// own default.
	Effort string
}

type anthropicModel struct {
	client    anthropic.Client
	model     string
	maxOutput int64
	effort    anthropic.OutputConfigEffort
	// apiKey is kept only to take it out of the server's error messages
	apiKey string
}

// NewAnthropicModel returns a Model backed by the Claude Messages API.
// Nothing is read from the environment: the configuration is all there
// is. opts are added to every request.
func NewAnthropicModel(cfg AnthropicConfig, opts ...option.RequestOption) (ChatModel, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("a model is required")
	}
	base := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithHTTPClient(modelHTTPClient()),
		option.WithRequestTimeout(modelRequestTimeout),
		option.WithMaxRetries(modelMaxRetries),
		option.WithMiddleware(capRetryWait),
	}
	fed := cfg.Federation
	set := 0
	for _, ok := range []bool{cfg.APIKey != "", cfg.AuthTokenFile != "", fed != (FederationConfig{})} {
		if ok {
			set++
		}
	}
	if set > 1 {
		return nil, errors.New("set one of an API key, an auth token file or federation, not several")
	}
	switch {
	case fed != (FederationConfig{}):
		if fed.IdentityTokenFile == "" || fed.RuleID == "" || fed.OrganizationID == "" {
			return nil, errors.New("federation needs an identity token file, a federation rule ID and an organization ID")
		}
		if !AnthropicsOwn(cfg.BaseURL) {
			return nil, errors.New("federation goes to Anthropic's own API only, not to another base URL")
		}
		cfg.BaseURL = anthropicAPI
		base = append(base, option.WithHTTPClient(federationHTTPClient()))
		// Last, because it signs in with the client set before it
		opts = append(slices.Clone(opts), option.WithMiddleware(joinSignIn), signIn(fed))
	case cfg.APIKey != "":
		base = append(base, option.WithAPIKey(cfg.APIKey))
	case cfg.AuthTokenFile != "":
		base = append(base, option.WithMiddleware(tokenFileAuth(cfg.AuthTokenFile)))
	}
	if cfg.BaseURL != "" {
		base = append(base, option.WithBaseURL(cfg.BaseURL))
	}
	maxOutput := cfg.MaxOutputTokens
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutputTokens
	}
	switch anthropic.OutputConfigEffort(cfg.Effort) {
	case "", anthropic.OutputConfigEffortLow, anthropic.OutputConfigEffortMedium, anthropic.OutputConfigEffortHigh,
		anthropic.OutputConfigEffortXhigh, anthropic.OutputConfigEffortMax:
	default:
		return nil, fmt.Errorf("unknown effort %q", cfg.Effort)
	}
	return &anthropicModel{
		client:    anthropic.NewClient(append(base, opts...)...),
		model:     cfg.Model,
		maxOutput: maxOutput,
		effort:    anthropic.OutputConfigEffort(cfg.Effort),
		apiKey:    cfg.APIKey,
	}, nil
}

// tokenFileAuth sets the bearer token read from path on each request. A
// request is not sent without one.
func tokenFileAuth(path string) option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is operator configuration
		if err != nil {
			return nil, fmt.Errorf("reading the auth token: %w", err)
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			return nil, errors.New("the auth token file is empty")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Del("X-Api-Key")
		return next(req)
	}
}

func (m *anthropicModel) Name() string { return m.model }

func (m *anthropicModel) Start(system string, tools []ToolDef) Conversation {
	c, _ := m.Chat(uuid.NewString(), system, tools, nil) //nolint:errcheck // with no history there is nothing that can fail
	return c
}

func (m *anthropicModel) Chat(scope, system string, tools []ToolDef, history json.RawMessage) (Chat, error) {
	if strings.TrimSpace(scope) == "" {
		return nil, errors.New("a conversation needs a scope")
	}
	system, tools = PlainMarkers(system), plainTools(tools)
	c := &anthropicConversation{model: m, system: system, scope: scope}
	if trimmed := bytes.TrimSpace(history); len(trimmed) > 0 {
		if trimmed[0] != '[' {
			return nil, ErrForeignHistory
		}
		if err := json.Unmarshal(trimmed, &c.messages); err != nil {
			return nil, fmt.Errorf("reading the conversation's history: %w", err)
		}
	}
	for _, t := range tools {
		tool := anthropic.ToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: t.Schema, Required: t.Required},
		}
		c.tools = append(c.tools, anthropic.ToolUnionParam{OfTool: &tool})
		c.names = append(c.names, t.Name)
	}
	// A history kept before a rule in replayable was added is brought up to it, or its conversation could never go on
	for i := range c.messages {
		c.messages[i] = replayable(c.messages[i], c.names)
	}
	// The system prompt or a tool may have changed since it was stored, which makes the thinking invalid (see withoutThinking). Only that of an open run of calls has to go back
	c.messages = withoutThinking(c.messages, 0, openRun(c.messages))
	return c, nil
}

// Seed implements SeededModel.
func (m *anthropicModel) Seed(scope, system string, tools []ToolDef, past []Exchange) (Chat, error) {
	chat, err := m.Chat(scope, system, tools, nil)
	if err != nil {
		return nil, err
	}
	c := chat.(*anthropicConversation) //nolint:errcheck,forcetypeassert // Chat returns nothing else
	past, c.seed, err = seedPast(past, c.names)
	if err != nil {
		return nil, fmt.Errorf("seeding the conversation: %w", err)
	}
	for _, e := range past {
		if c.messages, err = c.append(e.Turn); err != nil {
			return nil, fmt.Errorf("seeding the conversation: %w", err)
		}
		var blocks []anthropic.ContentBlockParamUnion
		if e.Reply.Text != "" {
			blocks = append(blocks, anthropic.NewTextBlock(e.Reply.Text))
		}
		for _, call := range e.Reply.Calls {
			blocks = append(blocks, anthropic.NewToolUseBlock(call.ID, call.Input, call.Name))
		}
		c.messages = append(c.messages, anthropic.NewAssistantMessage(blocks...))
	}
	return c, nil
}

type anthropicConversation struct {
	// seed is set until the server has taken a history another model began
	seed   *seeding
	model  *anthropicModel
	system string
	// scope is unique to this conversation and leads the system prompt.
	// A prompt cache is shared by every caller on one account (on Bedrock,
	// every instance on the cluster), and a cache entry is its whole
	// prefix, so no other conversation can read or probe this one's.
	scope string
	tools []anthropic.ToolUnionParam
	// names are the tools offered, which a call's name is read against
	names    []string
	messages []anthropic.MessageParam
}

func (c *anthropicConversation) History() (json.RawMessage, error) {
	raw, err := json.Marshal(c.messages)
	if err != nil {
		return nil, fmt.Errorf("writing the conversation's history: %w", err)
	}
	return raw, nil
}

func (c *anthropicConversation) TrimResults(trim func(PastResult) (string, bool)) {
	tools := map[string]string{}
	for _, m := range c.messages {
		if m.OfAssistant == nil {
			continue
		}
		for _, block := range m.OfAssistant.Content {
			if u := block.OfToolUse; u != nil {
				tools[u.ID] = u.Name
			}
		}
	}
	age, first := 0, len(c.messages)
	for i := len(c.messages) - 1; i >= 0; i-- {
		user := c.messages[i].OfUser
		if user == nil {
			continue
		}
		found := false
		for _, block := range user.Content {
			r := block.OfToolResult
			if r == nil {
				continue
			}
			found = true
			text, ok := resultText(r)
			if !ok {
				continue
			}
			content, change := trim(PastResult{CallID: r.ToolUseID, Tool: tools[r.ToolUseID], Content: text, IsError: r.IsError.Value, Age: age})
			if change && content != text {
				first = i
				r.Content = []anthropic.ToolResultBlockParamContentUnion{{OfText: &anthropic.TextBlockParam{Text: content}}}
			}
		}
		if found {
			age++
		}
	}
	c.messages = withoutThinking(c.messages, first, len(c.messages))
}

// resultText is a tool result's content when it is text only, as every
// result this package sends is.
func resultText(r *anthropic.ToolResultBlockParam) (string, bool) {
	var parts []string
	for _, c := range r.Content {
		if c.OfText == nil {
			return "", false
		}
		parts = append(parts, c.OfText.Text)
	}
	return strings.Join(parts, ""), true
}

// next is the history with turn appended, not yet kept.
func (c *anthropicConversation) next(turn Turn) ([]anthropic.MessageParam, error) {
	if c.seed != nil {
		var err error
		if turn, err = c.seed.answer(turn); err != nil {
			return nil, err
		}
	}
	return c.append(turn)
}

// append is the history with turn appended as it stands.
func (c *anthropicConversation) append(turn Turn) ([]anthropic.MessageParam, error) {
	turn = plainTurn(turn)
	blocks := make([]anthropic.ContentBlockParamUnion, 0, len(turn.Results)+1)
	for _, r := range turn.Results {
		block := anthropic.NewToolResultBlock(r.CallID, r.Content, r.IsError)
		// The SDK leaves is_error out when it is false; it is always sent, so a conversation reads the same as the ones already stored.
		block.OfToolResult.IsError = anthropic.Bool(r.IsError)
		if strings.TrimSpace(r.Content) == "" {
			// A tool that returned nothing is sent with no content, which is how the API documents it, and not as an empty text block
			block.OfToolResult.Content = nil
		}
		blocks = append(blocks, block)
	}
	if turn.Text != "" {
		blocks = append(blocks, anthropic.NewTextBlock(turn.Text))
	}
	if len(blocks) == 0 {
		return nil, errors.New("empty turn")
	}
	messages := make([]anthropic.MessageParam, 0, len(c.messages)+2)
	messages = append(messages, c.messages...)
	return anthropicAnswered(append(messages, anthropic.NewUserMessage(blocks...))), nil
}

func (c *anthropicConversation) params(messages []anthropic.MessageParam) anthropic.MessageNewParams {
	p := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model.model),
		MaxTokens: c.model.maxOutput,
		System: []anthropic.TextBlockParam{
			{Text: "Conversation " + c.scope + "."},
			{Text: c.system, CacheControl: anthropic.NewCacheControlEphemeralParam()},
		},
		Tools:    c.tools,
		Messages: messages,
		// Each turn extends the one before, so the prefix is cached. The
		// breakpoints are the system prompt, for when the messages have
		// changed further back than the API looks, and the last block. Both
		// follow the scope, so no entry is ever written that another
		// conversation could match.
		CacheControl: anthropic.NewCacheControlEphemeralParam(),
	}
	if c.model.effort != "" {
		p.OutputConfig = anthropic.OutputConfigParam{Effort: c.model.effort}
	}
	return p
}

func (c *anthropicConversation) Send(ctx context.Context, turn Turn) (*Reply, error) {
	return askAgain(ctx, c.model.model, turn, nil, func(ctx context.Context, turn Turn, _ func(string)) (*Reply, error) {
		return c.send(turn, func(messages []anthropic.MessageParam) (*anthropic.Message, error) {
			return c.message(ctx, messages)
		})
	})
}

func (c *anthropicConversation) SendStream(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	return askAgain(ctx, c.model.model, turn, onText, func(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
		return c.send(turn, func(messages []anthropic.MessageParam) (*anthropic.Message, error) {
			return c.stream(ctx, messages, onText)
		})
	})
}

// send asks for the reply to turn and keeps both. A request refused for its thinking is sent once more without any: the thinking of an open run of calls is sent back in case it is still valid, and only the server can tell.
func (c *anthropicConversation) send(turn Turn, ask func([]anthropic.MessageParam) (*anthropic.Message, error)) (*Reply, error) {
	messages, err := c.next(turn)
	if err != nil {
		return nil, err
	}
	resp, err := ask(messages)
	if refusesThinking(err) {
		log.Info().Str("model", c.model.model).Msg("The conversation changed since the model's earlier thinking, so it is sent again without it")
		messages = withoutThinking(messages, 0, len(messages))
		resp, err = ask(messages)
	}
	if err != nil {
		return nil, c.failed(err)
	}
	return c.keep(messages, resp), nil
}

// message asks for a reply to messages in one piece.
func (c *anthropicConversation) message(ctx context.Context, messages []anthropic.MessageParam) (*anthropic.Message, error) {
	var opened *http.Response
	resp, err := c.model.client.Messages.New(ctx, c.params(messages), append(openOptions(ctx), option.WithResponseInto(&opened))...)
	switch {
	case err != nil && (opened == nil || opened.StatusCode >= http.StatusBadRequest || notJSON(err)):
		return nil, err //nolint:wrapcheck // send tells it as the API's error
	case err != nil:
		return nil, cutShort(err, TokenUsage{})
	case resp.Type == "error":
		// The client library reads an error sent with status 200 as a message with nothing in it
		body := []byte(resp.RawJSON())
		detail := errorDetail(bytes.NewReader(body), c.model.apiKey)
		failure := newStatusError("messages api", opened.StatusCode, "", detail, nil)
		failure.text = "the reply broke off: " + detail
		failure.overflow = contextOverflow(body, detail)
		return nil, &brokeOff{usage: messageTokens(resp), lasting: failure.overflow || lastingError(body), err: failure}
	}
	return resp, nil
}

// stream asks for a reply to messages, calling onText with its text as it arrives.
func (c *anthropicConversation) stream(ctx context.Context, messages []anthropic.MessageParam, onText func(string)) (*anthropic.Message, error) {
	var opened *http.Response
	stream := c.model.client.Messages.NewStreaming(ctx, c.params(messages), append(openOptions(ctx), option.WithResponseInto(&opened))...)
	defer stream.Close() //nolint:errcheck // the reply is complete or already failed; nothing is left to read
	var resp anthropic.Message
	var visible ReasoningFilter
	inputs := streamedInputs{}
	ended, written := false, 0
	// used is what an unfinished reply used. The server counts what it wrote only at the end, so that is Marmot's own count when it is more
	used := func() TokenUsage {
		t := messageTokens(&resp)
		t.Output = max(t.Output, int64(written*2/7))
		return t
	}
	for stream.Next() {
		event := stream.Current()
		inputs.add(event)
		ended = ended || event.Type == "message_stop"
		written += len(event.Delta.Text) + len(event.Delta.Thinking) + len(event.Delta.PartialJSON)
		if err := resp.Accumulate(event); err != nil {
			return nil, cutShort(fmt.Errorf("reading the streamed reply: %w", err), used())
		}
		if d, ok := event.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if t, ok := d.Delta.AsAny().(anthropic.TextDelta); ok && onText != nil {
				if s := visible.Write(t.Text); s != "" {
					onText(s)
				}
			}
		}
	}
	// Nothing of a reply that has ended is missing
	if err := stream.Err(); err != nil && (!ended || ctx.Err() != nil) {
		if opened == nil || opened.StatusCode >= http.StatusBadRequest {
			return nil, err //nolint:wrapcheck // send tells it as the API's error
		}
		return nil, c.model.brokeOff(err, used())
	}
	if !ended && resp.StopReason == "" {
		return nil, cutShort(errNoEnd, used())
	}
	inputs.restore(&resp)
	// keep logs a section left open; here it only has to be dropped
	if rest, _ := visible.Close(); rest != "" && onText != nil {
		onText(rest)
	}
	return &resp, nil
}

// brokeOff is err, which ended a reply that had begun.
func (m *anthropicModel) brokeOff(err error, used TokenUsage) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return cutShort(err, used)
	}
	body := []byte(apiErr.RawJSON())
	return &brokeOff{usage: used, lasting: contextOverflow(body, errorDetail(bytes.NewReader(body), m.apiKey)) || lastingError(body), err: err}
}

// messageTokens is what resp says it used, cached input included as TokenUsage has it.
func messageTokens(resp *anthropic.Message) TokenUsage {
	return TokenUsage{
		Input:      resp.Usage.InputTokens + resp.Usage.CacheCreationInputTokens + resp.Usage.CacheReadInputTokens,
		Output:     resp.Usage.OutputTokens,
		CacheRead:  resp.Usage.CacheReadInputTokens,
		CacheWrite: resp.Usage.CacheCreationInputTokens,
	}
}

// refusesThinking reports whether err is the Messages API refusing thinking that came after something else than what it is sent after now. The API gives this error no code, and documents these words as the ones to know it by.
func refusesThinking(err error) bool {
	var apiErr *anthropic.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest && strings.Contains(apiErr.RawJSON(), "The block is bound to a different conversation")
}

// withoutThinking is messages with the thinking left out of those from one index up to another. Claude's thinking is bound to all that was sent before it: once the system prompt, a tool or an earlier message is changed, newer models refuse the thinking after the change and others go on from thoughts about what is no longer there. It may be left out from any message to the last, or up to any message, but not from between two that keep theirs.
func withoutThinking(messages []anthropic.MessageParam, from, to int) []anthropic.MessageParam {
	out := slices.Clone(messages)
	for i := from; i < to; i++ {
		a := out[i].OfAssistant
		if a == nil {
			continue
		}
		var kept []anthropic.ContentBlockParamUnion
		for _, block := range a.Content {
			if block.OfThinking == nil && block.OfRedactedThinking == nil {
				kept = append(kept, block)
			}
		}
		if len(kept) == 0 {
			kept = []anthropic.ContentBlockParamUnion{{OfText: &anthropic.TextBlockParam{Text: noReply}}}
		}
		out[i] = anthropic.NewAssistantMessage(kept...)
	}
	return out
}

// openRun is the index of the message that began the run of tool calls still waiting for results at the end of messages, or their number when none is.
func openRun(messages []anthropic.MessageParam) int {
	end := len(messages)
	if end == 0 || messages[end-1].OfAssistant == nil || !slices.ContainsFunc(messages[end-1].OfAssistant.Content, func(b anthropic.ContentBlockParamUnion) bool { return b.OfToolUse != nil }) {
		return end
	}
	for i := end - 1; i > 0; i-- {
		if u := messages[i].OfUser; u != nil && !slices.ContainsFunc(u.Content, func(b anthropic.ContentBlockParamUnion) bool { return b.OfToolResult != nil }) {
			return i
		}
	}
	return 0
}

// noReply stands in the history for a reply that said nothing.
const noReply = "(No reply)"

// replayable is a reply as the history keeps it to send again. Claude's
// thinking is signed and must come back as it was sent. A gateway
// translating another model sends its reasoning as thinking with no
// signature, and an empty text block before it. Sent back, gpt-oss on
// Bedrock writes its later reasoning as text instead, often in an unclosed
// <reasoning> tag that swallows its answer, so neither is kept. An empty
// reply keeps noReply, so the turn still has content: Claude ends a turn
// with no text when it has nothing to add, and the API refuses every later
// request that holds an empty text block. A call's input is kept as an
// object, since a gateway can pass on another model's that is not.
func replayable(m anthropic.MessageParam, names []string) anthropic.MessageParam {
	a := m.OfAssistant
	if a == nil {
		return m
	}
	kept := a.Content[:0]
	for _, block := range a.Content {
		if t := block.OfThinking; t != nil && t.Signature == "" {
			continue
		}
		if t := block.OfText; t != nil && strings.TrimSpace(t.Text) == "" {
			continue
		}
		if u := block.OfToolUse; u != nil {
			u.Name = toolName(u.Name, names)
			if input, err := json.Marshal(u.Input); err == nil && !bytes.HasPrefix(input, []byte("{")) {
				u.Input = objectInput(input)
			}
		}
		kept = append(kept, block)
	}
	if len(kept) == 0 {
		kept = append(kept, anthropic.ContentBlockParamUnion{OfText: &anthropic.TextBlockParam{Text: noReply}})
	}
	a.Content = kept
	return m
}

// toolName is the tool a call names, without the harmony markup gpt-oss
// can leave on it through a gateway, as in search<|channel|>commentary.
// gpt-oss also ran its output format into the name, calling searchjson
// and list_queryable_sources.json; such a suffix comes off only when what
// is left is exactly a tool offered, so no tool is guessed at.
func toolName(name string, offered []string) string {
	if i := strings.Index(name, "<|"); i > 0 {
		name = strings.TrimSpace(name[:i])
	}
	if slices.Contains(offered, name) {
		return name
	}
	for _, suffix := range []string{".json", "json"} {
		if base, ok := strings.CutSuffix(name, suffix); ok && slices.Contains(offered, base) {
			return base
		}
	}
	return name
}

// withoutNulls is a tool call's input without the properties it set to
// null, which mean not given: gpt-oss sent {"search": null} for an
// optional string, which its schema refuses. Only the top level is read,
// so a null inside a value, such as a body clearing a field, stays.
func withoutNulls(input json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return input
	}
	dropped := false
	for k, v := range fields {
		if string(v) == "null" {
			delete(fields, k)
			dropped = true
		}
	}
	if !dropped {
		return input
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return input
	}
	return out
}

// failed is what a call that failed with err returns.
func (c *anthropicConversation) failed(err error) error {
	err = c.model.apiError(err)
	if c.seed != nil {
		return c.seed.refused(err)
	}
	return err
}

func (m *anthropicModel) apiError(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		detail := errorDetail(strings.NewReader(apiErr.RawJSON()), m.apiKey)
		wrapped := newStatusError("messages api", apiErr.StatusCode, apiErr.RequestID, detail, err)
		if busyStatus(apiErr.StatusCode) {
			busy := &RateLimitError{StatusCode: apiErr.StatusCode, Err: wrapped}
			if apiErr.Response != nil {
				busy.RetryAfter, _ = suggestedWait(apiErr.Response.Header, time.Now())
			}
			return busy
		}
		wrapped.overflow = contextOverflow([]byte(apiErr.RawJSON()), detail)
		return wrapped
	}
	// The client says so only in words when an answer that is no error is not JSON either
	if notJSON(err) {
		return fmt.Errorf("messages api: %w", ErrNotAModelAPI)
	}
	return fmt.Errorf("messages api: %w", err)
}

func notJSON(err error) bool { return strings.Contains(err.Error(), "expected destination type") }

// keep adds an answered turn and its reply to the history. A turn is part
// of the conversation only once it was answered, so a failed call can be
// sent again.
func (c *anthropicConversation) keep(messages []anthropic.MessageParam, resp *anthropic.Message) *Reply {
	c.seed = nil
	c.messages = append(messages, replayable(resp.ToParam(), c.names)) //nolint:gocritic // messages is c.messages plus this turn, kept only now that it was answered

	reply := &Reply{
		Model: string(resp.Model),
		Usage: messageTokens(resp),
	}
	var text []string
	for _, block := range resp.Content {
		switch v := block.AsAny().(type) {
		case anthropic.TextBlock:
			text = append(text, v.Text)
		case anthropic.ToolUseBlock:
			reply.Calls = append(reply.Calls, ToolCall{ID: v.ID, Name: toolName(v.Name, c.names), Input: withoutNulls(json.RawMessage(v.JSON.Input.Raw()))})
		}
	}
	answer, unclosed := StripReasoning(strings.Join(text, "\n"))
	if unclosed {
		log.Debug().Str("model", c.model.model).Msg("Dropped reasoning the model left unclosed at the end of its reply")
	}
	reply.Text = answer

	switch resp.StopReason {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence:
		reply.Stop = StopEnd
		// A gateway translating another model's reply may end a turn that
		// asks for tool calls as end_turn. Left as an end, the calls would
		// go unanswered and the next request would be refused.
		if len(reply.Calls) > 0 {
			reply.Stop = StopToolUse
		}
	case anthropic.StopReasonToolUse:
		reply.Stop = StopToolUse
	case anthropic.StopReasonMaxTokens:
		reply.Stop = StopMaxTokens
	case anthropic.StopReasonRefusal:
		reply.Stop = StopRefusal
		reply.Detail = string(resp.StopDetails.Category)
	default:
		reply.Stop = StopOther
		reply.Detail = string(resp.StopReason)
	}
	return reply
}
