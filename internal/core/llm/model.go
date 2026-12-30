// Package llm is how Marmot talks to a language model: a Claude client
// that reaches the API directly, through a gateway or through workload
// identity federation, and the small conversation interface every agent in
// Marmot is written against. It holds no tools and no access of its own;
// what a model may do is decided by the agent that drives it.
package llm

import (
	"context"
	"encoding/json"
)

// Model starts conversations with a language model.
type Model interface {
	// Name identifies the model, for the run record.
	Name() string
	// Start opens a conversation with a fixed system prompt and tool set.
	Start(system string, tools []ToolDef) Conversation
}

// ChatModel opens conversations that stream their replies and can be
// stored and picked up again, as a person's chat with the assistant is.
type ChatModel interface {
	Model
	// Chat opens a conversation, continuing history when it is not empty.
	// scope is unique to the conversation and the same every time it is
	// opened; it keeps the conversation's prompt cache its own.
	Chat(scope, system string, tools []ToolDef, history json.RawMessage) (Chat, error)
}

// Chat is a conversation that streams and can be stored.
type Chat interface {
	Conversation
	// SendStream is Send, calling onText with each piece of the reply's
	// text as it arrives, reasoning left out as it is from Reply.Text.
	SendStream(ctx context.Context, turn Turn, onText func(string)) (*Reply, error)
	// History is the conversation so far, to store and pass to Chat. It
	// holds what the model sent verbatim, which some models require, less
	// reasoning a gateway passed on unsigned and empty text, and less
	// Claude's thinking where what came before it has changed since.
	History() (json.RawMessage, error)
	// TrimResults shortens tool results already in the history, which
	// every later call sends again. trim sees each one and returns its new
	// content, or false to leave it. A result keeps its place and its call,
	// so every tool call in the history is still answered. Claude loses the
	// thinking it did after a result that is shortened, which it is bound to.
	// One replaced by Withheld takes along what an OpenAI-compatible
	// provider sent of the model's thinking after it.
	TrimResults(trim func(PastResult) (string, bool))
}

// Withheld stands in for a result that the model may no longer be given.
const Withheld = "This result was not sent to you, because this model may not receive what it may hold. Say so if the person asks about it."

// PastResult is a tool result in a conversation's history.
type PastResult struct {
	CallID string
	// Tool is the name of the tool that was called, empty when the
	// history does not hold the call.
	Tool    string
	Content string
	IsError bool
	// Age is how many later messages of tool results the history holds:
	// 0 for the latest results, 1 for those before them.
	Age int
}

// Conversation is one exchange with the model. It owns the history: each
// Send appends the caller's turn and the model's reply.
type Conversation interface {
	Send(ctx context.Context, turn Turn) (*Reply, error)
}

// ToolDef describes a tool to the model. Schema is a JSON Schema object's
// properties, Required its required property names.
type ToolDef struct {
	Name        string
	Description string
	Schema      map[string]any
	Required    []string
}

// Turn is what the harness says to the model: the results of the tool
// calls in the previous reply, and optionally text. The first turn of a
// conversation carries text only.
type Turn struct {
	Results []ToolResult
	Text    string
}

// ToolResult answers one tool call.
type ToolResult struct {
	CallID  string
	Content string
	IsError bool
}

// StopReason says why the model stopped.
type StopReason string

const (
	// StopEnd is a reply that ends the model's turn without a tool call.
	StopEnd StopReason = "end"
	// StopToolUse is a reply that asks for tool calls.
	StopToolUse StopReason = "tool_use"
	// StopMaxTokens is a reply cut off by the output limit.
	StopMaxTokens StopReason = "max_tokens"
	// StopRefusal is a reply the model's safety systems declined to give.
	StopRefusal StopReason = "refusal"
	// StopOther is any stop the harness has no handling for.
	StopOther StopReason = "other"
)

// Reply is one model turn.
type Reply struct {
	// Text is the reply's answer. Reasoning a model writes into its text
	// in <reasoning> or <think> tags is not part of it (ReasoningFilter).
	Text   string
	Calls  []ToolCall
	Stop   StopReason
	Detail string
	Usage  TokenUsage
	// Broken is what each reply to the same request used that broke off
	// before this one, empty for one the server gave no count for. Usage
	// does not hold it, since that also says how long the conversation is.
	Broken []TokenUsage
	// Model is the model that answered, as the API reports it. A gateway
	// may route a request to another model than the one asked for; empty
	// when the API does not say.
	Model string
	// CutFrom is about how many tokens were sent, set only when the server
	// counted far fewer (Usage.Input): it left out the oldest messages to
	// fit the model's window, as Ollama does without a word. It is an
	// estimate, so it is a reason to warn and not to stop.
	CutFrom int64
}

// ToolCall is the model asking for a tool.
type ToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// TokenUsage is what one model call consumed. Input counts every input
// token billed, cached or not; CacheRead and CacheWrite are the parts of
// it read from and written to the prompt cache.
type TokenUsage struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
}

// Plus is u and all of more together.
func (u TokenUsage) Plus(more ...TokenUsage) TokenUsage {
	for _, m := range more {
		u.Input, u.Output, u.CacheRead, u.CacheWrite = u.Input+m.Input, u.Output+m.Output, u.CacheRead+m.CacheRead, u.CacheWrite+m.CacheWrite
	}
	return u
}
