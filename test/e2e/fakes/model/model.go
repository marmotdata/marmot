//go:build e2e

// Package model is a language model that answers by script, for tests of anything in Marmot that asks one. It speaks the OpenAI chat completions protocol, streamed or not, on a port of its own on 127.0.0.1, so Marmot reaches it as it reaches any other model server. One server has as many models as a test names, each with a script and a record of what it was sent.
package model

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// InputTokens and OutputTokens are what every reply says it used, so a test can work out what a run counts and costs.
const (
	InputTokens  = 1000
	OutputTokens = 100
)

// Server is a model server. A request for a model the test did not name fails the test.
type Server struct {
	// URL is the base URL to connect Marmot to, ending in /v1.
	URL string

	t      testing.TB
	mu     sync.Mutex
	models map[string]*Model
}

// Start runs a server until the test ends.
func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, models: map[string]*Model{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.complete)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.URL = srv.URL + "/v1"
	return s
}

// Model returns the model with a name, which has an empty script until the test gives it one.
func (s *Server) Model(name string) *Model {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.models[name]
	if m == nil {
		m = &Model{Name: name}
		s.models[name] = m
	}
	return m
}

// Model is one model of a server.
type Model struct {
	Name string

	mu     sync.Mutex
	script []Step
	sent   []Request
}

// Step answers one request. It may look at what it was sent and may call Marmot, which waits for the answer meanwhile.
type Step func(Request) Reply

// Reply is what a model answers: text, tool calls or both. With Status set it is an HTTP error with Text as its message.
type Reply struct {
	Text   string
	Calls  []Call
	Status int
}

// Call is one tool call. Input is sent as JSON.
type Call struct {
	Tool  string
	Input any
}

// Say answers with text.
func Say(text string) Step { return func(Request) Reply { return Reply{Text: text} } }

// Use answers with one tool call.
func Use(tool string, input any) Step {
	return func(Request) Reply { return Reply{Calls: []Call{{Tool: tool, Input: input}}} }
}

// Fail answers with an HTTP error.
func Fail(status int, message string) Step {
	return func(Request) Reply { return Reply{Status: status, Text: message} }
}

// Script adds steps to what the model answers, one for each request in the order they arrive. A request after the last step fails the test.
func (m *Model) Script(steps ...Step) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script = append(m.script, steps...)
}

// Sent returns every request the model has had, oldest first.
func (m *Model) Sent() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

// Left is how many steps of the script are still to come.
func (m *Model) Left() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.script)
}

func (m *Model) next(r Request) (Step, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, r)
	if len(m.script) == 0 {
		return nil, len(m.sent)
	}
	step := m.script[0]
	m.script = m.script[1:]
	return step, len(m.sent)
}

// Request is what a model was sent.
type Request struct {
	Model    string
	Messages []Message
	Tools    []Tool
	Stream   bool
	// Key is the API key it came with, empty when there was none.
	Key string
}

// Message is one message of a request. ToolCallID says which call a message of role tool answers.
type Message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// Tool is a tool a model was offered. Parameters is its JSON schema.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Offers reports whether the model was offered a tool.
func (r Request) Offers(tool string) bool {
	return slices.ContainsFunc(r.Tools, func(t Tool) bool { return t.Name == tool })
}

// Told is what the model was told since its own last message: the results of its tool calls, or what a person or Marmot said.
func (r Request) Told() string {
	from := len(r.Messages)
	for from > 0 && r.Messages[from-1].Role != "assistant" && r.Messages[from-1].Role != "system" {
		from--
	}
	return join(r.Messages[from:])
}

// Everything is the text of the whole request but for the tools, the system prompt included.
func (r Request) Everything() string { return join(r.Messages) }

func join(messages []Message) string {
	parts := make([]string, 0, len(messages))
	for _, m := range messages {
		parts = append(parts, m.Content)
	}
	return strings.Join(parts, "\n")
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model    string    `json:"model"`
		Messages []Message `json:"messages"`
		Stream   bool      `json:"stream"`
		Tools    []struct {
			Function Tool `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		s.t.Errorf("the scripted model was sent something it cannot read: %v", err)
		refuse(w, http.StatusBadRequest, "the body is not a chat completions request")
		return
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	req := Request{Model: in.Model, Messages: in.Messages, Stream: in.Stream, Key: key}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, t.Function)
	}
	s.mu.Lock()
	m := s.models[in.Model]
	s.mu.Unlock()
	if m == nil {
		s.t.Errorf("the scripted server was asked for the model %q, which the test did not name", in.Model)
		refuse(w, http.StatusNotFound, "no such model")
		return
	}
	step, n := m.next(req)
	if step == nil {
		s.t.Errorf("request %d to the scripted model %s is past the end of its script; it was told: %s", n, m.Name, cut(req.Told()))
		refuse(w, http.StatusBadRequest, "the script is over")
		return
	}
	reply := step(req)
	if reply.Status != 0 {
		refuse(w, reply.Status, reply.Text)
		return
	}
	calls, err := wireCalls(reply.Calls, n)
	if err != nil {
		s.t.Errorf("step %d of the scripted model %s: %v", n, m.Name, err)
		refuse(w, http.StatusBadRequest, "the script is wrong")
		return
	}
	if req.Stream {
		stream(w, m.Name, reply.Text, calls)
		return
	}
	message := map[string]any{"role": "assistant", "content": reply.Text}
	if len(calls) > 0 {
		message["tool_calls"] = calls
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "chat.completion", "model": m.Name, "usage": usage,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish(calls)}},
	})
}

var usage = map[string]int{"prompt_tokens": InputTokens, "completion_tokens": OutputTokens, "total_tokens": InputTokens + OutputTokens}

type wireCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// wireCalls gives calls ids no other call of the conversation has, since n is the request they answer.
func wireCalls(calls []Call, n int) ([]wireCall, error) {
	out := make([]wireCall, 0, len(calls))
	for i, c := range calls {
		input, err := json.Marshal(c.Input)
		if err != nil {
			return nil, fmt.Errorf("the input of %s: %w", c.Tool, err)
		}
		w := wireCall{Index: i, ID: fmt.Sprintf("call_%d_%d", n, i), Type: "function"}
		w.Function.Name, w.Function.Arguments = c.Tool, string(input)
		out = append(out, w)
	}
	return out, nil
}

func finish(calls []wireCall) string {
	if len(calls) > 0 {
		return "tool_calls"
	}
	return "stop"
}

// stream sends a reply as servers do: the text word by word, the input of each tool call in two parts, then why it stopped and what it used.
func stream(w http.ResponseWriter, model, text string, calls []wireCall) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(v map[string]any) {
		v["object"], v["model"] = "chat.completion.chunk", model
		raw, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", raw)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	delta := func(d map[string]any, finish any) {
		send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": d, "finish_reason": finish}}})
	}
	for _, word := range strings.SplitAfter(text, " ") {
		if word != "" {
			delta(map[string]any{"content": word}, nil)
		}
	}
	for _, c := range calls {
		input := c.Function.Arguments
		c.Function.Arguments = input[:len(input)/2]
		delta(map[string]any{"tool_calls": []any{c}}, nil)
		rest := wireCall{Index: c.Index}
		rest.Function.Arguments = input[len(input)/2:]
		delta(map[string]any{"tool_calls": []any{rest}}, nil)
	}
	delta(map[string]any{}, finish(calls))
	send(map[string]any{"choices": []any{}, "usage": usage})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error"}})
}

func cut(s string) string {
	const most = 1000
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}
